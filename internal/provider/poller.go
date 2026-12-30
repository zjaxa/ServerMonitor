package provider

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/storage"
)

const (
	defaultPollInterval        = 300 * time.Second
	defaultTickInterval        = 10 * time.Second
	maxBackoffDuration         = 30 * time.Minute
	defaultBandwidthSyncWindow = 30 * time.Minute
	minBandwidthSyncWindow     = 10 * time.Minute
	maxBandwidthSyncWindow     = 24 * time.Hour
	bandwidthSyncOverlap       = 5 * time.Minute
	defaultBackfillWindow      = 24 * time.Hour
	statusWriteTimeout         = 5 * time.Second
	maxSyncErrorLen            = 1024

	// Cycle reset thresholds aligned with internal/provider/racknerd.DetectCycleReset.
	minCycleResetDropBytes = int64(100 * 1024 * 1024)
	minCycleResetDropRatio = 0.20

	// CVM outbound traffic integration limits.
	cvmSinglePointDurationSec = int64(60)
	cvmMaxIntegrationStepSec  = int64(3600)
)

type bindingBackoff struct {
	consecutiveFailures int
	nextAttemptAt       time.Time
}

// Poller schedules periodic provider quota and bandwidth synchronization, tracks per-binding
// exponential backoff on transient failures, and coordinates historical bandwidth backfill.
type Poller struct {
	db     *storage.DB
	box    *crypto.SecretBox
	reg    *Registry
	onSync func(serverID int64)

	mu           sync.Mutex
	now          func() time.Time
	tickInterval time.Duration
	backoff      map[int64]bindingBackoff
	bindingLocks map[int64]*sync.Mutex
}

// NewPoller constructs a Poller wired to storage, secret decryption, adapter registry,
// and an optional callback invoked with serverID after each successful binding sync.
func NewPoller(db *storage.DB, box *crypto.SecretBox, reg *Registry, onSync func(serverID int64)) *Poller {
	return &Poller{
		db:           db,
		box:          box,
		reg:          reg,
		onSync:       onSync,
		now:          time.Now,
		tickInterval: defaultTickInterval,
		backoff:      make(map[int64]bindingBackoff),
		bindingLocks: make(map[int64]*sync.Mutex),
	}
}

// WithClock configures the time source used by the poller (primarily for deterministic testing).
func (p *Poller) WithClock(now func() time.Time) *Poller {
	if now == nil {
		return p
	}
	p.mu.Lock()
	p.now = now
	p.mu.Unlock()
	return p
}

// WithTickInterval configures how frequently Start checks for due bindings.
func (p *Poller) WithTickInterval(d time.Duration) *Poller {
	if d <= 0 {
		return p
	}
	p.mu.Lock()
	p.tickInterval = d
	p.mu.Unlock()
	return p
}

// Start runs the background polling loop until ctx is canceled.
// It checks bindings immediately on start and then on every tick interval,
// skipping bindings belonging to disabled accounts or currently in backoff.
func (p *Poller) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}

	p.pollDue(ctx)

	ticker := time.NewTicker(p.getTickInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.pollDue(ctx)
		}
	}
}

// SyncBindingNow immediately synchronizes a single provider binding, bypassing any active
// scheduler backoff. On transient errors, it preserves the last known good quota snapshot
// and records the sanitized error state while preserving first_error_at.
func (p *Poller) SyncBindingNow(ctx context.Context, bindingID int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.db == nil || p.box == nil || p.reg == nil {
		return errors.New("provider: poller is not initialized")
	}

	bmu := p.lockForBinding(bindingID)
	bmu.Lock()
	serverID, ok, err := p.syncBindingLocked(ctx, bindingID, false)
	bmu.Unlock()

	if ok && p.onSync != nil {
		p.onSync(serverID)
	}
	return err
}

