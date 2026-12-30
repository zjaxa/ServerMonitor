package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/provider"
	"github.com/jay/servermonitor/internal/provider/racknerd"
	"github.com/jay/servermonitor/internal/provider/tencent"
	"github.com/jay/servermonitor/internal/storage"
)

type providerAccountRequest struct {
	ProviderType string            `json:"provider_type"`
	Name         string            `json:"name"`
	Enabled      *bool             `json:"enabled"`
	Credentials  map[string]string `json:"credentials"`
	Config       map[string]any    `json:"config"`
}

type providerAccountResponse struct {
	ID           int64             `json:"id"`
	ProviderType string            `json:"provider_type"`
	Name         string            `json:"name"`
	Enabled      bool              `json:"enabled"`
	Credentials  map[string]string `json:"credentials"`
	Config       json.RawMessage   `json:"config"`
	CreatedAt    int64             `json:"created_at"`
	UpdatedAt    int64             `json:"updated_at"`
}

type bindingRequest struct {
	ServerID                int64           `json:"server_id"`
	AccountID               int64           `json:"account_id"`
	ResourceType            string          `json:"resource_type"`
	ExternalID              string          `json:"external_id"`
	Region                  string          `json:"region"`
	BillingMode             string          `json:"billing_mode"`
	CustomMonthlyQuotaBytes json.RawMessage `json:"custom_monthly_quota_bytes"`
	PollIntervalSec         *int            `json:"poll_interval_sec"`
}

type bindingResponse struct {
	ID                      int64  `json:"id"`
	ServerID                int64  `json:"server_id"`
	AccountID               int64  `json:"account_id"`
	ProviderType            string `json:"provider_type,omitempty"`
	AccountName             string `json:"account_name,omitempty"`
	ResourceType            string `json:"resource_type"`
	ExternalID              string `json:"external_id"`
	Region                  string `json:"region"`
	BillingMode             string `json:"billing_mode"`
	CustomMonthlyQuotaBytes int64  `json:"custom_monthly_quota_bytes"`
	PollIntervalSec         int    `json:"poll_interval_sec"`
	LastSyncAt              *int64 `json:"last_sync_at"`
	LastSyncStatus          string `json:"last_sync_status"`
	LastSyncError           string `json:"last_sync_error"`
	FirstErrorAt            *int64 `json:"first_error_at,omitempty"`
	CreatedAt               int64  `json:"created_at"`
	UpdatedAt               int64  `json:"updated_at"`
}

func (s *apiServer) handleListProviderAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.db.ListProviderAccounts(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list provider accounts")
		return
	}

	out := make([]providerAccountResponse, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, s.toProviderAccountResponse(a))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *apiServer) handleCreateProviderAccount(w http.ResponseWriter, r *http.Request) {
	var req providerAccountRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	req.ProviderType = strings.TrimSpace(req.ProviderType)
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "account name is required")
		return
	}
	if req.ProviderType != provider.ProviderTypeRackNerd && req.ProviderType != provider.ProviderTypeTencent {
		if s.providers == nil {
			writeJSONError(w, http.StatusBadRequest, "unsupported provider_type")
			return
		}
		if _, ok := s.providers.Get(req.ProviderType); !ok {
			writeJSONError(w, http.StatusBadRequest, "unsupported provider_type")
			return
		}
	}

	creds, cfgMap, err := normalizeNewProviderCredentials(req.ProviderType, req.Credentials, req.Config)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	credsBytes, err := json.Marshal(creds)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encode credentials")
		return
	}
	credsEnc, err := s.box.Encrypt(credsBytes)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encrypt credentials")
		return
	}

	cfgBytes, err := json.Marshal(cfgMap)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encode provider config")
		return
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	acct := &storage.ProviderAccount{
		ProviderType:   req.ProviderType,
		Name:           req.Name,
		CredentialsEnc: credsEnc,
		ConfigJSON:     string(cfgBytes),
		Enabled:        enabled,
	}
	if _, err := s.db.CreateProviderAccount(r.Context(), acct); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create provider account")
		return
	}

	writeJSON(w, http.StatusCreated, s.toProviderAccountResponse(*acct))
}

