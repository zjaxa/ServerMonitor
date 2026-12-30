package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/alert"
	"github.com/jay/servermonitor/internal/auth"
	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/ingest"
	"github.com/jay/servermonitor/internal/notify"
	"github.com/jay/servermonitor/internal/provider"
	"github.com/jay/servermonitor/internal/provider/tencent"
	"github.com/jay/servermonitor/internal/storage"
)

type testEnv struct {
	db        *storage.DB
	box       *crypto.SecretBox
	authMgr   *auth.Manager
	providers *provider.Registry
	poller    *provider.Poller
	notifiers *notify.Registry
	alerts    *alert.Engine
	hub       *ingest.Hub
	router    http.Handler
	binDir    string
	cancel    context.CancelFunc
}

func newTestEnv(t *testing.T, customProviders func(*provider.Registry), customNotifiers func(*notify.Registry)) *testEnv {
	t.Helper()

	tmpDir := t.TempDir()
	db, err := storage.Open(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	if err := alert.SeedDefaultRules(context.Background(), db); err != nil {
		t.Fatalf("SeedDefaultRules: %v", err)
	}

	masterKey := bytes.Repeat([]byte{0x42}, 32)
	box, err := crypto.NewSecretBox(masterKey)
	if err != nil {
		t.Fatalf("NewSecretBox: %v", err)
	}

	authMgr := auth.NewManager(db, masterKey, false)
	provReg := provider.NewRegistry()
	provReg.Register(tencent.NewAdapter(nil))
	if customProviders != nil {
		customProviders(provReg)
	}

	notifReg := notify.NewDefaultRegistry()
	if customNotifiers != nil {
		customNotifiers(notifReg)
	}

	alertEngine := alert.NewEngine(db, box, notifReg)
	poller := provider.NewPoller(db, box, provReg, nil)
	hub := ingest.NewHub(db)
	binDir := filepath.Join(tmpDir, "bin")

	baseCtx, cancel := context.WithCancel(context.Background())

	router := NewRouter(Dependencies{
		DB:          db,
		Box:         box,
		Auth:        authMgr,
		Providers:   provReg,
		Poller:      poller,
		Notifiers:   notifReg,
		AlertEngine: alertEngine,
		Hub:         hub,
		AgentBinDir: binDir,
		BaseCtx:     baseCtx,
	})

	env := &testEnv{
		db:        db,
		box:       box,
		authMgr:   authMgr,
		providers: provReg,
		poller:    poller,
		notifiers: notifReg,
		alerts:    alertEngine,
		hub:       hub,
		router:    router,
		binDir:    binDir,
		cancel:    cancel,
	}

	t.Cleanup(func() {
		cancel()
		_ = db.Close()
	})
	return env
}

func (e *testEnv) doJSON(t *testing.T, method, path string, body any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var reqBody bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&reqBody).Encode(body); err != nil {
			t.Fatalf("encode request body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &reqBody)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) setupAndLogin(t *testing.T) *http.Cookie {
	t.Helper()
	rec := e.doJSON(t, http.MethodPost, "/api/auth/setup", map[string]string{
		"username": "admin",
		"password": "AdminPassword123!",
	})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("setup failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			return c
		}
	}
	// Fallback to login if setup didn't set cookie.
	rec = e.doJSON(t, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "AdminPassword123!",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			return c
		}
	}
	t.Fatal("missing session cookie after login")
	return nil
}

type fakeRackNerdAdapter struct {
	mu       sync.Mutex
	validate error
	quota    *provider.TrafficQuotaSnapshot
	lastCred provider.RawCredentials
}

func (f *fakeRackNerdAdapter) Type() string { return provider.ProviderTypeRackNerd }
func (f *fakeRackNerdAdapter) Capabilities() provider.ProviderCapabilities {
	return provider.ProviderCapabilities{SupportsQuota: true}
}
func (f *fakeRackNerdAdapter) ValidateCredentials(_ context.Context, creds provider.RawCredentials, _ provider.AccountConfig) error {
	f.mu.Lock()
	f.lastCred = creds
	err := f.validate
	f.mu.Unlock()
	return err
}
func (f *fakeRackNerdAdapter) DiscoverResources(_ context.Context, _ provider.RawCredentials, _ provider.AccountConfig) ([]provider.DiscoveredResource, error) {
	return nil, provider.ErrNotSupported
}
func (f *fakeRackNerdAdapter) FetchQuota(_ context.Context, creds provider.RawCredentials, _ provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
	f.mu.Lock()
	f.lastCred = creds
	q := f.quota
	f.mu.Unlock()
	return q, nil
}
func (f *fakeRackNerdAdapter) FetchBandwidthSeries(_ context.Context, _ provider.RawCredentials, _ provider.BindingConfig, _, _ time.Time) ([]provider.BandwidthPoint, error) {
	return nil, nil
}

type recordingEmailNotifier struct {
	mu      sync.Mutex
	inner   *notify.EmailNotifier
	lastCfg []byte
	lastMsg notify.AlertMessage
	sendCnt int
	sendErr error
}

func (r *recordingEmailNotifier) Type() string { return "email" }
func (r *recordingEmailNotifier) Validate(cfg []byte) error {
	return r.inner.Validate(cfg)
}
func (r *recordingEmailNotifier) Send(_ context.Context, cfg []byte, msg notify.AlertMessage) error {
	if err := r.inner.Validate(cfg); err != nil {
		return err
	}
	r.mu.Lock()
	r.lastCfg = append([]byte(nil), cfg...)
	r.lastMsg = msg
	r.sendCnt++
	err := r.sendErr
	r.mu.Unlock()
	return err
}