// BackfillBinding pulls historical bandwidth series for the given lookback window and
// upserts them into provider_bandwidth_points, deduplicating overlapping timestamps.
// For providers that do not support bandwidth series, it returns nil without error.
func (p *Poller) BackfillBinding(ctx context.Context, bindingID int64, window time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.db == nil || p.box == nil || p.reg == nil {
		return errors.New("provider: poller is not initialized")
	}
	if window < 0 {
		return errors.New("provider: backfill window must not be negative")
	}
	if window == 0 {
		window = defaultBackfillWindow
	}

	bmu := p.lockForBinding(bindingID)
	bmu.Lock()
	defer bmu.Unlock()

	binding, err := p.db.GetProviderBinding(ctx, bindingID)
	if err != nil {
		return err
	}
	account, err := p.db.GetProviderAccount(ctx, binding.AccountID)
	if err != nil {
		return err
	}
	adapter, ok := p.reg.Get(account.ProviderType)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnsupportedProvider, account.ProviderType)
	}
	if !adapter.Capabilities().SupportsBandwidthSeries {
		return nil
	}

	creds, secretValues, err := p.loadAccountCredentials(account)
	if err != nil {
		return err
	}

	cfg := toBindingConfig(binding)
	to := p.currentTime().UTC()
	from := to.Add(-window)

	points, err := adapter.FetchBandwidthSeries(ctx, creds, cfg, from, to)
	if err != nil {
		return sanitizeError(err, secretValues)
	}

	storagePts := toStorageBandwidthPoints(binding.ServerID, binding.ID, points)
	if len(storagePts) == 0 {
		return nil
	}
	return p.db.UpsertBandwidthPoints(ctx, storagePts)
}

func (p *Poller) pollDue(ctx context.Context) {
	if p.db == nil || p.box == nil || p.reg == nil || ctx.Err() != nil {
		return
	}

	bindings, err := p.db.ListProviderBindings(ctx)
	if err != nil {
		return
	}

	accounts, err := p.db.ListProviderAccounts(ctx)
	if err != nil {
		return
	}
	acctEnabled := make(map[int64]bool, len(accounts))
	for _, acct := range accounts {
		acctEnabled[acct.ID] = acct.Enabled
	}

	activeIDs := make(map[int64]struct{}, len(bindings))
	for _, b := range bindings {
		activeIDs[b.ID] = struct{}{}
	}
	p.pruneDeletedBackoff(activeIDs)

	for _, b := range bindings {
		if ctx.Err() != nil {
			return
		}
		if enabled, exists := acctEnabled[b.AccountID]; exists && !enabled {
			continue
		}

		now := p.currentTime().UTC()
		if !p.isDue(b, now) {
			continue
		}

		bmu := p.lockForBinding(b.ID)
		if !bmu.TryLock() {
			continue
		}
		serverID, ok, _ := p.syncBindingLocked(ctx, b.ID, true)
		bmu.Unlock()

		if ok && p.onSync != nil {
			p.onSync(serverID)
		}
	}
}

func (p *Poller) syncBindingLocked(ctx context.Context, bindingID int64, requireDue bool) (serverID int64, ok bool, err error) {
	binding, err := p.db.GetProviderBinding(ctx, bindingID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			p.clearBackoff(bindingID)
		}
		return 0, false, err
	}

	now := p.currentTime().UTC()
	if requireDue && !p.isDue(*binding, now) {
		return 0, false, nil
	}

	pollInterval := bindingPollInterval(binding.PollIntervalSec)
	var secretValues []string

	recordErr := func(syncErr error) (int64, bool, error) {
		safeErr := sanitizeError(syncErr, secretValues)
		// Avoid polluting error status/backoff when the caller explicitly canceled shutdown ctx.
		if errors.Is(ctx.Err(), context.Canceled) {
			return 0, false, safeErr
		}
		p.recordFailure(binding.ID, pollInterval, now)
		errMsg := truncateString(safeErr.Error(), maxSyncErrorLen)
		statusCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusWriteTimeout)
		defer cancel()
		_ = p.db.UpdateBindingSyncStatus(statusCtx, binding.ID, now.Unix(), "error", errMsg)
		return 0, false, safeErr
	}

	account, err := p.db.GetProviderAccount(ctx, binding.AccountID)
	if err != nil {
		return recordErr(err)
	}

	adapter, found := p.reg.Get(account.ProviderType)
	if !found {
		return recordErr(fmt.Errorf("%w: %s", ErrUnsupportedProvider, account.ProviderType))
	}

	creds, secrets, err := p.loadAccountCredentials(account)
	if err != nil {
		return recordErr(err)
	}
	secretValues = secrets

	cfg := toBindingConfig(binding)
	caps := adapter.Capabilities()

	var quotaSnap *TrafficQuotaSnapshot
	if caps.SupportsQuota {
		quotaSnap, err = adapter.FetchQuota(ctx, creds, cfg)
		if err != nil {
			return recordErr(err)
		}
		if quotaSnap != nil {
			storageSnap, snapErr := p.buildStorageQuotaSnapshot(ctx, account, binding, quotaSnap, now)
			if snapErr != nil {
				return recordErr(snapErr)
			}
			if err := p.db.InsertTrafficSnapshot(ctx, storageSnap); err != nil {
				return recordErr(err)
			}
		}
	}

	if caps.SupportsBandwidthSeries {
		from, to := computeBandwidthSyncRange(binding.LastSyncAt, now)
		points, bwErr := adapter.FetchBandwidthSeries(ctx, creds, cfg, from, to)
		if bwErr != nil {
			return recordErr(bwErr)
		}
		storagePts := toStorageBandwidthPoints(binding.ServerID, binding.ID, points)
		if len(storagePts) > 0 {
			if err := p.db.UpsertBandwidthPoints(ctx, storagePts); err != nil {
				return recordErr(err)
			}
		}
	}

	if quotaSnap == nil && binding.ResourceType == ResourceTypeCVM && binding.CustomMonthlyQuotaBytes > 0 {
		synthSnap, synthErr := p.synthesizeCVMMonthlyQuota(ctx, binding, now)
		if synthErr != nil {
			return recordErr(synthErr)
		}
		if err := p.db.InsertTrafficSnapshot(ctx, synthSnap); err != nil {
			return recordErr(err)
		}
	}

	if err := p.db.UpdateBindingSyncStatus(ctx, binding.ID, now.Unix(), "ok", ""); err != nil {
		return 0, false, err
	}
	p.clearBackoff(binding.ID)

	return binding.ServerID, true, nil
}