func (s *apiServer) handleUpdateProviderAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	existing, err := s.db.GetProviderAccount(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider account not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load provider account")
		return
	}

	var req providerAccountRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if name := strings.TrimSpace(req.Name); name != "" {
		existing.Name = name
	}
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}

	existingCreds, err := s.decryptProviderCreds(existing.CredentialsEnc)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to decrypt existing credentials")
		return
	}

	mergedCreds := mergeProviderCredentials(existing.ProviderType, existingCreds, req.Credentials)

	cfgMap := map[string]any{}
	if strings.TrimSpace(existing.ConfigJSON) != "" {
		_ = json.Unmarshal([]byte(existing.ConfigJSON), &cfgMap)
	}
	if req.Config != nil {
		cfgMap = req.Config
	}
	if err := syncPanelURL(existing.ProviderType, mergedCreds, cfgMap); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	credsBytes, err := json.Marshal(mergedCreds)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encode credentials")
		return
	}
	credsEnc, err := s.box.Encrypt(credsBytes)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encrypt credentials")
		return
	}
	cfgBytes, err := json.Marshal(cfgMap)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encode provider config")
		return
	}

	existing.CredentialsEnc = credsEnc
	existing.ConfigJSON = string(cfgBytes)

	if err := s.db.UpdateProviderAccount(r.Context(), existing); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider account not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to update provider account")
		return
	}

	updated, err := s.db.GetProviderAccount(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load updated provider account")
		return
	}
	writeJSON(w, http.StatusOK, s.toProviderAccountResponse(*updated))
}

func (s *apiServer) handleDeleteProviderAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.db.DeleteProviderAccount(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider account not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to delete provider account")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *apiServer) handleTestProviderAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	acct, err := s.db.GetProviderAccount(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider account not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load provider account")
		return
	}

	adapter, ok := s.providers.Get(acct.ProviderType)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "provider adapter not registered")
		return
	}
	creds, err := s.decryptProviderCreds(acct.CredentialsEnc)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to decrypt credentials")
		return
	}
	acctCfg := parseAccountConfig(acct.ConfigJSON)

	if err := adapter.ValidateCredentials(r.Context(), provider.RawCredentials(creds), acctCfg); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": redactSecrets(err.Error(), secretValuesFromMap(creds)...),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "连接测试成功",
	})
}

func (s *apiServer) handleDiscoverProviderAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	acct, err := s.db.GetProviderAccount(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider account not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load provider account")
		return
	}

	adapter, ok := s.providers.Get(acct.ProviderType)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "provider adapter not registered")
		return
	}
	if !adapter.Capabilities().SupportsDiscovery {
		writeJSONError(w, http.StatusBadRequest, "provider does not support instance discovery")
		return
	}

	creds, err := s.decryptProviderCreds(acct.CredentialsEnc)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to decrypt credentials")
		return
	}
	acctCfg := parseAccountConfig(acct.ConfigJSON)

	resources, err := adapter.DiscoverResources(r.Context(), provider.RawCredentials(creds), acctCfg)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, redactSecrets(err.Error(), secretValuesFromMap(creds)...))
		return
	}
	if resources == nil {
		resources = []provider.DiscoveredResource{}
	}
	writeJSON(w, http.StatusOK, resources)
}

func (s *apiServer) handleTencentCAMPolicy(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"policy": tencent.ReadOnlyCAMPolicyJSON(),
	})
}