func TestAuthLifecycleAndProtectedEndpoints(t *testing.T) {
	env := newTestEnv(t, nil, nil)

	// Health endpoint is public.
	rec := env.doJSON(t, http.MethodGet, "/api/health", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health = %d, want 200", rec.Code)
	}

	// Unauthenticated GET /api/servers -> 401.
	rec = env.doJSON(t, http.MethodGet, "/api/servers", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/servers = %d, want 401", rec.Code)
	}

	// Initial auth status reports needs_setup=true, authenticated=false.
	rec = env.doJSON(t, http.MethodGet, "/api/auth/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/status = %d, want 200", rec.Code)
	}
	var st struct {
		NeedsSetup    bool   `json:"needs_setup"`
		Authenticated bool   `json:"authenticated"`
		Username      string `json:"username"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.NeedsSetup || st.Authenticated {
		t.Fatalf("initial status = %+v, want needs_setup=true authenticated=false", st)
	}

	// Setup creates admin and sets session cookie.
	cookie := env.setupAndLogin(t)

	// Authenticated status & protected endpoint succeed.
	rec = env.doJSON(t, http.MethodGet, "/api/auth/status", nil, cookie)
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.NeedsSetup || !st.Authenticated || st.Username != "admin" {
		t.Fatalf("post-setup status = %+v, want needs_setup=false authenticated=true username=admin", st)
	}

	rec = env.doJSON(t, http.MethodGet, "/api/servers", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated GET /api/servers = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// Logout clears cookie; subsequent login re-authenticates.
	rec = env.doJSON(t, http.MethodPost, "/api/auth/logout", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/logout = %d, want 200", rec.Code)
	}
	rec = env.doJSON(t, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "AdminPassword123!",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/login = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}

func TestProviderAccount_NeverLeaksSecretsAndPreservesOnMaskedUpdate(t *testing.T) {
	fakeRN := &fakeRackNerdAdapter{}
	env := newTestEnv(t, func(reg *provider.Registry) {
		reg.Register(fakeRN)
	}, nil)
	cookie := env.setupAndLogin(t)

	origKey := "RNKEY-ABCDE-12345-SECRET"
	origHash := "RNHASH-98765-ZYXWV-SECRET"

	// Create RackNerd account.
	createRec := env.doJSON(t, http.MethodPost, "/api/providers/accounts", map[string]any{
		"provider_type": "racknerd_solusvm",
		"name":          "RackNerd-ddrn0",
		"enabled":       true,
		"credentials": map[string]string{
			"key":       origKey,
			"hash":      origHash,
			"panel_url": "https://ctrl.racknerd.com",
		},
		"config": map[string]any{
			"panel_url": "https://ctrl.racknerd.com",
		},
	}, cookie)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/providers/accounts = %d, want 201 (%s)", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), origKey) || strings.Contains(createRec.Body.String(), origHash) {
		t.Fatalf("POST response leaked plaintext secrets: %s", createRec.Body.String())
	}

	var created struct {
		ID          int64             `json:"id"`
		Credentials map[string]string `json:"credentials"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created account: %v", err)
	}

	// GET accounts never exposes plaintext secrets.
	listRec := env.doJSON(t, http.MethodGet, "/api/providers/accounts", nil, cookie)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/providers/accounts = %d, want 200", listRec.Code)
	}
	if strings.Contains(listRec.Body.String(), origKey) || strings.Contains(listRec.Body.String(), origHash) {
		t.Fatalf("GET accounts leaked plaintext secrets: %s", listRec.Body.String())
	}
	if !strings.Contains(listRec.Body.String(), crypto.MaskedSentinel) {
		t.Fatalf("expected masked sentinel in GET accounts response: %s", listRec.Body.String())
	}

	// PUT with masked placeholder "********" and empty string must preserve original decrypted secrets in DB.
	putRec := env.doJSON(t, http.MethodPut, fmt.Sprintf("/api/providers/accounts/%d", created.ID), map[string]any{
		"name":    "RackNerd-ddrn0-renamed",
		"enabled": true,
		"credentials": map[string]string{
			"key":       crypto.MaskedSentinel,
			"hash":      "",
			"panel_url": "https://ctrl.racknerd.com",
		},
		"config": map[string]any{
			"panel_url": "https://ctrl.racknerd.com",
		},
	}, cookie)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/providers/accounts/%d = %d, want 200 (%s)", created.ID, putRec.Code, putRec.Body.String())
	}
	if strings.Contains(putRec.Body.String(), origKey) || strings.Contains(putRec.Body.String(), origHash) {
		t.Fatalf("PUT response leaked plaintext secrets: %s", putRec.Body.String())
	}

	// Verify stored encrypted credentials in SQLite still decrypt to the original secrets!
	acct, err := env.db.GetProviderAccount(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("GetProviderAccount: %v", err)
	}
	if acct.Name != "RackNerd-ddrn0-renamed" {
		t.Fatalf("account name = %q, want RackNerd-ddrn0-renamed", acct.Name)
	}
	plainBytes, err := env.box.Decrypt(acct.CredentialsEnc)
	if err != nil {
		t.Fatalf("Decrypt credentials: %v", err)
	}
	var storedCreds map[string]string
	if err := json.Unmarshal(plainBytes, &storedCreds); err != nil {
		t.Fatalf("unmarshal stored creds: %v", err)
	}
	if storedCreds["key"] != origKey || storedCreds["hash"] != origHash {
		t.Fatalf("masked PUT overwrote secrets! got key=%q hash=%q, want original values", storedCreds["key"], storedCreds["hash"])
	}

	// Verify POST /test succeeds with preserved original credentials.
	testRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/providers/accounts/%d/test", created.ID), nil, cookie)
	if testRec.Code != http.StatusOK {
		t.Fatalf("POST /test = %d, want 200 (%s)", testRec.Code, testRec.Body.String())
	}

	// Verify GET /api/providers/tencent/cam-policy returns least-privilege read-only actions.
	camRec := env.doJSON(t, http.MethodGet, "/api/providers/tencent/cam-policy", nil, cookie)
	if camRec.Code != http.StatusOK {
		t.Fatalf("GET cam-policy = %d, want 200", camRec.Code)
	}
	for _, action := range []string{
		"lighthouse:DescribeInstances",
		"lighthouse:DescribeInstancesTrafficPackages",
		"cvm:DescribeInstances",
		"monitor:GetMonitorData",
	} {
		if !strings.Contains(camRec.Body.String(), action) {
			t.Fatalf("cam-policy missing %q: %s", action, camRec.Body.String())
		}
	}
}

