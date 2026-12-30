package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jay/servermonitor/internal/alert"
	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/notify"
	"github.com/jay/servermonitor/internal/storage"
)

type alertRuleRequest struct {
	ServerID   *int64          `json:"server_id"`
	RuleType   string          `json:"rule_type"`
	Enabled    *bool           `json:"enabled"`
	Params     json.RawMessage `json:"params"`
	ChannelIDs []int64         `json:"channel_ids"`
}

type alertRuleResponse struct {
	ID         int64           `json:"id"`
	ServerID   *int64          `json:"server_id"`
	RuleType   string          `json:"rule_type"`
	Enabled    bool            `json:"enabled"`
	Params     json.RawMessage `json:"params"`
	ChannelIDs []int64         `json:"channel_ids"`
	CreatedAt  int64           `json:"created_at"`
	UpdatedAt  int64           `json:"updated_at"`
}

type alertEventResponse struct {
	ID           int64           `json:"id"`
	ServerID     *int64          `json:"server_id"`
	ServerName   string          `json:"server_name,omitempty"`
	RuleType     string          `json:"rule_type"`
	Severity     string          `json:"severity"`
	Status       string          `json:"status"`
	Title        string          `json:"title"`
	Detail       json.RawMessage `json:"detail"`
	NotifyStatus string          `json:"notify_status"`
	NotifyError  string          `json:"notify_error,omitempty"`
	ReadAt       *int64          `json:"read_at"`
	IsRead       bool            `json:"is_read"`
	CreatedAt    int64           `json:"created_at"`
}

type channelRequest struct {
	Type    string         `json:"type"`
	Name    string         `json:"name"`
	Enabled *bool          `json:"enabled"`
	Config  map[string]any `json:"config"`
}

type channelResponse struct {
	ID        int64          `json:"id"`
	Type      string         `json:"type"`
	Name      string         `json:"name"`
	Enabled   bool           `json:"enabled"`
	Config    map[string]any `json:"config"`
	CreatedAt int64          `json:"created_at"`
	UpdatedAt int64          `json:"updated_at"`
}

func (s *apiServer) handleListAlertRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.db.ListAlertRules(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list alert rules")
		return
	}

	var filterServerID *int64
	if raw := strings.TrimSpace(r.URL.Query().Get("server_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid server_id filter")
			return
		}
		filterServerID = &id
	}

	out := make([]alertRuleResponse, 0, len(rules))
	for _, rule := range rules {
		if filterServerID != nil && (rule.ServerID == nil || *rule.ServerID != *filterServerID) {
			continue
		}
		out = append(out, toAlertRuleResponse(rule))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *apiServer) handleCreateAlertRule(w http.ResponseWriter, r *http.Request) {
	var req alertRuleRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	req.RuleType = strings.TrimSpace(req.RuleType)
	if !isValidAlertRuleType(req.RuleType) {
		writeJSONError(w, http.StatusBadRequest, "invalid rule_type")
		return
	}
	if req.ServerID != nil {
		if _, err := s.db.GetServer(r.Context(), *req.ServerID); err != nil {
			if isNotFound(err) {
				writeJSONError(w, http.StatusNotFound, "server not found")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "failed to verify server")
			return
		}
	}

	paramsJSON := "{}"
	if trimmed := strings.TrimSpace(string(req.Params)); trimmed != "" && trimmed != "null" {
		if !json.Valid(req.Params) {
			writeJSONError(w, http.StatusBadRequest, "invalid params JSON")
			return
		}
		paramsJSON = trimmed
	}

	channelIDs := req.ChannelIDs
	if channelIDs == nil {
		channelIDs = []int64{}
	}
	channelBytes, _ := json.Marshal(channelIDs)

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	rule := &storage.AlertRule{
		ServerID:       req.ServerID,
		RuleType:       req.RuleType,
		Enabled:        enabled,
		ParamsJSON:     paramsJSON,
		ChannelIDsJSON: string(channelBytes),
	}
	if _, err := s.db.CreateAlertRule(r.Context(), rule); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create alert rule")
		return
	}
	writeJSON(w, http.StatusCreated, toAlertRuleResponse(*rule))
}