func (p *Poller) buildStorageQuotaSnapshot(
	ctx context.Context,
	account *storage.ProviderAccount,
	binding *storage.ProviderBinding,
	snap *TrafficQuotaSnapshot,
	now time.Time,
) (*storage.TrafficSnapshot, error) {
	snapTime := now.UTC()
	if !snap.Timestamp.IsZero() {
		snapTime = snap.Timestamp.UTC()
	}

	cycleKey := snap.CycleKey
	if account.ProviderType == ProviderTypeRackNerd {
		var (
			prevUsed     int64
			prevCycleKey string
		)
		prev, err := p.db.GetLatestTrafficSnapshot(ctx, binding.ServerID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if prev != nil && prev.BindingID == binding.ID {
			prevUsed = prev.UsedBytes
			prevCycleKey = prev.CycleKey
		}
		cycleKey, _ = detectRackNerdCycleReset(prevUsed, snap.UsedBytes, prevCycleKey, snapTime)
	}

	usedPct := snap.UsedPct
	if usedPct == 0 && snap.TotalBytes > 0 && snap.UsedBytes > 0 {
		usedPct = float64(snap.UsedBytes) / float64(snap.TotalBytes) * 100
	}

	var cycleStartAt, cycleEndAt *int64
	if snap.CycleStart != nil {
		ts := snap.CycleStart.UTC().Unix()
		cycleStartAt = &ts
	}
	if snap.CycleEnd != nil {
		ts := snap.CycleEnd.UTC().Unix()
		cycleEndAt = &ts
	}

	return &storage.TrafficSnapshot{
		ServerID:         binding.ServerID,
		BindingID:        binding.ID,
		TS:               snapTime.Unix(),
		TotalBytes:       snap.TotalBytes,
		UsedBytes:        snap.UsedBytes,
		FreeBytes:        snap.FreeBytes,
		UsedPct:          usedPct,
		BillingDirection: snap.BillingDirection,
		CycleStartAt:     cycleStartAt,
		CycleEndAt:       cycleEndAt,
		CycleKey:         cycleKey,
	}, nil
}

func (p *Poller) synthesizeCVMMonthlyQuota(
	ctx context.Context,
	binding *storage.ProviderBinding,
	now time.Time,
) (*storage.TrafficSnapshot, error) {
	nowUTC := now.UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthEnd := monthStart.AddDate(0, 1, 0)

	allPts, err := p.db.ListBandwidthPoints(ctx, binding.ServerID, monthStart.Unix(), nowUTC.Unix())
	if err != nil {
		return nil, err
	}

	filtered := make([]storage.BandwidthPoint, 0, len(allPts))
	for _, pt := range allPts {
		if pt.BindingID == binding.ID {
			filtered = append(filtered, pt)
		}
	}

	usedBytes := integrateOutboundBytes(filtered)
	totalBytes := binding.CustomMonthlyQuotaBytes
	freeBytes := totalBytes - usedBytes
	if freeBytes < 0 {
		freeBytes = 0
	}

	var usedPct float64
	if totalBytes > 0 {
		usedPct = float64(usedBytes) / float64(totalBytes) * 100
	}

	startUnix := monthStart.Unix()
	endUnix := monthEnd.Unix()
	return &storage.TrafficSnapshot{
		ServerID:         binding.ServerID,
		BindingID:        binding.ID,
		TS:               nowUTC.Unix(),
		TotalBytes:       totalBytes,
		UsedBytes:        usedBytes,
		FreeBytes:        freeBytes,
		UsedPct:          usedPct,
		BillingDirection: BillingDirectionOutboundEstimated,
		CycleStartAt:     &startUnix,
		CycleEndAt:       &endUnix,
		CycleKey:         "cvm-" + nowUTC.Format("2006-01"),
	}, nil
}

func (p *Poller) loadAccountCredentials(account *storage.ProviderAccount) (RawCredentials, []string, error) {
	plain, err := p.box.Decrypt(account.CredentialsEnc)
	if err != nil {
		return nil, nil, errors.New("provider: failed to decrypt account credentials")
	}

	var creds RawCredentials
	if err := json.Unmarshal(plain, &creds); err != nil {
		return nil, nil, errors.New("provider: invalid decrypted account credentials")
	}
	if creds == nil {
		creds = RawCredentials{}
	}

	secretValues := extractSecretValues(creds)

	if cfgJSON := strings.TrimSpace(account.ConfigJSON); cfgJSON != "" && cfgJSON != "{}" {
		var accCfg AccountConfig
		if err := json.Unmarshal([]byte(cfgJSON), &accCfg); err == nil {
			if panelURL := strings.TrimSpace(accCfg.PanelURL); panelURL != "" && strings.TrimSpace(creds["panel_url"]) == "" {
				creds["panel_url"] = panelURL
			}
		}
	}

	return creds, secretValues, nil
}

func (p *Poller) isDue(b storage.ProviderBinding, now time.Time) bool {
	p.mu.Lock()
	st, hasBackoff := p.backoff[b.ID]
	p.mu.Unlock()

	if hasBackoff && st.consecutiveFailures > 0 {
		return !now.Before(st.nextAttemptAt)
	}
	if b.LastSyncAt == nil {
		return true
	}
	interval := bindingPollInterval(b.PollIntervalSec)
	lastSync := time.Unix(*b.LastSyncAt, 0).UTC()
	return !now.Before(lastSync.Add(interval))
}

func (p *Poller) recordFailure(bindingID int64, pollInterval time.Duration, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.backoff[bindingID]
	st.consecutiveFailures++
	delay := computeBackoff(pollInterval, st.consecutiveFailures)
	st.nextAttemptAt = now.Add(delay)
	p.backoff[bindingID] = st
}

func (p *Poller) clearBackoff(bindingID int64) {
	p.mu.Lock()
	delete(p.backoff, bindingID)
	p.mu.Unlock()
}

func (p *Poller) pruneDeletedBackoff(activeIDs map[int64]struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range p.backoff {
		if _, ok := activeIDs[id]; !ok {
			delete(p.backoff, id)
		}
	}
}

func (p *Poller) lockForBinding(bindingID int64) *sync.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, ok := p.bindingLocks[bindingID]
	if !ok {
		m = &sync.Mutex{}
		p.bindingLocks[bindingID] = m
	}
	return m
}