func TestNotificationChannel_MasksSMTPPasswordAndSupportsTestSend(t *testing.T) {
	recNotifier := &recordingEmailNotifier{inner: notify.NewEmailNotifier()}
	env := newTestEnv(t, nil, func(reg *notify.Registry) {
		reg.Register(notify.ChannelMeta{
			Type:        "email",
			DisplayName: "邮件 (SMTP)",
			Implemented: true,
			Description: "SMTP",
		}, recNotifier)
	})
	cookie := env.setupAndLogin(t)

	// GET /api/channels/types returns email active + 5 reserved stubs.
	typesRec := env.doJSON(t, http.MethodGet, "/api/channels/types", nil, cookie)
	if typesRec.Code != http.StatusOK {
		t.Fatalf("GET /api/channels/types = %d, want 200", typesRec.Code)
	}
	var types []notify.ChannelMeta
	if err := json.Unmarshal(typesRec.Body.Bytes(), &types); err != nil {
		t.Fatalf("decode channel types: %v", err)
	}
	if len(types) != 6 {
		t.Fatalf("expected 6 channel types, got %d", len(types))
	}

	smtpPass := "MySuperSecretSMTPPass!2026"
	createRec := env.doJSON(t, http.MethodPost, "/api/channels", map[string]any{
		"type":    "email",
		"name":    "默认邮件告警",
		"enabled": true,
		"config": map[string]any{
			"host":         "smtp.example.com",
			"port":         587,
			"encryption":   "starttls",
			"username":     "alerts@example.com",
			"password":     smtpPass,
			"from_address": "alerts@example.com",
			"from_name":    "ServerMonitor",
			"to_addresses": []string{"ops@example.com"},
		},
	}, cookie)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/channels = %d, want 201 (%s)", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), smtpPass) {
		t.Fatalf("POST /api/channels leaked SMTP password: %s", createRec.Body.String())
	}

	var ch struct {
		ID     int64          `json:"id"`
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &ch); err != nil {
		t.Fatalf("decode channel: %v", err)
	}

	// GET /api/channels masks password.
	listRec := env.doJSON(t, http.MethodGet, "/api/channels", nil, cookie)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/channels = %d, want 200", listRec.Code)
	}
	if strings.Contains(listRec.Body.String(), smtpPass) {
		t.Fatalf("GET /api/channels leaked SMTP password: %s", listRec.Body.String())
	}

	// PUT with empty password must preserve stored SMTP password.
	putRec := env.doJSON(t, http.MethodPut, fmt.Sprintf("/api/channels/%d", ch.ID), map[string]any{
		"name":    "默认邮件告警-已更新",
		"enabled": true,
		"config": map[string]any{
			"host":         "smtp.example.com",
			"port":         587,
			"encryption":   "starttls",
			"username":     "alerts@example.com",
			"password":     "",
			"from_address": "alerts@example.com",
			"from_name":    "ServerMonitor",
			"to_addresses": []string{"ops@example.com", "admin@example.com"},
		},
	}, cookie)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/channels/%d = %d, want 200 (%s)", ch.ID, putRec.Code, putRec.Body.String())
	}
	if strings.Contains(putRec.Body.String(), smtpPass) {
		t.Fatalf("PUT /api/channels leaked SMTP password: %s", putRec.Body.String())
	}

	// Configure settings external_url & timezone, then trigger POST /api/channels/{id}/test.
	setRec := env.doJSON(t, http.MethodPut, "/api/settings", map[string]string{
		"timezone":     "Asia/Shanghai",
		"external_url": "https://monitor.example.com",
	}, cookie)
	if setRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings = %d, want 200 (%s)", setRec.Code, setRec.Body.String())
	}

	testRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/channels/%d/test", ch.ID), nil, cookie)
	if testRec.Code != http.StatusOK {
		t.Fatalf("POST /api/channels/%d/test = %d, want 200 (%s)", ch.ID, testRec.Code, testRec.Body.String())
	}

	recNotifier.mu.Lock()
	sendCnt := recNotifier.sendCnt
	lastCfgBytes := append([]byte(nil), recNotifier.lastCfg...)
	lastMsg := recNotifier.lastMsg
	recNotifier.mu.Unlock()

	if sendCnt != 1 {
		t.Fatalf("expected 1 test send, got %d", sendCnt)
	}
	var sentCfg notify.EmailConfig
	if err := json.Unmarshal(lastCfgBytes, &sentCfg); err != nil {
		t.Fatalf("unmarshal sent email cfg: %v", err)
	}
	if sentCfg.Password != smtpPass {
		t.Fatalf("test send used password %q, want preserved original secret", sentCfg.Password)
	}
	if len(sentCfg.ToAddresses) != 2 {
		t.Fatalf("expected 2 recipients after PUT, got %v", sentCfg.ToAddresses)
	}
	if lastMsg.Timezone != "Asia/Shanghai" || lastMsg.DashboardURL != "https://monitor.example.com" {
		t.Fatalf("unexpected test alert message metadata: %+v", lastMsg)
	}
}