func (s *apiServer) handleUpdateAlertRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	allRules, err := s.db.ListAlertRules(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load alert rules")
		return
	}
	var existing *storage.AlertRule
	for i := range allRules {
		if allRules[i].ID == id {
			existing = &allRules[i]
			break
		}
	}
	if existing == nil {
		writeJSONError(w, http.StatusNotFound, "alert rule not found")
		return
	}

	var req alertRuleRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if rt := strings.TrimSpace(req.RuleType); rt != "" {
		if !isValidAlertRuleType(rt) {
			writeJSONError(w, http.StatusBadRequest, "invalid rule_type")
			return
		}
		existing.RuleType = rt
	}
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}
	if trimmed := strings.TrimSpace(string(req.Params)); trimmed != "" && trimmed != "null" {
		if !json.Valid(req.Params) {
			writeJSONError(w, http.StatusBadRequest, "invalid params JSON")
			return
		}
		existing.ParamsJSON = trimmed
	}
	if req.ChannelIDs != nil {
		b, _ := json.Marshal(req.ChannelIDs)
		existing.ChannelIDsJSON = string(b)
	}

	if err := s.db.UpdateAlertRule(r.Context(), existing); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "alert rule not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to update alert rule")
		return
	}
	writeJSON(w, http.StatusOK, toAlertRuleResponse(*existing))
}

func (s *apiServer) handleDeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.db.DeleteAlertRule(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "alert rule not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to delete alert rule")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *apiServer) handleListAlertEvents(w http.ResponseWriter, r *http.Request) {
	var serverID *int64
	if raw := strings.TrimSpace(r.URL.Query().Get("server_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid server_id filter")
			return
		}
		serverID = &v
	}

	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		if v > 500 {
			v = 500
		}
		limit = v
	}

	filterStatus := strings.TrimSpace(r.URL.Query().Get("status"))
	filterType := strings.TrimSpace(r.URL.Query().Get("rule_type"))
	filterUnreadRaw := strings.TrimSpace(r.URL.Query().Get("unread"))
	var filterUnread *bool
	if filterUnreadRaw != "" {
		v, err := strconv.ParseBool(filterUnreadRaw)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid unread filter")
			return
		}
		filterUnread = &v
	}

	fetchLimit := limit
	if filterStatus != "" || filterType != "" || filterUnread != nil {
		fetchLimit = 1000
	}

	events, err := s.db.ListAlertEvents(r.Context(), serverID, fetchLimit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list alert events")
		return
	}

	serverNames := map[int64]string{}
	if servers, err := s.db.ListServers(r.Context()); err == nil {
		for _, srv := range servers {
			serverNames[srv.ID] = srv.Name
		}
	}

	out := make([]alertEventResponse, 0, len(events))
	for _, ev := range events {
		if filterStatus != "" && ev.Status != filterStatus {
			continue
		}
		if filterType != "" && ev.RuleType != filterType {
			continue
		}
		isRead := ev.ReadAt != nil
		if filterUnread != nil && *filterUnread == isRead {
			continue
		}
		detailRaw := json.RawMessage("{}")
		if trimmed := strings.TrimSpace(ev.DetailJSON); trimmed != "" && json.Valid([]byte(trimmed)) {
			detailRaw = json.RawMessage(trimmed)
		}
		var srvName string
		if ev.ServerID != nil {
			srvName = serverNames[*ev.ServerID]
		}
		out = append(out, alertEventResponse{
			ID:           ev.ID,
			ServerID:     ev.ServerID,
			ServerName:   srvName,
			RuleType:     ev.RuleType,
			Severity:     ev.Severity,
			Status:       ev.Status,
			Title:        ev.Title,
			Detail:       detailRaw,
			NotifyStatus: ev.NotifyStatus,
			NotifyError:  ev.NotifyError,
			ReadAt:       ev.ReadAt,
			IsRead:       isRead,
			CreatedAt:    ev.CreatedAt,
		})
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *apiServer) handleUnreadAlertCount(w http.ResponseWriter, r *http.Request) {
	var serverID *int64
	if raw := strings.TrimSpace(r.URL.Query().Get("server_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid server_id filter")
			return
		}
		serverID = &v
	}
	count, err := s.db.CountUnreadAlertEvents(r.Context(), serverID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to count unread alert events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unread": count})
}

func (s *apiServer) handleMarkAlertEventRead(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC().Unix()
	if err := s.db.MarkAlertEventRead(r.Context(), id, now); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "alert event not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to mark alert event as read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"id":      id,
		"read_at": now,
		"is_read": true,
	})
}

func (s *apiServer) handleMarkAllAlertEventsRead(w http.ResponseWriter, r *http.Request) {
	var serverID *int64
	if raw := strings.TrimSpace(r.URL.Query().Get("server_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid server_id filter")
			return
		}
		serverID = &v
	}
	if serverID == nil && r.ContentLength > 0 {
		var body struct {
			ServerID *int64 `json:"server_id"`
		}
		if err := decodeJSON(w, r, &body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if body.ServerID != nil {
			if *body.ServerID <= 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid server_id")
				return
			}
			serverID = body.ServerID
		}
	}

	now := time.Now().UTC().Unix()
	marked, err := s.db.MarkAllAlertEventsRead(r.Context(), serverID, now)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to mark alert events as read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"marked":  marked,
		"read_at": now,
	})
}