func (p *Poller) currentTime() time.Time {
	p.mu.Lock()
	fn := p.now
	p.mu.Unlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

func (p *Poller) getTickInterval() time.Duration {
	p.mu.Lock()
	d := p.tickInterval
	p.mu.Unlock()
	if d <= 0 {
		return defaultTickInterval
	}
	return d
}

func bindingPollInterval(pollIntervalSec int) time.Duration {
	if pollIntervalSec <= 0 {
		return defaultPollInterval
	}
	return time.Duration(pollIntervalSec) * time.Second
}

func computeBackoff(pollInterval time.Duration, consecutiveFailures int) time.Duration {
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	if consecutiveFailures <= 0 {
		return pollInterval
	}
	if pollInterval > maxBackoffDuration {
		return pollInterval
	}
	delay := pollInterval
	for i := 0; i < consecutiveFailures; i++ {
		if delay >= maxBackoffDuration/2 {
			return maxBackoffDuration
		}
		delay *= 2
	}
	return delay
}

func computeBandwidthSyncRange(lastSyncAt *int64, now time.Time) (from, to time.Time) {
	to = now.UTC()
	if lastSyncAt == nil {
		return to.Add(-defaultBandwidthSyncWindow), to
	}
	lastSync := time.Unix(*lastSyncAt, 0).UTC()
	from = lastSync.Add(-bandwidthSyncOverlap)
	if to.Sub(from) < minBandwidthSyncWindow {
		from = to.Add(-minBandwidthSyncWindow)
	}
	if to.Sub(from) > maxBandwidthSyncWindow {
		from = to.Add(-maxBandwidthSyncWindow)
	}
	return from, to
}

func detectRackNerdCycleReset(prevUsed, currUsed int64, prevCycleKey string, now time.Time) (string, bool) {
	newKey := fmt.Sprintf("rn-%s", now.UTC().Format("2006-01-02T15:04:05Z"))
	if prevUsed > 0 && currUsed >= 0 && currUsed < prevUsed {
		drop := prevUsed - currUsed
		dropRatio := float64(drop) / float64(prevUsed)
		if drop > minCycleResetDropBytes && dropRatio > minCycleResetDropRatio {
			if newKey == prevCycleKey {
				newKey = fmt.Sprintf("rn-%s", now.UTC().Format("2006-01-02T15:04:05.000000000Z"))
				if newKey == prevCycleKey {
					newKey = prevCycleKey + "-reset"
				}
			}
			return newKey, true
		}
	}
	if prevCycleKey == "" {
		return newKey, false
	}
	return prevCycleKey, false
}

func integrateOutboundBytes(points []storage.BandwidthPoint) int64 {
	if len(points) == 0 {
		return 0
	}

	// Deduplicate identical timestamps while keeping ascending order.
	dedup := make([]storage.BandwidthPoint, 0, len(points))
	for _, pt := range points {
		if len(dedup) > 0 && dedup[len(dedup)-1].TS == pt.TS {
			dedup[len(dedup)-1] = pt
			continue
		}
		dedup = append(dedup, pt)
	}

	if len(dedup) == 1 {
		tx := dedup[0].TxBps
		if tx <= 0 {
			return 0
		}
		return int64(math.Round((float64(tx) / 8.0) * float64(cvmSinglePointDurationSec)))
	}

	var totalBytes float64
	for i := 1; i < len(dedup); i++ {
		dt := dedup[i].TS - dedup[i-1].TS
		if dt <= 0 {
			continue
		}
		if dt > cvmMaxIntegrationStepSec {
			dt = cvmMaxIntegrationStepSec
		}
		prevTx := float64(maxInt64(0, dedup[i-1].TxBps))
		currTx := float64(maxInt64(0, dedup[i].TxBps))
		avgBps := (prevTx + currTx) / 2.0
		totalBytes += (avgBps / 8.0) * float64(dt)
	}
	return int64(math.Round(totalBytes))
}

func toBindingConfig(b *storage.ProviderBinding) BindingConfig {
	pollSec := b.PollIntervalSec
	if pollSec <= 0 {
		pollSec = int(defaultPollInterval / time.Second)
	}
	return BindingConfig{
		ResourceType:            b.ResourceType,
		ExternalID:              b.ExternalID,
		Region:                  b.Region,
		BillingMode:             b.BillingMode,
		CustomMonthlyQuotaBytes: b.CustomMonthlyQuotaBytes,
		PollIntervalSec:         pollSec,
	}
}

func toStorageBandwidthPoints(serverID, bindingID int64, points []BandwidthPoint) []storage.BandwidthPoint {
	if len(points) == 0 {
		return nil
	}
	out := make([]storage.BandwidthPoint, 0, len(points))
	for _, pt := range points {
		rx := int64(math.Round(pt.RxBps))
		if rx < 0 {
			rx = 0
		}
		tx := int64(math.Round(pt.TxBps))
		if tx < 0 {
			tx = 0
		}
		src := strings.TrimSpace(pt.Source)
		if src == "" {
			src = "provider"
		}
		out = append(out, storage.BandwidthPoint{
			ServerID:  serverID,
			BindingID: bindingID,
			TS:        pt.Timestamp.UTC().Unix(),
			RxBps:     rx,
			TxBps:     tx,
			Source:    src,
		})
	}
	return out
}

func extractSecretValues(creds RawCredentials) []string {
	var secrets []string
	for k, v := range creds {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "panel_url" || lower == "region" || lower == "regions" {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) < 4 {
			continue
		}
		secrets = append(secrets, v)
	}
	sort.Slice(secrets, func(i, j int) bool {
		return len(secrets[i]) > len(secrets[j])
	})
	return secrets
}

func sanitizeError(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	raw := err.Error()
	sanitized := raw
	for _, s := range secrets {
		if s == "" {
			continue
		}
		sanitized = strings.ReplaceAll(sanitized, s, "[REDACTED]")
		if esc := url.QueryEscape(s); esc != "" && esc != s {
			sanitized = strings.ReplaceAll(sanitized, esc, "[REDACTED]")
		}
	}
	if sanitized == raw {
		return err
	}
	return errors.New(sanitized)
}

func truncateString(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxLen {
			break
		}
		cut = i
	}
	return s[:cut]
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