func TestServerCRUD_MetricsResolutionSwitchingAndInstallScript(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	cookie := env.setupAndLogin(t)

	// Set external_url setting for install-script verification.
	_ = env.doJSON(t, http.MethodPut, "/api/settings", map[string]string{
		"timezone":     "Asia/Shanghai",
		"external_url": "https://panel.myvps.example",
	}, cookie)

	// Create server.
	createRec := env.doJSON(t, http.MethodPost, "/api/servers", map[string]any{
		"name":       "ddrn0",
		"group_tag":  "RackNerd",
		"display_ip": "192.3.81.206",
		"region":     "New York",
		"notes":      "1GB Ubuntu 18.04",
	}, cookie)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/servers = %d, want 201 (%s)", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Server struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"server"`
		AgentToken    string `json:"agent_token"`
		InstallScript string `json:"install_script"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created server: %v", err)
	}
	if created.Server.ID == 0 || created.AgentToken == "" {
		t.Fatalf("expected server ID and raw agent_token, got %+v", created)
	}
	if !strings.Contains(created.InstallScript, "https://panel.myvps.example") ||
		!strings.Contains(created.InstallScript, created.AgentToken) ||
		!strings.Contains(created.InstallScript, "systemd") {
		t.Fatalf("install_script missing expected content:\n%s", created.InstallScript)
	}

	// GET /api/servers/{id}/install-script contains server URL and systemd unit.
	scriptRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d/install-script", created.Server.ID), nil, cookie)
	if scriptRec.Code != http.StatusOK {
		t.Fatalf("GET install-script = %d, want 200 (%s)", scriptRec.Code, scriptRec.Body.String())
	}
	var scriptResp struct {
		Script    string `json:"script"`
		ServerURL string `json:"server_url"`
	}
	if err := json.Unmarshal(scriptRec.Body.Bytes(), &scriptResp); err != nil {
		t.Fatalf("decode install-script: %v", err)
	}
	if scriptResp.ServerURL != "https://panel.myvps.example" ||
		!strings.Contains(scriptResp.Script, "https://panel.myvps.example") ||
		!strings.Contains(scriptResp.Script, "[Unit]") ||
		!strings.Contains(scriptResp.Script, "servermonitor-agent.service") {
		t.Fatalf("install-script missing server URL or systemd unit:\n%s", scriptResp.Script)
	}

	// Seed raw metric (now-30m) and 1h rollup metric (now-10d).
	now := time.Now().UTC().Unix()
	if err := env.db.InsertAgentMetric(context.Background(), &storage.AgentMetric{
		ServerID:       created.Server.ID,
		TS:             now - 1800,
		CPUPct:         23.5,
		MemUsedBytes:   400_000_000,
		MemTotalBytes:  1_000_000_000,
		DiskUsedBytes:  11_000_000_000,
		DiskTotalBytes: 25_000_000_000,
		Load1:          0.42,
		RxBps:          1_200_000,
		TxBps:          3_400_000,
		UptimeSec:      86400,
	}); err != nil {
		t.Fatalf("InsertAgentMetric: %v", err)
	}
	if err := env.db.UpsertAgentRollup(context.Background(), &storage.AgentRollup{
		ServerID:    created.Server.ID,
		Granularity: "1h",
		TS:          now - 10*86400,
		CPUAvg:      18.0,
		CPUMax:      45.0,
		MemPctAvg:   42.5,
		DiskPctAvg:  44.0,
		RxBpsAvg:    900_000,
		RxBpsMax:    2_000_000,
		TxBpsAvg:    2_100_000,
		TxBpsMax:    5_000_000,
	}); err != nil {
		t.Fatalf("UpsertAgentRollup: %v", err)
	}

	// 1h range -> raw resolution.
	rawRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d/metrics?from=%d&to=%d", created.Server.ID, now-3600, now), nil, cookie)
	if rawRec.Code != http.StatusOK {
		t.Fatalf("GET metrics 1h = %d, want 200 (%s)", rawRec.Code, rawRec.Body.String())
	}
	var rawResp struct {
		Resolution   string           `json:"resolution"`
		AgentMetrics []map[string]any `json:"agent_metrics"`
	}
	if err := json.Unmarshal(rawRec.Body.Bytes(), &rawResp); err != nil {
		t.Fatalf("decode raw metrics: %v", err)
	}
	if rawResp.Resolution != "raw" || len(rawResp.AgentMetrics) != 1 {
		t.Fatalf("1h query expected resolution=raw and 1 point, got res=%q len=%d", rawResp.Resolution, len(rawResp.AgentMetrics))
	}
	if rawResp.AgentMetrics[0]["cpu_pct"] != 23.5 || rawResp.AgentMetrics[0]["mem_pct"] != 40.0 || rawResp.AgentMetrics[0]["load1"] != 0.42 {
		t.Fatalf("unexpected raw metric unified fields: %+v", rawResp.AgentMetrics[0])
	}

	// 30d range -> 1h rollup resolution.
	rollupRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d/metrics?from=%d&to=%d", created.Server.ID, now-30*86400, now), nil, cookie)
	if rollupRec.Code != http.StatusOK {
		t.Fatalf("GET metrics 30d = %d, want 200 (%s)", rollupRec.Code, rollupRec.Body.String())
	}
	var rollupResp struct {
		Resolution   string           `json:"resolution"`
		AgentMetrics []map[string]any `json:"agent_metrics"`
	}
	if err := json.Unmarshal(rollupRec.Body.Bytes(), &rollupResp); err != nil {
		t.Fatalf("decode rollup metrics: %v", err)
	}
	if rollupResp.Resolution != "1h" || len(rollupResp.AgentMetrics) != 1 {
		t.Fatalf("30d query expected resolution=1h and 1 point, got res=%q len=%d", rollupResp.Resolution, len(rollupResp.AgentMetrics))
	}
	if rollupResp.AgentMetrics[0]["cpu_pct"] != 18.0 || rollupResp.AgentMetrics[0]["mem_pct_avg"] != 42.5 {
		t.Fatalf("unexpected 1h rollup fields: %+v", rollupResp.AgentMetrics[0])
	}
	if _, hasLoad := rollupResp.AgentMetrics[0]["load1"]; hasLoad {
		t.Fatalf("expected 1h rollup point to omit load1, got: %+v", rollupResp.AgentMetrics[0])
	}

	// Verify 24h -> 1m and 7d -> 5m resolution switching too.
	r1m := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d/metrics?from=%d&to=%d", created.Server.ID, now-24*3600, now), nil, cookie)
	var m1m struct {
		Resolution string `json:"resolution"`
	}
	_ = json.Unmarshal(r1m.Body.Bytes(), &m1m)
	if m1m.Resolution != "1m" {
		t.Fatalf("24h query expected resolution=1m, got %q", m1m.Resolution)
	}
	r5m := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d/metrics?from=%d&to=%d", created.Server.ID, now-7*86400, now), nil, cookie)
	var m5m struct {
		Resolution string `json:"resolution"`
	}
	_ = json.Unmarshal(r5m.Body.Bytes(), &m5m)
	if m5m.Resolution != "5m" {
		t.Fatalf("7d query expected resolution=5m, got %q", m5m.Resolution)
	}

	// Verify agent HTTPS POST push authenticates with the created token and marks server online.
	pushReq := httptest.NewRequest(http.MethodPost, "/api/agent/push", strings.NewReader(fmt.Sprintf(
		`{"ts":%d,"cpu_pct":14.2,"mem_used_bytes":300000000,"mem_total_bytes":1000000000,"disk_used_bytes":5000000000,"disk_total_bytes":25000000000,"load1":0.15,"rx_bps":100000,"tx_bps":200000,"uptime_sec":3600}`,
		now,
	)))
	pushReq.Header.Set("Authorization", "Bearer "+created.AgentToken)
	pushReq.Header.Set("Content-Type", "application/json")
	pushRec := httptest.NewRecorder()
	env.router.ServeHTTP(pushRec, pushReq)
	if pushRec.Code != http.StatusOK && pushRec.Code != http.StatusAccepted && pushRec.Code != http.StatusNoContent {
		t.Fatalf("POST /api/agent/push = %d (%s)", pushRec.Code, pushRec.Body.String())
	}

	// Rotate agent token updates hash in DB.
	oldServer, _ := env.db.GetServer(context.Background(), created.Server.ID)
	rotRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/servers/%d/rotate-token", created.Server.ID), nil, cookie)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("POST rotate-token = %d, want 200", rotRec.Code)
	}
	newServer, _ := env.db.GetServer(context.Background(), created.Server.ID)
	if newServer.AgentTokenHash == oldServer.AgentTokenHash {
		t.Fatal("expected rotate-token to change agent_token_hash")
	}

	// Agent binary download allowlist & path traversal rejection.
	if err := os.MkdirAll(env.binDir, 0755); err != nil {
		t.Fatalf("mkdir binDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(env.binDir, "servermonitor-agent-linux-amd64"), []byte("ELF-FAKE"), 0755); err != nil {
		t.Fatalf("write fake agent bin: %v", err)
	}
	dlOK := env.doJSON(t, http.MethodGet, "/api/agent/download/amd64", nil)
	if dlOK.Code != http.StatusOK || dlOK.Body.String() != "ELF-FAKE" {
		t.Fatalf("GET /api/agent/download/amd64 = %d body=%q, want 200 ELF-FAKE", dlOK.Code, dlOK.Body.String())
	}
	dlBad := env.doJSON(t, http.MethodGet, "/api/agent/download/windows", nil)
	if dlBad.Code != http.StatusBadRequest && dlBad.Code != http.StatusNotFound {
		t.Fatalf("GET /api/agent/download/windows = %d, want 400/404", dlBad.Code)
	}
}

func TestProviderBindingAndManualSync_EndToEnd(t *testing.T) {
	now := time.Now().UTC()
	fakeRN := &fakeRackNerdAdapter{
		quota: &provider.TrafficQuotaSnapshot{
			Timestamp:        now,
			TotalBytes:       2_147_483_648_000,
			UsedBytes:        1_825_361_100_800,
			FreeBytes:        322_122_547_200,
			UsedPct:          85.0,
			BillingDirection: provider.BillingDirectionBoth,
			CycleKey:         "rn-2026-12",
		},
	}
	env := newTestEnv(t, func(reg *provider.Registry) {
		reg.Register(fakeRN)
	}, nil)
	cookie := env.setupAndLogin(t)

	// 1. Create server.
	srvRec := env.doJSON(t, http.MethodPost, "/api/servers", map[string]any{
		"name": "ddrn0",
	}, cookie)
	if srvRec.Code != http.StatusCreated {
		t.Fatalf("create server = %d (%s)", srvRec.Code, srvRec.Body.String())
	}
	var srvResp struct {
		Server struct {
			ID int64 `json:"id"`
		} `json:"server"`
	}
	_ = json.Unmarshal(srvRec.Body.Bytes(), &srvResp)

	// 2. Create RackNerd account.
	accRec := env.doJSON(t, http.MethodPost, "/api/providers/accounts", map[string]any{
		"provider_type": "racknerd_solusvm",
		"name":          "RackNerd-ddrn0",
		"enabled":       true,
		"credentials": map[string]string{
			"key":       "rn-key-123456",
			"hash":      "rn-hash-123456",
			"panel_url": "https://ctrl.racknerd.com",
		},
		"config": map[string]any{"panel_url": "https://ctrl.racknerd.com"},
	}, cookie)
	if accRec.Code != http.StatusCreated {
		t.Fatalf("create account = %d (%s)", accRec.Code, accRec.Body.String())
	}
	var accResp struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(accRec.Body.Bytes(), &accResp)

	// 3. Create provider binding.
	bindRec := env.doJSON(t, http.MethodPost, "/api/providers/bindings", map[string]any{
		"server_id":         srvResp.Server.ID,
		"account_id":        accResp.ID,
		"resource_type":     "solusvm_vps",
		"external_id":       "ddrn0-vps",
		"region":            "New York",
		"billing_mode":      "monthly_package",
		"poll_interval_sec": 300,
	}, cookie)
	if bindRec.Code != http.StatusCreated {
		t.Fatalf("create binding = %d (%s)", bindRec.Code, bindRec.Body.String())
	}
	var bindResp struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(bindRec.Body.Bytes(), &bindResp)

	// 4. Trigger manual POST /sync.
	syncRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/providers/bindings/%d/sync", bindResp.ID), nil, cookie)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("POST /sync = %d (%s)", syncRec.Code, syncRec.Body.String())
	}

	// 5. GET /api/servers/{id}/metrics returns official quota snapshot.
	from := now.Add(-1 * time.Hour).Unix()
	to := now.Add(5 * time.Minute).Unix()
	metRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d/metrics?from=%d&to=%d", srvResp.Server.ID, from, to), nil, cookie)
	if metRec.Code != http.StatusOK {
		t.Fatalf("GET metrics = %d (%s)", metRec.Code, metRec.Body.String())
	}
	var metResp struct {
		QuotaSnapshots []storage.TrafficSnapshot `json:"quota_snapshots"`
	}
	if err := json.Unmarshal(metRec.Body.Bytes(), &metResp); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	if len(metResp.QuotaSnapshots) == 0 {
		t.Fatal("expected at least 1 quota snapshot after manual sync")
	}
	gotQuota := metResp.QuotaSnapshots[len(metResp.QuotaSnapshots)-1]
	if gotQuota.UsedPct != 85.0 || gotQuota.BillingDirection != "both" {
		t.Fatalf("unexpected synced quota snapshot: %+v", gotQuota)
	}
}

func TestAlertRulesEventsAndSPAFallback(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	cookie := env.setupAndLogin(t)

	// Default 4 global alert rules are listed with parsed JSON params.
	rulesRec := env.doJSON(t, http.MethodGet, "/api/alerts/rules", nil, cookie)
	if rulesRec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts/rules = %d (%s)", rulesRec.Code, rulesRec.Body.String())
	}
	var rules []struct {
		ID         int64          `json:"id"`
		ServerID   *int64         `json:"server_id"`
		RuleType   string         `json:"rule_type"`
		Enabled    bool           `json:"enabled"`
		Params     map[string]any `json:"params"`
		ChannelIDs []int64        `json:"channel_ids"`
	}
	if err := json.Unmarshal(rulesRec.Body.Bytes(), &rules); err != nil {
		t.Fatalf("decode rules: %v", err)
	}
	if len(rules) != 4 {
		t.Fatalf("expected 4 seeded global rules, got %d", len(rules))
	}

	// Update rule without passing server_id or rule_type (matching frontend PUT contract).
	updRec := env.doJSON(t, http.MethodPut, fmt.Sprintf("/api/alerts/rules/%d", rules[0].ID), map[string]any{
		"enabled":     false,
		"params":      map[string]any{"grace_sec": 120, "recovery_sec": 30},
		"channel_ids": []int64{},
	}, cookie)
	if updRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/alerts/rules/%d = %d (%s)", rules[0].ID, updRec.Code, updRec.Body.String())
	}

	// Create server + alert events -> verify /api/alerts/events filters by status and enriches server_name.
	srvRec := env.doJSON(t, http.MethodPost, "/api/servers", map[string]any{"name": "tx-sh-01"}, cookie)
	var srvResp struct {
		Server struct {
			ID int64 `json:"id"`
		} `json:"server"`
	}
	_ = json.Unmarshal(srvRec.Body.Bytes(), &srvResp)
	srvID := srvResp.Server.ID
	_, _ = env.db.InsertAlertEvent(context.Background(), &storage.AlertEvent{
		ServerID:     &srvID,
		RuleType:     alert.RuleTypeOffline,
		Severity:     alert.SeverityCritical,
		Status:       alert.StatusFiring,
		Title:        "tx-sh-01 离线",
		NotifyStatus: "sent",
	})
	_, _ = env.db.InsertAlertEvent(context.Background(), &storage.AlertEvent{
		ServerID:     &srvID,
		RuleType:     alert.RuleTypeOffline,
		Severity:     alert.SeverityInfo,
		Status:       alert.StatusResolved,
		Title:        "tx-sh-01 已恢复",
		NotifyStatus: "sent",
	})

	evRec := env.doJSON(t, http.MethodGet, "/api/alerts/events?status=firing", nil, cookie)
	if evRec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts/events?status=firing = %d", evRec.Code)
	}
	var events []struct {
		Status     string `json:"status"`
		ServerName string `json:"server_name"`
	}
	if err := json.Unmarshal(evRec.Body.Bytes(), &events); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	if len(events) != 1 || events[0].Status != "firing" || events[0].ServerName != "tx-sh-01" {
		t.Fatalf("unexpected filtered alert events: %+v", events)
	}

	// Unauthenticated /api/ws/live is rejected with 401.
	ws401 := env.doJSON(t, http.MethodGet, "/api/ws/live", nil)
	if ws401.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/ws/live = %d, want 401", ws401.Code)
	}

	// Verify SPA fallback serves HTML for client routes and 404 JSON for unknown API paths.
	spaRec := env.doJSON(t, http.MethodGet, "/servers/1", nil)
	if spaRec.Code != http.StatusOK || !strings.Contains(spaRec.Body.String(), "<html") {
		t.Fatalf("SPA fallback GET /servers/1 = %d body=%q", spaRec.Code, spaRec.Body.String())
	}
	api404 := env.doJSON(t, http.MethodGet, "/api/does-not-exist", nil, cookie)
	if api404.Code != http.StatusNotFound {
		t.Fatalf("unknown API GET /api/does-not-exist = %d, want 404", api404.Code)
	}
}

func TestLocalTrafficQuota_EndToEndFallbackAndOfficialPrecedence(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	cookie := env.setupAndLogin(t)

	srvRec := env.doJSON(t, http.MethodPost, "/api/servers", map[string]any{
		"name":       "ddrn0",
		"group_tag":  "RackNerd",
		"display_ip": "192.3.81.206",
	}, cookie)
	if srvRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/servers = %d: %s", srvRec.Code, srvRec.Body.String())
	}
	var created struct {
		Server struct {
			ID int64 `json:"id"`
		} `json:"server"`
		AgentToken string `json:"agent_token"`
	}
	if err := json.Unmarshal(srvRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created server: %v", err)
	}

	// Enable local NIC monthly quota (2000 GiB limit, 1690 GiB starting baseline).
	const gib = int64(1024 * 1024 * 1024)
	putRec := env.doJSON(t, http.MethodPut, fmt.Sprintf("/api/servers/%d/local-quota", created.Server.ID), map[string]any{
		"enabled":             true,
		"monthly_limit_bytes": 2000 * gib,
		"billing_direction":   "both",
		"reset_day":           1,
		"baseline_used_bytes": 1690 * gib,
		"reset_accumulated":   true,
	}, cookie)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT local-quota = %d: %s", putRec.Code, putRec.Body.String())
	}

	// Push an agent sample 10s later -> should accumulate into local quota.
	now := time.Now().UTC().Unix()
	pushReq := httptest.NewRequest(http.MethodPost, "/api/agent/push", strings.NewReader(fmt.Sprintf(
		`{"ts":%d,"cpu_pct":12,"mem_used_bytes":500,"mem_total_bytes":1000,"disk_used_bytes":200,"disk_total_bytes":1000,"rx_bps":8000000,"tx_bps":8000000}`,
		now+10,
	)))
	pushReq.Header.Set("Authorization", "Bearer "+created.AgentToken)
	pushReq.Header.Set("Content-Type", "application/json")
	pushRec := httptest.NewRecorder()
	env.router.ServeHTTP(pushRec, pushReq)
	if pushRec.Code != http.StatusOK {
		t.Fatalf("POST /api/agent/push = %d: %s", pushRec.Code, pushRec.Body.String())
	}

	// GET server returns effective local_both quota + local_quota config.
	getRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d", created.Server.ID), nil, cookie)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET server = %d: %s", getRec.Code, getRec.Body.String())
	}
	var srvDetail struct {
		LatestQuota *storage.TrafficSnapshot    `json:"latest_quota"`
		LocalQuota  *storage.ServerTrafficQuota `json:"local_quota"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &srvDetail); err != nil {
		t.Fatalf("decode server detail: %v", err)
	}
	if srvDetail.LatestQuota == nil || srvDetail.LatestQuota.BillingDirection != "local_both" {
		t.Fatalf("expected local_both effective quota, got %+v", srvDetail.LatestQuota)
	}
	if srvDetail.LatestQuota.UsedBytes < 1690*gib+20_000_000 {
		t.Fatalf("expected accumulated bytes >= baseline+20MB, got %d", srvDetail.LatestQuota.UsedBytes)
	}
	if srvDetail.LocalQuota == nil || !srvDetail.LocalQuota.Enabled {
		t.Fatalf("expected local_quota.enabled=true, got %+v", srvDetail.LocalQuota)
	}

	// Metrics endpoint returns local quota snapshots for Bandwidth Graph.
	mRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/servers/%d/metrics?from=%d&to=%d", created.Server.ID, now-3600, now+60), nil, cookie)
	if mRec.Code != http.StatusOK {
		t.Fatalf("GET metrics = %d: %s", mRec.Code, mRec.Body.String())
	}
	var mBody struct {
		QuotaSnapshots []storage.TrafficSnapshot `json:"quota_snapshots"`
	}
	if err := json.Unmarshal(mRec.Body.Bytes(), &mBody); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	if len(mBody.QuotaSnapshots) == 0 || mBody.QuotaSnapshots[0].BillingDirection != "local_both" {
		t.Fatalf("expected local_both quota_snapshots, got %+v", mBody.QuotaSnapshots)
	}
}