func (s *apiServer) handleListProviderBindings(w http.ResponseWriter, r *http.Request) {
	bindings, err := s.db.ListProviderBindings(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list provider bindings")
		return
	}
	acctByID := s.loadAccountMap(r.Context())
	out := make([]bindingResponse, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, toBindingResponse(b, acctByID))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *apiServer) handleCreateProviderBinding(w http.ResponseWriter, r *http.Request) {
	var req bindingRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ServerID <= 0 || req.AccountID <= 0 {
		writeJSONError(w, http.StatusBadRequest, "server_id and account_id are required")
		return
	}
	if _, err := s.db.GetServer(r.Context(), req.ServerID); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to verify server")
		return
	}
	acct, err := s.db.GetProviderAccount(r.Context(), req.AccountID)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider account not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to verify provider account")
		return
	}

	req.ResourceType = strings.TrimSpace(req.ResourceType)
	switch req.ResourceType {
	case provider.ResourceTypeSolusVMVPS, provider.ResourceTypeLighthouse, provider.ResourceTypeCVM:
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid resource_type")
		return
	}

	extID := strings.TrimSpace(req.ExternalID)
	if extID == "" {
		if req.ResourceType == provider.ResourceTypeSolusVMVPS {
			extID = fmt.Sprintf("solusvm-%d", acct.ID)
		} else {
			writeJSONError(w, http.StatusBadRequest, "external_id is required")
			return
		}
	}

	pollSec := 300
	if req.PollIntervalSec != nil && *req.PollIntervalSec > 0 {
		pollSec = *req.PollIntervalSec
	}
	var customQuota int64
	if q, set, err := parseNullableInt64(req.CustomMonthlyQuotaBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid custom_monthly_quota_bytes")
		return
	} else if set && q > 0 {
		customQuota = q
	}

	binding := &storage.ProviderBinding{
		ServerID:                req.ServerID,
		AccountID:               req.AccountID,
		ResourceType:            req.ResourceType,
		ExternalID:              extID,
		Region:                  strings.TrimSpace(req.Region),
		BillingMode:             strings.TrimSpace(req.BillingMode),
		CustomMonthlyQuotaBytes: customQuota,
		PollIntervalSec:         pollSec,
	}
	if _, err := s.db.CreateProviderBinding(r.Context(), binding); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create provider binding")
		return
	}

	// Trigger asynchronous initial backfill (if supported) and sync for newly bound resource.
	if s.poller != nil && s.baseCtx.Err() == nil {
		supportsBW := false
		if s.providers != nil {
			if adapter, ok := s.providers.Get(acct.ProviderType); ok {
				supportsBW = adapter.Capabilities().SupportsBandwidthSeries
			}
		}
		bindingID := binding.ID
		go func() {
			bgCtx, cancel := context.WithTimeout(s.baseCtx, 2*time.Minute)
			defer cancel()
			if supportsBW {
				_ = s.poller.BackfillBinding(bgCtx, bindingID, 24*time.Hour)
			}
			_ = s.poller.SyncBindingNow(bgCtx, bindingID)
		}()
	}

	acctByID := map[int64]storage.ProviderAccount{acct.ID: *acct}
	writeJSON(w, http.StatusCreated, toBindingResponse(*binding, acctByID))
}

func (s *apiServer) handleUpdateProviderBinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	existing, err := s.db.GetProviderBinding(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider binding not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load provider binding")
		return
	}

	var req bindingRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if req.ServerID > 0 {
		existing.ServerID = req.ServerID
	}
	if req.AccountID > 0 {
		existing.AccountID = req.AccountID
	}
	if rt := strings.TrimSpace(req.ResourceType); rt != "" {
		existing.ResourceType = rt
	}
	if ext := strings.TrimSpace(req.ExternalID); ext != "" {
		existing.ExternalID = ext
	}
	if region := strings.TrimSpace(req.Region); region != "" {
		existing.Region = region
	}
	if bm := strings.TrimSpace(req.BillingMode); bm != "" {
		existing.BillingMode = bm
	}
	if q, set, err := parseNullableInt64(req.CustomMonthlyQuotaBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid custom_monthly_quota_bytes")
		return
	} else if set {
		if q < 0 {
			existing.CustomMonthlyQuotaBytes = 0
		} else {
			existing.CustomMonthlyQuotaBytes = q
		}
	}
	if req.PollIntervalSec != nil && *req.PollIntervalSec > 0 {
		existing.PollIntervalSec = *req.PollIntervalSec
	}

	if err := s.db.UpdateProviderBinding(r.Context(), existing); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider binding not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to update provider binding")
		return
	}

	updated, err := s.db.GetProviderBinding(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load updated provider binding")
		return
	}
	writeJSON(w, http.StatusOK, toBindingResponse(*updated, s.loadAccountMap(r.Context())))
}