func (s *apiServer) handleListChannelTypes(w http.ResponseWriter, _ *http.Request) {
	if s.notifiers == nil {
		writeJSON(w, http.StatusOK, []notify.ChannelMeta{})
		return
	}
	writeJSON(w, http.StatusOK, s.notifiers.ListMeta())
}

func (s *apiServer) handleListChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := s.db.ListNotificationChannels(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list notification channels")
		return
	}

	out := make([]channelResponse, 0, len(channels))
	for _, ch := range channels {
		out = append(out, s.toChannelResponse(ch))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *apiServer) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	var req channelRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	req.Type = strings.TrimSpace(req.Type)
	req.Name = strings.TrimSpace(req.Name)
	if req.Type == "" || req.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "type and name are required")
		return
	}
	if req.Config == nil {
		req.Config = map[string]any{}
	}

	cfgBytes, err := json.Marshal(req.Config)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid channel config")
		return
	}
	if err := s.notifiers.Validate(req.Type, cfgBytes); err != nil {
		if errors.Is(err, notify.ErrChannelNotImplemented) {
			writeJSONError(w, http.StatusBadRequest, "该通知渠道类型当前仅预留接口，尚未启用")
			return
		}
		if errors.Is(err, notify.ErrUnknownChannel) {
			writeJSONError(w, http.StatusBadRequest, "unsupported notification channel type")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	enc, err := s.box.Encrypt(cfgBytes)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encrypt channel config")
		return
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	ch := &storage.NotificationChannel{
		Type:      req.Type,
		Name:      req.Name,
		ConfigEnc: enc,
		Enabled:   enabled,
	}
	if _, err := s.db.CreateNotificationChannel(r.Context(), ch); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create notification channel")
		return
	}

	writeJSON(w, http.StatusCreated, s.toChannelResponse(*ch))
}

func (s *apiServer) handleUpdateChannel(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	existing, err := s.db.GetNotificationChannel(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "notification channel not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load notification channel")
		return
	}

	var req channelRequest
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

	existingCfg, err := s.decryptChannelConfig(existing.ConfigEnc)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to decrypt existing channel config")
		return
	}

	mergedCfg := mergeChannelConfig(existingCfg, req.Config)
	mergedBytes, err := json.Marshal(mergedCfg)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid channel config")
		return
	}
	if err := s.notifiers.Validate(existing.Type, mergedBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	enc, err := s.box.Encrypt(mergedBytes)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encrypt channel config")
		return
	}
	existing.ConfigEnc = enc

	if err := s.db.UpdateNotificationChannel(r.Context(), existing); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "notification channel not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to update notification channel")
		return
	}

	updated, err := s.db.GetNotificationChannel(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load updated channel")
		return
	}
	writeJSON(w, http.StatusOK, s.toChannelResponse(*updated))
}

func (s *apiServer) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.db.DeleteNotificationChannel(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "notification channel not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to delete notification channel")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *apiServer) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	ch, err := s.db.GetNotificationChannel(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "notification channel not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load notification channel")
		return
	}

	plainCfg, err := s.box.Decrypt(ch.ConfigEnc)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to decrypt channel config")
		return
	}

	tz := notify.DefaultTimezone
	if v, err := s.db.GetSetting(r.Context(), "timezone"); err == nil && strings.TrimSpace(v) != "" {
		tz = strings.TrimSpace(v)
	}
	dashboardURL := s.resolveExternalURL(r)

	msg := notify.AlertMessage{
		Severity:      "info",
		Status:        "firing",
		RuleType:      "test",
		ServerName:    "ServerMonitor",
		ProviderLabel: "系统测试",
		Title:         "ServerMonitor 通知渠道测试邮件",
		Summary:       "这是一封由 ServerMonitor 发送的测试通知，表明当前渠道配置正常。",
		CurrentValue:  "正常",
		Threshold:     "手动测试",
		OccurredAt:    time.Now().UTC(),
		Timezone:      tz,
		DashboardURL:  dashboardURL,
	}

	if err := s.notifiers.Send(r.Context(), ch.Type, plainCfg, msg); err != nil {
		cfgMap, _ := s.decryptChannelConfig(ch.ConfigEnc)
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": redactSecrets(err.Error(), secretValuesFromAnyMap(cfgMap)...),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "测试通知发送成功",
	})
}