func TestAlertEvents_MarkReadAndUnreadCountEndpoints(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	cookie := env.setupAndLogin(t)

	s1Rec := env.doJSON(t, http.MethodPost, "/api/servers", map[string]any{"name": "ddrn0"}, cookie)
	s2Rec := env.doJSON(t, http.MethodPost, "/api/servers", map[string]any{"name": "tx-kr"}, cookie)
	var s1, s2 struct {
		Server struct {
			ID int64 `json:"id"`
		} `json:"server"`
	}
	_ = json.Unmarshal(s1Rec.Body.Bytes(), &s1)
	_ = json.Unmarshal(s2Rec.Body.Bytes(), &s2)

	e1, _ := env.db.InsertAlertEvent(context.Background(), &storage.AlertEvent{
		ServerID: &s1.Server.ID, RuleType: alert.RuleTypeOffline, Severity: alert.SeverityCritical, Status: alert.StatusFiring, Title: "ddrn0 offline",
	})
	_, _ = env.db.InsertAlertEvent(context.Background(), &storage.AlertEvent{
		ServerID: &s1.Server.ID, RuleType: alert.RuleTypeTrafficQuota, Severity: alert.SeverityWarning, Status: alert.StatusFiring, Title: "ddrn0 80%",
	})
	_, _ = env.db.InsertAlertEvent(context.Background(), &storage.AlertEvent{
		ServerID: &s2.Server.ID, RuleType: alert.RuleTypeOffline, Severity: alert.SeverityCritical, Status: alert.StatusFiring, Title: "tx-kr offline",
	})

	// Unread count == 3.
	cntRec := env.doJSON(t, http.MethodGet, "/api/alerts/events/unread-count", nil, cookie)
	if cntRec.Code != http.StatusOK || !strings.Contains(cntRec.Body.String(), `"unread":3`) {
		t.Fatalf("GET unread-count = %d %s", cntRec.Code, cntRec.Body.String())
	}

	// Mark single event read.
	readOne := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/alerts/events/%d/read", e1), nil, cookie)
	if readOne.Code != http.StatusOK || !strings.Contains(readOne.Body.String(), `"is_read":true`) {
		t.Fatalf("POST event read = %d %s", readOne.Code, readOne.Body.String())
	}
	read404 := env.doJSON(t, http.MethodPost, "/api/alerts/events/999999/read", nil, cookie)
	if read404.Code != http.StatusNotFound {
		t.Fatalf("POST missing event read = %d, want 404", read404.Code)
	}

	// Filter unread=true returns 2 events.
	unreadRec := env.doJSON(t, http.MethodGet, "/api/alerts/events?unread=true", nil, cookie)
	var unreadEvents []struct {
		ID     int64 `json:"id"`
		IsRead bool  `json:"is_read"`
	}
	_ = json.Unmarshal(unreadRec.Body.Bytes(), &unreadEvents)
	if len(unreadEvents) != 2 {
		t.Fatalf("unread=true returned %d events, want 2", len(unreadEvents))
	}

	// Mark all read for s1 only.
	readS1 := env.doJSON(t, http.MethodPost, "/api/alerts/events/read-all", map[string]any{"server_id": s1.Server.ID}, cookie)
	if readS1.Code != http.StatusOK || !strings.Contains(readS1.Body.String(), `"marked":1`) {
		t.Fatalf("POST read-all(s1) = %d %s", readS1.Code, readS1.Body.String())
	}

	cntRec2 := env.doJSON(t, http.MethodGet, "/api/alerts/events/unread-count", nil, cookie)
	if !strings.Contains(cntRec2.Body.String(), `"unread":1`) {
		t.Fatalf("expected unread=1 after s1 read-all, got %s", cntRec2.Body.String())
	}

	// Mark all remaining read globally.
	readAll := env.doJSON(t, http.MethodPost, "/api/alerts/events/read-all", nil, cookie)
	if readAll.Code != http.StatusOK || !strings.Contains(readAll.Body.String(), `"marked":1`) {
		t.Fatalf("POST read-all(global) = %d %s", readAll.Code, readAll.Body.String())
	}
	cntRec3 := env.doJSON(t, http.MethodGet, "/api/alerts/events/unread-count", nil, cookie)
	if !strings.Contains(cntRec3.Body.String(), `"unread":0`) {
		t.Fatalf("expected unread=0 after global read-all, got %s", cntRec3.Body.String())
	}
}