func (s *apiServer) handleDeleteProviderBinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.db.DeleteProviderBinding(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider binding not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to delete provider binding")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *apiServer) handleSyncProviderBinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.db.GetProviderBinding(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "provider binding not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load provider binding")
		return
	}
	if s.poller == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "provider poller unavailable")
		return
	}
	if err := s.poller.SyncBindingNow(r.Context(), id); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "同步完成",
	})
}

func (s *apiServer) loadAccountMap(ctx context.Context) map[int64]storage.ProviderAccount {
	accounts, err := s.db.ListProviderAccounts(ctx)
	if err != nil {
		return nil
	}
	m := make(map[int64]storage.ProviderAccount, len(accounts))
	for _, a := range accounts {
		m[a.ID] = a
	}
	return m
}

func toBindingResponse(b storage.ProviderBinding, acctByID map[int64]storage.ProviderAccount) bindingResponse {
	resp := bindingResponse{
		ID:                      b.ID,
		ServerID:                b.ServerID,
		AccountID:               b.AccountID,
		ResourceType:            b.ResourceType,
		ExternalID:              b.ExternalID,
		Region:                  b.Region,
		BillingMode:             b.BillingMode,
		CustomMonthlyQuotaBytes: b.CustomMonthlyQuotaBytes,
		PollIntervalSec:         b.PollIntervalSec,
		LastSyncAt:              b.LastSyncAt,
		LastSyncStatus:          b.LastSyncStatus,
		LastSyncError:           b.LastSyncError,
		FirstErrorAt:            b.FirstErrorAt,
		CreatedAt:               b.CreatedAt,
		UpdatedAt:               b.UpdatedAt,
	}
	if acct, ok := acctByID[b.AccountID]; ok {
		resp.ProviderType = acct.ProviderType
		resp.AccountName = acct.Name
	}
	return resp
}

func (s *apiServer) toProviderAccountResponse(a storage.ProviderAccount) providerAccountResponse {
	masked := map[string]string{}
	if creds, err := s.decryptProviderCreds(a.CredentialsEnc); err == nil {
		for k, v := range creds {
			if isNonSecretCredentialKey(k) {
				masked[k] = v
			} else {
				masked[k] = crypto.MaskSecret(v)
			}
		}
	}

	cfgRaw := json.RawMessage("{}")
	if trimmed := strings.TrimSpace(a.ConfigJSON); trimmed != "" && json.Valid([]byte(trimmed)) {
		cfgRaw = json.RawMessage(trimmed)
	}

	return providerAccountResponse{
		ID:           a.ID,
		ProviderType: a.ProviderType,
		Name:         a.Name,
		Enabled:      a.Enabled,
		Credentials:  masked,
		Config:       cfgRaw,
		CreatedAt:    a.CreatedAt,
		UpdatedAt:    a.UpdatedAt,
	}
}

func (s *apiServer) decryptProviderCreds(enc string) (map[string]string, error) {
	plain, err := s.box.Decrypt(enc)
	if err != nil {
		return nil, err
	}
	creds := map[string]string{}
	if err := json.Unmarshal(plain, &creds); err != nil {
		return nil, err
	}
	return creds, nil
}