func (s *apiServer) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.db.GetAllSettings(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load settings")
		return
	}
	if strings.TrimSpace(settings["timezone"]) == "" {
		settings["timezone"] = notify.DefaultTimezone
	}
	if _, ok := settings["external_url"]; !ok {
		settings["external_url"] = ""
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *apiServer) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	for k, v := range req {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "timezone":
			if val == "" {
				val = notify.DefaultTimezone
			}
			if _, err := time.LoadLocation(val); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid timezone")
				return
			}
			if err := s.db.SetSetting(r.Context(), key, val); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to save timezone")
				return
			}
		case "external_url":
			if val != "" {
				u, err := url.Parse(val)
				if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
					writeJSONError(w, http.StatusBadRequest, "external_url must be a valid http or https URL")
					return
				}
				val = strings.TrimRight(val, "/")
			}
			if err := s.db.SetSetting(r.Context(), key, val); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to save external_url")
				return
			}
		default:
			if key == "" {
				continue
			}
			if err := s.db.SetSetting(r.Context(), key, val); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to save setting")
				return
			}
		}
	}

	s.handleGetSettings(w, r)
}

func toAlertRuleResponse(r storage.AlertRule) alertRuleResponse {
	params := json.RawMessage("{}")
	if trimmed := strings.TrimSpace(r.ParamsJSON); trimmed != "" && json.Valid([]byte(trimmed)) {
		params = json.RawMessage(trimmed)
	}
	channelIDs := []int64{}
	if trimmed := strings.TrimSpace(r.ChannelIDsJSON); trimmed != "" {
		_ = json.Unmarshal([]byte(trimmed), &channelIDs)
	}
	if channelIDs == nil {
		channelIDs = []int64{}
	}
	return alertRuleResponse{
		ID:         r.ID,
		ServerID:   r.ServerID,
		RuleType:   r.RuleType,
		Enabled:    r.Enabled,
		Params:     params,
		ChannelIDs: channelIDs,
		CreatedAt:  r.CreatedAt,
		UpdatedAt:  r.UpdatedAt,
	}
}

func isValidAlertRuleType(t string) bool {
	switch t {
	case alert.RuleTypeOffline,
		alert.RuleTypeTrafficQuota,
		alert.RuleTypeBandwidthSpike,
		alert.RuleTypeProviderSyncError:
		return true
	default:
		return false
	}
}

func (s *apiServer) toChannelResponse(ch storage.NotificationChannel) channelResponse {
	maskedCfg := map[string]any{}
	if cfg, err := s.decryptChannelConfig(ch.ConfigEnc); err == nil {
		for k, v := range cfg {
			if isSecretChannelKey(k) {
				if str, ok := v.(string); ok {
					maskedCfg[k] = crypto.MaskSecret(str)
				} else if v != nil {
					maskedCfg[k] = crypto.MaskedSentinel
				}
			} else {
				maskedCfg[k] = v
			}
		}
	}
	return channelResponse{
		ID:        ch.ID,
		Type:      ch.Type,
		Name:      ch.Name,
		Enabled:   ch.Enabled,
		Config:    maskedCfg,
		CreatedAt: ch.CreatedAt,
		UpdatedAt: ch.UpdatedAt,
	}
}

func (s *apiServer) decryptChannelConfig(enc string) (map[string]any, error) {
	plain, err := s.box.Decrypt(enc)
	if err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func mergeChannelConfig(existing, incoming map[string]any) map[string]any {
	merged := make(map[string]any, len(existing)+len(incoming))
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range incoming {
		if isSecretChannelKey(k) {
			if v == nil {
				continue
			}
			if str, ok := v.(string); ok && crypto.IsMaskedOrEmpty(str) {
				// Review Focus #3: preserve stored SMTP password / channel secret on masked or empty update.
				continue
			}
		}
		merged[k] = v
	}
	return merged
}

func isSecretChannelKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	switch lower {
	case "password", "token", "secret", "bot_token", "webhook_secret", "sign_secret", "api_key":
		return true
	default:
		return strings.Contains(lower, "password") || strings.Contains(lower, "secret") || strings.Contains(lower, "token")
	}
}

func secretValuesFromAnyMap(m map[string]any) []string {
	out := make([]string, 0)
	for k, v := range m {
		if isSecretChannelKey(k) {
			if str, ok := v.(string); ok && str != "" {
				out = append(out, str)
			}
		}
	}
	return out
}