func normalizeNewProviderCredentials(providerType string, inCreds map[string]string, inCfg map[string]any) (map[string]string, map[string]any, error) {
	creds := make(map[string]string, len(inCreds))
	for k, v := range inCreds {
		creds[k] = strings.TrimSpace(v)
	}
	cfg := map[string]any{}
	for k, v := range inCfg {
		cfg[k] = v
	}

	switch providerType {
	case provider.ProviderTypeRackNerd:
		key := firstNonEmpty(creds["key"], creds["api_key"])
		hash := firstNonEmpty(creds["hash"], creds["api_hash"])
		if crypto.IsMaskedOrEmpty(key) || crypto.IsMaskedOrEmpty(hash) {
			return nil, nil, errors.New("racknerd credentials require non-empty key and hash")
		}
		delete(creds, "api_key")
		delete(creds, "api_hash")
		creds["key"] = key
		creds["hash"] = hash
		if err := syncPanelURL(providerType, creds, cfg); err != nil {
			return nil, nil, err
		}
	case provider.ProviderTypeTencent:
		sid := firstNonEmpty(creds["secret_id"], creds["SecretId"])
		skey := firstNonEmpty(creds["secret_key"], creds["SecretKey"])
		if crypto.IsMaskedOrEmpty(sid) || crypto.IsMaskedOrEmpty(skey) {
			return nil, nil, errors.New("tencent credentials require non-empty secret_id and secret_key")
		}
		delete(creds, "SecretId")
		delete(creds, "SecretKey")
		creds["secret_id"] = sid
		creds["secret_key"] = skey
	}
	return creds, cfg, nil
}

func mergeProviderCredentials(providerType string, existing, incoming map[string]string) map[string]string {
	merged := make(map[string]string, len(existing)+len(incoming))
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range incoming {
		canonical := canonicalCredentialKey(providerType, k)
		trimmed := strings.TrimSpace(v)
		if isNonSecretCredentialKey(canonical) {
			if trimmed != "" {
				merged[canonical] = trimmed
			}
			continue
		}
		// Review Focus #3: never overwrite stored secrets with empty or masked values.
		if crypto.IsMaskedOrEmpty(trimmed) {
			continue
		}
		merged[canonical] = trimmed
	}
	return merged
}

func canonicalCredentialKey(providerType, key string) string {
	switch providerType {
	case provider.ProviderTypeRackNerd:
		switch key {
		case "api_key":
			return "key"
		case "api_hash":
			return "hash"
		}
	case provider.ProviderTypeTencent:
		switch key {
		case "SecretId":
			return "secret_id"
		case "SecretKey":
			return "secret_key"
		}
	}
	return key
}

func syncPanelURL(providerType string, creds map[string]string, cfg map[string]any) error {
	if providerType != provider.ProviderTypeRackNerd {
		return nil
	}
	panelURL := ""
	if v, ok := cfg["panel_url"].(string); ok && strings.TrimSpace(v) != "" {
		panelURL = strings.TrimSpace(v)
	}
	if panelURL == "" {
		panelURL = strings.TrimSpace(creds["panel_url"])
	}
	if panelURL == "" {
		panelURL = racknerd.DefaultPanelURL
	}
	u, err := url.Parse(panelURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("panel_url must be a valid http or https URL")
	}
	creds["panel_url"] = panelURL
	cfg["panel_url"] = panelURL
	return nil
}

func parseNullableInt64(raw json.RawMessage) (value int64, present bool, err error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return 0, false, nil
	}
	if trimmed == "null" {
		return 0, true, nil
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, true, err
	}
	return v, true, nil
}

func isNonSecretCredentialKey(key string) bool {
	return strings.EqualFold(key, "panel_url")
}

func secretValuesFromMap(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if !isNonSecretCredentialKey(k) && v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parseAccountConfig(raw string) provider.AccountConfig {
	var cfg provider.AccountConfig
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	return cfg
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
