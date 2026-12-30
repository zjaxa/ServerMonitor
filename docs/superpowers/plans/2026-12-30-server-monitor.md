# ServerMonitor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build ServerMonitor, a self-hosted lightweight server & provider traffic monitoring system uniting real-time OS health monitoring (static Go push agent) with read-only RackNerd (SolusVM) and Tencent Cloud (Lighthouse/CVM) traffic/bandwidth APIs, SQLite storage, SMTP alerting (with pluggable notifier interfaces), and an embedded React + ECharts dashboard.

**Architecture:** Single-binary Go control server (`cmd/server`) with embedded React/ECharts SPA (`go:embed`), pure-Go SQLite (WAL + automated downsampling), pluggable `ProviderAdapter` polling loop, stateful `AlertEngine`, and `Notifier` registry; paired with a zero-dependency statically compiled Go push agent (`cmd/agent`) communicating over outbound WebSocket (with HTTPS POST fallback).

**Tech Stack:** Go 1.26 (`CGO_ENABLED=0`), `modernc.org/sqlite`, `golang.org/x/crypto/bcrypt`, `nhooyr.io/websocket` (or `github.com/coder/websocket`), `gopkg.in/yaml.v3`, React 19 + TypeScript + Vite + Tailwind CSS + ECharts.

**Spec:** `docs/superpowers/specs/2026-12-30-server-monitor-design.md`

## Global Constraints

- Control server and Agent MUST compile statically with `CGO_ENABLED=0`; Agent targets `linux/amd64` and `linux/arm64` with zero external runtime dependencies, Ubuntu 18.04 compatibility, and RSS target `< 15 MB`.
- Storage MUST use pure-Go SQLite (`modernc.org/sqlite`) in WAL mode with `busy_timeout` and `foreign_keys = ON`. Retention policy: `agent_metrics_raw` (5s) = 48h; `agent_metrics_rollup` `1m` = 7d, `5m` = 30d, `1h` = 365d; `provider_traffic_snapshots` (5m) = 365d.
- Strictly read-only monitoring in v1: Agent accepts NO remote execution/control commands; RackNerd adapter calls only `POST /api/client/command.php` with `action=info` (credentials in form body, never URL query); Tencent Cloud adapter calls only `lighthouse:DescribeInstances`, `lighthouse:DescribeInstancesTrafficPackages`, `cvm:DescribeInstances`, and `monitor:GetMonitorData`.
- All provider secrets and SMTP passwords MUST be encrypted at rest with AES-256-GCM using `SERVERMONITOR_MASTER_KEY` (32-byte hex/base64) or auto-generated key file (`0600`). Full secrets MUST never be returned by any API endpoint or written to logs.
- Single admin authentication with `bcrypt` password hash, HMAC-SHA256 signed `HttpOnly` + `SameSite=Lax` cookie (`Secure` when HTTPS), and login brute-force rate limiting.
- All stored and wire timestamps are UTC (Unix seconds). UI and email notifications format timestamps using user-configured timezone (default `Asia/Shanghai`).
- Alert defaults: `offline` grace `60s` / recovery `15s` (never fire for `never_connected`); `traffic_quota` tiers `[80, 90, 95]` latched once per `(server_id, tier, cycle_key)`; `bandwidth_spike` sustained `3m` / cooldown `30m` / recovery `2m` with static Mbps and/or 24h median multiplier (`3x`, floor `>= 10 Mbps`); `provider_sync_error` fires after `> 1h` continuous failure.
- v1 implements `email` (SMTP: `STARTTLS` / `SSL/TLS` / `None`, HTML + plain text, multi-recipient, test send) under `Notifier` interface and reserves `telegram`, `wecom`, `feishu`, `dingtalk`, `webhook` extension registrations without requiring future schema changes.
- Frontend SPA is built to static files and embedded into `servermonitor-server` via `go:embed`.

## Review Focus

1. **RackNerd XML fragments & HTML/5xx maintenance responses:** `ctrl.racknerd.com` returns unrooted XML fragments and may return HTML/5xx during panel maintenance; parser must wrap valid fragments in `<root>...</root>` and treat HTML/5xx as transient errors without wiping the last valid quota snapshot or zeroing `used_bytes` (pinned in Task 3 & Task 5).
2. **Linux NIC counter reset on VPS reboot or integer wrap:** When `/proc/net/dev` counters drop (`curr < prev`) due to reboot or wrap, agent rate calculation must return `0` (not uint64 underflow into fake Tbps spikes that trigger false bandwidth-spike alerts) (pinned in Task 8).
3. **Secret leakage & masked-value overwrite on edit:** API GET responses and error messages must never expose plaintext secrets, and PUT/PATCH updates sending empty or masked placeholder strings (`"********"`) must preserve the existing encrypted secret in SQLite rather than overwriting it with asterisks (pinned in Task 1 & Task 9).
4. **RackNerd monthly cycle reset vs. small measurement jitter:** `cycle_key` must advance only when `used_bytes` drops by `> 20%` AND `> 100 MB` from the previous valid snapshot, unlocking quota alerts for the new cycle while ignoring tiny negative jitter (pinned in Task 3 & Task 7).
5. **SQLite concurrent access under live pushes + polling + rollup:** Concurrent 5s agent writes, provider poller writes, rollup deletes, and dashboard reads must never fail with `SQLITE_BUSY` (pinned in Task 1).

---

## File Structure Map

- `go.mod`, `Makefile`, `Dockerfile`, `docker-compose.yml`: Module definition, cross-build automation, container delivery.
- `internal/crypto/secretbox.go`: Master key management + AES-256-GCM encrypt/decrypt + masking helpers.
- `internal/storage/{db,models,repo_auth,repo_servers,repo_providers,repo_metrics,repo_alerts}.go`: SQLite WAL init, schema migrations (all 13 spec tables), repositories, and rollup/retention job.
- `internal/auth/auth.go`: Password hashing, signed session cookies, login rate limiter, HTTP auth middleware.
- `internal/provider/types.go`: `ProviderAdapter` interface, capabilities, domain snapshots, registry.
- `internal/provider/racknerd/adapter.go`: RackNerd SolusVM POST adapter & cycle reset detector.
- `internal/provider/tencent/{tc3,adapter}.go`: Lightweight TC3-HMAC-SHA256 signer + Tencent Cloud Lighthouse & CVM adapter.
- `internal/provider/poller.go`: Scheduled poller, initial backfill, exponential backoff, manual `SyncNow`.
- `internal/notify/{types,email}.go`: `Notifier` interface, registry with 5 reserved channel stubs, full SMTP email implementation.
- `internal/alert/{engine,rules}.go`: Alert state machine (`ok`/`pending`/`firing`) and 4 rule evaluators.
- `internal/agent/{config,proc_parser,collector_linux,collector_stub,buffer,client}.go`: Cross-testable `/proc` parser, Linux collectors, 2-min ring buffer, outbound WS + POST fallback client.
- `internal/ingest/hub.go`: Agent WS/POST receiver, token verification, live UI fan-out broker.
- `internal/api/{router,handlers_auth,handlers_servers,handlers_providers,handlers_alerts,web_embed}.go`: Complete REST + live WS API and embedded SPA serving.
- `cmd/{server,agent}/main.go`: Thin entrypoints wiring dependencies and graceful shutdown.
- `web/`: React + TypeScript + Vite + Tailwind + ECharts SPA covering all spec §5.6 views.

---

### Task 1: Project Initialization, Crypto SecretBox & SQLite Storage Layer

**Files:**
- Create: `go.mod`
- Create: `internal/crypto/secretbox.go`
- Create: `internal/crypto/secretbox_test.go`
- Create: `internal/storage/db.go`
- Create: `internal/storage/models.go`
- Create: `internal/storage/repo_auth.go`
- Create: `internal/storage/repo_servers.go`
- Create: `internal/storage/repo_providers.go`
- Create: `internal/storage/repo_metrics.go`
- Create: `internal/storage/repo_alerts.go`
- Create: `internal/storage/storage_test.go`

**Interfaces:**
- Consumes: none (foundation task).
- Produces:
  - `crypto.LoadOrCreateMasterKey(envValue, keyFilePath string) ([]byte, error)`
  - `crypto.NewSecretBox(key []byte) (*SecretBox, error)` with `Encrypt(plain []byte) (string, error)`, `Decrypt(encoded string) ([]byte, error)`, `MaskSecret(s string) string`, `IsMaskedOrEmpty(s string) bool`
  - `storage.Open(dbPath string) (*DB, error)` (configures WAL, `busy_timeout=5000`, `foreign_keys=ON`, `SetMaxOpenConns(1)` to eliminate `SQLITE_BUSY`, applies idempotent migrations for all 13 tables in spec §5.2)
  - `storage.DB` repository methods:
    - Auth/Settings: `CountUsers`, `CreateUser`, `GetUserByUsername`, `GetSetting`, `SetSetting`, `GetAllSettings`
    - Servers: `CreateServer`, `UpdateServer`, `DeleteServer`, `GetServer`, `ListServers`, `GetServerByTokenHash`, `UpdateServerHeartbeat`, `RotateServerToken`
    - Providers: `CreateProviderAccount`, `UpdateProviderAccount`, `DeleteProviderAccount`, `GetProviderAccount`, `ListProviderAccounts`, `CreateProviderBinding`, `UpdateProviderBinding`, `DeleteProviderBinding`, `GetProviderBinding`, `ListProviderBindings`, `ListBindingsByServer`, `UpdateBindingSyncStatus`
    - Metrics: `InsertAgentMetric`, `ListAgentMetricsRaw`, `UpsertAgentRollup`, `ListAgentMetricsRollup`, `GetLatestAgentMetric`, `InsertTrafficSnapshot`, `GetLatestTrafficSnapshot`, `ListTrafficSnapshots`, `UpsertBandwidthPoints`, `ListBandwidthPoints`, `RunRollupAndRetention(ctx context.Context, now time.Time) error`
    - Alerts/Channels: `CreateAlertRule`, `UpdateAlertRule`, `DeleteAlertRule`, `ListAlertRules`, `GetAlertState`, `UpsertAlertState`, `ListAlertStatesByServer`, `InsertAlertEvent`, `ListAlertEvents`, `CreateNotificationChannel`, `UpdateNotificationChannel`, `DeleteNotificationChannel`, `GetNotificationChannel`, `ListNotificationChannels`

- [ ] **Step 1: Initialize git repo and Go module**

Run:
```bash
git init && git add docs/superpowers/ && git commit -m "docs: add approved ServerMonitor design spec and implementation plan"
go mod init github.com/jay/servermonitor
go get modernc.org/sqlite golang.org/x/crypto github.com/coder/websocket gopkg.in/yaml.v3
```
Expected: Git repo initialized with spec committed; `go.mod` created with pure-Go dependencies.

- [ ] **Step 2: Write failing tests for `internal/crypto/secretbox_test.go`**

```go
func TestLoadOrCreateMasterKey_AutoCreates0600FileAndReuses(t *testing.T) // verifies 32-byte key created with mode 0600 and identical on second load
func TestLoadOrCreateMasterKey_EnvTakesPrecedence(t *testing.T)           // 64-char hex env var decoded to 32 bytes; invalid hex errors
func TestSecretBox_EncryptDecryptAndTamperReject(t *testing.T)            // random nonce produces different ciphertexts; tampered byte fails Decrypt
func TestMaskSecretAndIsMaskedOrEmpty(t *testing.T)                       // "abcdef123456" -> "ab********56"; "" or "********" -> IsMaskedOrEmpty true
```

- [ ] **Step 3: Run crypto tests to verify failure**

Run: `go test ./internal/crypto/... -v`
Expected: FAIL (package/symbols undefined).

- [ ] **Step 4: Implement `internal/crypto/secretbox.go`**

Implement `LoadOrCreateMasterKey`, `NewSecretBox`, `Encrypt` (AES-256-GCM with 12-byte random nonce, base64 output), `Decrypt`, `MaskSecret`, and `IsMaskedOrEmpty` (recognizing empty strings and strings containing only `*` or matching the masked sentinel `"********"`).

- [ ] **Step 5: Run crypto tests to verify pass**

Run: `go test ./internal/crypto/... -v`
Expected: PASS.

- [ ] **Step 6: Write failing tests for `internal/storage/storage_test.go`**

```go
func TestOpen_CreatesAll13TablesInWALMode(t *testing.T)                   // checks PRAGMA journal_mode == "wal", foreign_keys == 1, all 13 spec tables exist
func TestServerAndProviderCRUD_CascadeAndSyncStatus(t *testing.T)         // creates server, provider_account, binding; verifies UpdateBindingSyncStatus preserves fields and DeleteServer cascades bindings
func TestRunRollupAndRetention_DownsamplesAndPrunesBySpec(t *testing.T)   // inserts raw points at now-50h (pruned) & now-2h (kept + rolled into 1m/5m/1h), rollups beyond 7d/30d/365d (pruned), traffic snapshots at now-300d (kept) & now-400d (pruned)
func TestConcurrentWritesAndReads_NoSQLiteBusy(t *testing.T)              // [Review Focus #5] 10 goroutines concurrently writing agent_metrics_raw, provider_traffic_snapshots, running RunRollupAndRetention, and reading latest metrics -> zero errors
```

- [ ] **Step 7: Run storage tests to verify failure**

Run: `go test ./internal/storage/... -v`
Expected: FAIL (package/symbols undefined).

- [ ] **Step 8: Implement `internal/storage/{db,models,repo_auth,repo_servers,repo_providers,repo_metrics,repo_alerts}.go`**

Create all 13 tables matching spec §5.2 with indexes on `(server_id, ts)` and unique constraints on `(server_id, granularity, ts)` in `agent_metrics_rollup` and `(server_id, binding_id, ts, source)` in `provider_bandwidth_points`. Use `db.SetMaxOpenConns(1)` with WAL + `PRAGMA busy_timeout=5000` so concurrent goroutines never hit `SQLITE_BUSY`. Implement `RunRollupAndRetention` using SQL `AVG`/`MAX` grouped by floored timestamp buckets (`60`, `300`, `3600` seconds) and `DELETE` cutoffs `48h`, `7d`, `30d`, `365d`.

- [ ] **Step 9: Run storage tests to verify pass**

Run: `go test -race ./internal/crypto/... ./internal/storage/... -v`
Expected: PASS with `-race` clean.

- [ ] **Step 10: Commit**

```bash
git add go.mod go.sum internal/crypto internal/storage
git commit -m "feat: add AES-256-GCM secretbox and SQLite storage layer with rollup"
```

---

### Task 2: Single-Admin Authentication, Signed Cookies & Login Rate Limiter

**Files:**
- Create: `internal/auth/auth.go`
- Create: `internal/auth/auth_test.go`

**Interfaces:**
- Consumes: `storage.DB` (`CountUsers`, `CreateUser`, `GetUserByUsername`).
- Produces:
  - `auth.NewManager(db *storage.DB, signingKey []byte, secureCookie bool) *Manager`
  - `(*Manager).NeedsSetup(ctx context.Context) (bool, error)`
  - `(*Manager).SetupAdmin(ctx context.Context, username, password string) error` (fails with `ErrAlreadySetup` if user exists; requires password len `>= 8`)
  - `(*Manager).Authenticate(ctx context.Context, remoteIP, username, password string) (string, error)` (returns signed session token; returns `ErrRateLimited` after 5 failed attempts from same IP within 5 minutes)
  - `(*Manager).SetSessionCookie(w http.ResponseWriter, token string)` (`HttpOnly`, `SameSite=Lax`, `Secure` flag, 7d expiry)
  - `(*Manager).ClearSessionCookie(w http.ResponseWriter)`
  - `(*Manager).VerifyRequest(r *http.Request) (username string, ok bool)`
  - `(*Manager).RequireAuth(next http.Handler) http.Handler`

- [ ] **Step 1: Write failing tests in `internal/auth/auth_test.go`**

```go
func TestSetupAdmin_FirstRunOnlyAndMinPasswordLen(t *testing.T)           // NeedsSetup true -> short password fails -> SetupAdmin succeeds -> NeedsSetup false -> second SetupAdmin returns ErrAlreadySetup
func TestAuthenticateAndSessionCookie_ValidAndTampered(t *testing.T)      // valid login returns token; VerifyRequest accepts valid cookie, rejects tampered/expired cookie; cookie has HttpOnly & SameSite=Lax
func TestLoginRateLimiter_BlocksAfter5Failures(t *testing.T)              // 5 bad passwords from 1.2.3.4 -> 6th returns ErrRateLimited even with correct password; different IP 5.6.7.8 still allowed
func TestRequireAuthMiddleware_Returns401WhenUnauthenticated(t *testing.T)
```

- [ ] **Step 2: Run auth tests to verify failure**

Run: `go test ./internal/auth/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/auth/auth.go`**

Use `golang.org/x/crypto/bcrypt` (DefaultCost) for password hashes, HMAC-SHA256 (`username|expUnix` base64url + signature, compared with `hmac.Equal`) for stateless signed cookies, and an in-memory mutex-guarded sliding-window rate limiter keyed by normalized client IP.

- [ ] **Step 4: Run auth tests to verify pass**

Run: `go test -race ./internal/auth/... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/auth
git commit -m "feat: add single-admin auth, signed cookies, and login rate limiter"
```

---

### Task 3: Provider Adapter Abstraction & RackNerd SolusVM Adapter

**Files:**
- Create: `internal/provider/types.go`
- Create: `internal/provider/racknerd/adapter.go`
- Create: `internal/provider/racknerd/adapter_test.go`

**Interfaces:**
- Consumes: `storage.ProviderBinding`, `storage.TrafficSnapshot` (or converts between provider DTOs and storage models).
- Produces:
  - `provider.ProviderCapabilities` (`SupportsDiscovery`, `SupportsQuota`, `SupportsBandwidthSeries bool`)
  - `provider.DiscoveredResource` (`ResourceType`, `ExternalID`, `Name`, `Region`, `PublicIP`, `BillingMode`, `MaxBandwidthMbps`)
  - `provider.TrafficQuotaSnapshot` (`Timestamp`, `TotalBytes`, `UsedBytes`, `FreeBytes`, `UsedPct`, `BillingDirection`, `CycleStart`, `CycleEnd`, `CycleKey`)
  - `provider.BandwidthPoint` (`Timestamp`, `RxBps`, `TxBps`, `Source`)
  - `provider.ProviderAdapter` interface matching spec §5.4 (`Type`, `Capabilities`, `ValidateCredentials`, `DiscoverResources`, `FetchQuota`, `FetchBandwidthSeries`)
  - `provider.Registry` (`Register`, `Get`, `ListTypes`)
  - `racknerd.NewAdapter(httpClient *http.Client) *Adapter` (`Type() == "racknerd_solusvm"`)
  - `racknerd.DetectCycleReset(prevUsed, currUsed int64, prevCycleKey string, now time.Time) (cycleKey string, reset bool)`

- [ ] **Step 1: Write failing tests in `internal/provider/racknerd/adapter_test.go`**

```go
func TestFetchQuota_ParsesUnrootedSolusVMXMLViaPOST(t *testing.T)         // [Review Focus #1] httptest asserts method==POST, URL query has NO key/hash, form has action=info&bw=true; parses "<status>success</status><bw>2147483648000,1814194185830,333289462170,84.48</bw>" -> exact bytes, pct, billing_direction=="both"
func TestFetchQuota_RejectsHTMLMaintenanceAndErrorStatus(t *testing.T)    // [Review Focus #1] HTTP 502 HTML page and "<status>error</status><statusmsg>Invalid key</statusmsg>" both return non-nil error without leaking key/hash in error string
func TestDetectCycleReset_DropsOver20PctAnd100MBOnly(t *testing.T)        // [Review Focus #4] 1.65TB -> 5GB returns reset=true & new cycleKey; 1.65TB -> 1.64TB (minor jitter) returns reset=false & same cycleKey; 50MB -> 1MB (<100MB drop) returns reset=false
func TestValidateCredentials_DefaultURLAndCustomURL(t *testing.T)         // defaults to https://ctrl.racknerd.com when panel_url empty; validates against mock server URL
```

- [ ] **Step 2: Run RackNerd adapter tests to verify failure**

Run: `go test ./internal/provider/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/provider/types.go` and `internal/provider/racknerd/adapter.go`**

In `racknerd/adapter.go`:
- Credentials struct: `Key`, `Hash`, `PanelURL` (defaults to `https://ctrl.racknerd.com`).
- Send `POST <PanelURL>/api/client/command.php` with `application/x-www-form-urlencoded` body (`key`, `hash`, `action=info`, `bw=true`, `ipaddr=true`), 15s timeout.
- Wrap non-empty response body in `<root>...</root>` before `xml.Unmarshal`. Never include `key` or `hash` in returned error strings.
- Compute `UsedPct` from `used/total*100` if `total > 0` (falling back to SolusVM's 4th field).
- Implement `DetectCycleReset`: returns `reset = true` iff `prevUsed > 0 && currUsed < prevUsed && (prevUsed - currUsed) > 100*1024*1024 && float64(prevUsed-currUsed)/float64(prevUsed) > 0.20`, producing `cycleKey = fmt.Sprintf("rn-%s", now.UTC().Format("2006-01-02T15:04:05Z"))`.

- [ ] **Step 4: Run RackNerd adapter tests to verify pass**

Run: `go test -race ./internal/provider/... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/provider
git commit -m "feat: add provider adapter interface and RackNerd SolusVM adapter"
```

---

### Task 4: Tencent Cloud Adapter (TC3 Signer, Lighthouse & CVM)

**Files:**
- Create: `internal/provider/tencent/tc3.go`
- Create: `internal/provider/tencent/adapter.go`
- Create: `internal/provider/tencent/adapter_test.go`

**Interfaces:**
- Consumes: `internal/provider/types.go`.
- Produces:
  - `tencent.SignTC3(secretID, secretKey, service, host, action, version, region string, payload []byte, ts time.Time) http.Header`
  - `tencent.NewAdapter(httpClient *http.Client) *Adapter` (`Type() == "tencent_cloud"`, optional endpoint override map for tests)
  - `tencent.ReadOnlyCAMPolicyJSON() string` (exact least-privilege CAM JSON covering `lighthouse:DescribeInstances`, `lighthouse:DescribeInstancesTrafficPackages`, `cvm:DescribeInstances`, `monitor:GetMonitorData`)

- [ ] **Step 1: Write failing tests in `internal/provider/tencent/adapter_test.go`**

```go
func TestSignTC3_MatchesOfficialSignatureAlgorithm(t *testing.T)          // deterministic timestamp/payload produces exact Authorization header format "TC3-HMAC-SHA256 Credential=.../tc3_request, SignedHeaders=content-type;host;x-tc-action, Signature=..."
func TestDiscoverResources_CombinesLighthouseAndCVMAcrossRegions(t *testing.T) // mock server handles DescribeInstances for both lighthouse & cvm across 2 regions; returns typed DiscoveredResource slice including CVM billing_mode
func TestFetchQuota_LighthouseTrafficPackage(t *testing.T)                // parses DescribeInstancesTrafficPackages -> exact TrafficPackageTotal, TrafficUsed, TrafficPackageRemaining, BillingDirection=="outbound", CycleStart/CycleEnd, CycleKey derived from EndTime
func TestFetchQuota_CVMReturnsNilQuotaWithoutFabrication(t *testing.T)    // CVM resource returns nil quota (no fake official package) without error
func TestFetchBandwidthSeries_LighthouseAndCVM(t *testing.T)              // verifies QCE/LIGHTHOUSE (LighthouseOuttraffic/LighthouseIntraffic in MBytes/s -> *8_000_000 bps) & QCE/CVM (WanOuttraffic/WanIntraffic in Mbps -> *1_000_000 bps), handles API error without leaking SecretKey
```

- [ ] **Step 2: Run Tencent adapter tests to verify failure**

Run: `go test ./internal/provider/tencent/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/provider/tencent/tc3.go` and `internal/provider/tencent/adapter.go`**

- Implement standard TC3-HMAC-SHA256 signing in `tc3.go` (`X-TC-Action`, `X-TC-Version`, `X-TC-Timestamp`, `X-TC-Region`, `Content-Type: application/json; charset=utf-8`). Service versions: `lighthouse` `2020-03-24`, `cvm` `2017-03-12`, `monitor` `2018-07-24`.
- In `adapter.go`:
  - `Capabilities()`: `SupportsDiscovery: true, SupportsQuota: true, SupportsBandwidthSeries: true`.
  - `DiscoverResources`: loops configured regions, queries `lighthouse:DescribeInstances` and `cvm:DescribeInstances` (if one service has no instances or returns non-fatal region empty, continues cleanly; surfaces auth errors cleanly without SecretKey).
  - `FetchQuota`: for `tc_lighthouse`, calls `DescribeInstancesTrafficPackages` selecting the active `IN_USE` package and setting `CycleKey = fmt.Sprintf("lh-%s-%s", extID, endTimeUTC)`. For `tc_cvm`, returns `nil, nil` (CVM quota alerting uses optional `custom_monthly_quota_bytes` + integrated traffic in Task 5/7).
  - `FetchBandwidthSeries`: queries `monitor:GetMonitorData` (`Period: 60` for spans `<= 24h`, `Period: 300` for longer spans) for out & in metrics, merging timestamps into `[]BandwidthPoint` in **bits per second (bps)**: CVM `WanOuttraffic`/`WanIntraffic` are in `Mbps` (`* 1_000_000`), whereas Lighthouse `LighthouseOuttraffic`/`LighthouseIntraffic` are in `MBytes/s` (`* 8_000_000`, i.e., `1 MBytes/s = 8 Mbps`).

- [ ] **Step 4: Run Tencent adapter tests to verify pass**

Run: `go test -race ./internal/provider/tencent/... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/provider/tencent
git commit -m "feat: add Tencent Cloud TC3 signer and Lighthouse/CVM provider adapter"
```

---

### Task 5: Provider Poller Scheduler & Historical Backfill Coordinator

**Files:**
- Create: `internal/provider/poller.go`
- Create: `internal/provider/poller_test.go`

**Interfaces:**
- Consumes: `storage.DB`, `crypto.SecretBox`, `provider.Registry`, optional callback `OnSyncComplete func(serverID int64)` (used by AlertEngine in Task 7).
- Produces:
  - `provider.NewPoller(db *storage.DB, box *crypto.SecretBox, reg *provider.Registry, onSync func(serverID int64)) *Poller`
  - `(*Poller).Start(ctx context.Context)` (background tick loop checking due bindings by `poll_interval_sec`, default 300s)
  - `(*Poller).SyncBindingNow(ctx context.Context, bindingID int64) error`
  - `(*Poller).BackfillBinding(ctx context.Context, bindingID int64, window time.Duration) error` (pulls initial 24h/7d bandwidth series on newly bound Tencent instances)

- [ ] **Step 1: Write failing tests in `internal/provider/poller_test.go`**

```go
func TestSyncBindingNow_SavesQuotaAndDetectsRackNerdCycleReset(t *testing.T) // mock adapter returns 1.65TB then 1GB -> stores 2 snapshots with distinct CycleKeys; updates last_sync_status="ok"
func TestSyncBindingNow_TransientFailurePreservesLastValidQuota(t *testing.T) // [Review Focus #1] first sync succeeds (85%), second sync fails (HTTP 502) -> GetLatestTrafficSnapshot STILL returns 85%, binding last_sync_status="error" with error message and first_error_at preserved for >1h alerting
func TestSyncBindingNow_RecoveryClearsSyncError(t *testing.T)                 // third sync succeeds -> last_sync_status="ok", last_sync_error=""
func TestBackfillBinding_DeduplicatesPoints(t *testing.T)                     // running BackfillBinding twice with overlapping points leaves exact unique count in provider_bandwidth_points
```

- [ ] **Step 2: Run poller tests to verify failure**

Run: `go test ./internal/provider -run TestSyncBinding\|TestBackfill -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/provider/poller.go`**

Implement `Poller` with per-binding backoff tracking (in-memory next-attempt map capped at 30m on consecutive failures, immediately bypassed by manual `SyncBindingNow`). For `tc_cvm` bindings with `custom_monthly_quota_bytes > 0`, compute monthly outbound cumulative bytes from stored `provider_bandwidth_points` in the current calendar month and persist a synthetic `provider_traffic_snapshots` entry labeled `billing_direction = "outbound_estimated"` so CVM budget tracking and quota alerts work seamlessly without faking official packages.

- [ ] **Step 4: Run poller tests to verify pass**

Run: `go test -race ./internal/provider/... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/provider/poller.go internal/provider/poller_test.go
git commit -m "feat: add provider poller scheduler, backoff, and backfill coordinator"
```

---

### Task 6: Notification Registry & SMTP Email Notifier

**Files:**
- Create: `internal/notify/types.go`
- Create: `internal/notify/email.go`
- Create: `internal/notify/email_test.go`

**Interfaces:**
- Consumes: none.
- Produces:
  - `notify.AlertMessage` (`Severity`, `Status` (`"firing"`/`"resolved"`), `RuleType`, `ServerName`, `ProviderLabel`, `Title`, `Summary`, `CurrentValue`, `Threshold`, `OccurredAt time.Time`, `Timezone string`, `DashboardURL string`)
  - `notify.ChannelMeta` (`Type`, `DisplayName`, `Implemented bool`, `Description string`)
  - `notify.Notifier` interface (`Type() string`, `Validate(cfg []byte) error`, `Send(ctx context.Context, cfg []byte, msg AlertMessage) error`)
  - `notify.NewDefaultRegistry() *Registry` (registers `email` as implemented + reserved stubs `telegram`, `wecom`, `feishu`, `dingtalk`, `webhook` returning `ErrChannelNotImplemented`)
  - `notify.EmailConfig` (`Host`, `Port`, `Encryption` (`"starttls"`/`"tls"`/`"none"`), `Username`, `Password`, `FromAddress`, `FromName`, `ToAddresses []string`)

- [ ] **Step 1: Write failing tests in `internal/notify/email_test.go`**

```go
func TestRegistry_ListsEmailActiveAndFiveReservedChannels(t *testing.T)    // verifies email.Implemented==true and telegram/wecom/feishu/dingtalk/webhook exist with Implemented==false and Send returns ErrChannelNotImplemented
func TestEmailNotifier_ValidateRejectsInvalidConfigs(t *testing.T)         // missing host/port/from/to or invalid encryption returns error
func TestEmailNotifier_SendDeliversMultipartHTMLAndTextInTimezone(t *testing.T) // starts local mock TCP SMTP server ("none" mode), sends firing quota alert with Asia/Shanghai timezone -> asserts MAIL FROM, multiple RCPT TO, Subject contains "[严重] ddrn0", body has both text/plain and text/html parts with formatted Shanghai timestamp and dashboard link
```

- [ ] **Step 2: Run notify tests to verify failure**

Run: `go test ./internal/notify/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/notify/types.go` and `internal/notify/email.go`**

Implement `EmailNotifier` using Go stdlib `net/smtp` + `crypto/tls` (handling `none`, `starttls`, and implicit `tls` on port 465 with context dial timeout 15s), RFC 2047 UTF-8 encoded Subject/FromName, and `multipart/alternative` (plain text + clean inline-CSS HTML card). Escape all dynamic fields with `html/template`. Never log SMTP passwords.

- [ ] **Step 4: Run notify tests to verify pass**

Run: `go test -race ./internal/notify/... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/notify
git commit -m "feat: add pluggable notifier registry and SMTP email notifier"
```

---

### Task 7: Alert Engine (Offline, Traffic Quota, Bandwidth Spike, Sync Error)

**Files:**
- Create: `internal/alert/engine.go`
- Create: `internal/alert/rules.go`
- Create: `internal/alert/engine_test.go`

**Interfaces:**
- Consumes: `storage.DB`, `crypto.SecretBox`, `notify.Registry`.
- Produces:
  - `alert.DefaultGlobalRules() []storage.AlertRule` (seeds the 4 default global rules per spec §5.5 if none exist)
  - `alert.NewEngine(db *storage.DB, box *crypto.SecretBox, notifiers *notify.Registry) *Engine`
  - `(*Engine).EvaluateAll(ctx context.Context, now time.Time) error` (deterministic clock parameter for testing)
  - `(*Engine).Start(ctx context.Context)` (runs `EvaluateAll` every `15s`)

- [ ] **Step 1: Write failing tests in `internal/alert/engine_test.go`**

```go
func TestOfflineRule_IgnoresNeverConnected_FiresAt60s_RecoversAt15s(t *testing.T)
func TestTrafficQuotaRule_LatchesPerTierAndUnlocksOnNewCycleKey(t *testing.T) // [Review Focus #4] 85% fires 80% once; repeated evals at 86% send 0 emails; 91% fires 90% once; cycle_key changes & usage hits 82% -> fires 80% again
func TestBandwidthSpikeRule_StaticDurationCooldownAndRecovery(t *testing.T)   // 2m spike does not fire; 3m sustained >=50Mbps fires once; stays high during 30m cooldown -> no repeat; drops below threshold for 2m -> sends recovery email with peak Mbps
func TestBandwidthSpikeRule_BaselineMultiplierRespectsMinFloor(t *testing.T)  // 24h median 0.1Mbps jumping to 0.5Mbps (5x) stays below 10Mbps floor -> no alert; jumping to 15Mbps (>=3x & >=10Mbps) for 3m -> fires
func TestBandwidthSpikeRule_FallsBackToProviderMonitorWhenNoAgent(t *testing.T) // server with no agent uses provider_bandwidth_points outbound Mbps
func TestProviderSyncErrorRule_FiresAfterOneHourContinuousFailure(t *testing.T) // 45m failure -> no alert; 65m continuous failure -> fires once; next sync ok -> resolves
func TestPerServerRuleOverride_SupersedesGlobalDefault(t *testing.T)          // server-specific offline rule (grace=120s) overrides global (grace=60s)
```

- [ ] **Step 2: Run alert engine tests to verify failure**

Run: `go test ./internal/alert/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/alert/engine.go` and `internal/alert/rules.go`**

Implement rule resolution (per-server rule overrides global default of same `rule_type`), state transitions persisted in `alert_states`, event audit logging in `alert_events` (recording delivery success/failure), and dispatch to all enabled notification channels attached to the rule (decrypting channel configs via `SecretBox`).

- [ ] **Step 4: Run alert engine tests to verify pass**

Run: `go test -race ./internal/alert/... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/alert
git commit -m "feat: add alert engine for offline, quota, bandwidth spike, and sync errors"
```

---

### Task 8: Lightweight Push Agent (`servermonitor-agent`) & Ingestion Hub (`internal/ingest`)

**Files:**
- Create: `internal/agent/config.go`
- Create: `internal/agent/proc_parser.go`
- Create: `internal/agent/proc_parser_test.go`
- Create: `internal/agent/collector_linux.go`
- Create: `internal/agent/collector_stub.go`
- Create: `internal/agent/buffer.go`
- Create: `internal/agent/client.go`
- Create: `internal/agent/client_test.go`
- Create: `internal/ingest/hub.go`
- Create: `internal/ingest/hub_test.go`
- Create: `cmd/agent/main.go`

**Interfaces:**
- Consumes: `storage.DB`, `storage.AgentMetric`.
- Produces:
  - `agent.MetricPayload` (JSON wire contract: `ts`, `cpu_pct`, `mem_used_bytes`, `mem_total_bytes`, `disk_used_bytes`, `disk_total_bytes`, `load1`, `rx_bps`, `tx_bps`, `uptime_sec`, optional `meta` on connect/periodic refresh)
  - `agent.ParseProcStat`, `agent.ParseProcMeminfo`, `agent.ParseProcNetDev`, `agent.CalcNetRateBps`, `agent.ShouldIncludeMount`
  - `agent.NewRingBuffer(cap int) *RingBuffer`
  - `agent.NewClient(cfg Config, collector Collector) *Client` (`Run(ctx context.Context)`)
  - `ingest.NewHub(db *storage.DB) *Hub` with `HandleAgentWS`, `HandleAgentPush`, `SubscribeLive() (<-chan LiveUpdate, func())`
  - Static binary entrypoint `cmd/agent/main.go`

- [ ] **Step 1: Write failing tests in `internal/agent/proc_parser_test.go`**

```go
func TestParseProcStat_CalculatesCPUPercent(t *testing.T)
func TestParseProcMeminfo_UsesMemAvailableNotFree(t *testing.T)            // Ubuntu 18.04 /proc/meminfo fixture -> used == MemTotal - MemAvailable
func TestParseProcNetDev_ExcludesVirtualNICsAndSelectsPrimary(t *testing.T) // ignores lo, docker0, veth*, br-*; picks eth0/ens3
func TestCalcNetRateBps_RebootOrWrapReturnsZeroNotUnderflow(t *testing.T)  // [Review Focus #2] prev=999_000_000, curr=12_000 -> rx_bps=0, tx_bps=0 (no huge uint64 spike)
func TestShouldIncludeMount_ExcludesPseudoFilesystems(t *testing.T)        // "/" ext4 -> true; tmpfs/overlay/squashfs/proc/devtmpfs -> false
```

- [ ] **Step 2: Write failing tests in `internal/agent/client_test.go` and `internal/ingest/hub_test.go`**

```go
// internal/ingest/hub_test.go
func TestHub_RejectsInvalidTokenWith401(t *testing.T)
func TestHub_IngestsViaWSAndHTTPSPostAndBroadcastsLive(t *testing.T)       // valid Bearer token persists raw metric, sets agent_status="online", updates last_heartbeat_at, emits LiveUpdate
// internal/agent/client_test.go
func TestAgentClient_BuffersDuringOutageAndFlushesOnReconnect(t *testing.T) // RingBuffer caps at 24 samples (2m @ 5s); WS drop triggers POST fallback & replays buffered samples
```

- [ ] **Step 3: Run agent & ingest tests to verify failure**

Run: `go test ./internal/agent/... ./internal/ingest/... -v`
Expected: FAIL.

- [ ] **Step 4: Implement `internal/agent/*`, `internal/ingest/hub.go`, and `cmd/agent/main.go`**

- Agent reads `/proc/stat`, `/proc/meminfo`, `/proc/loadavg`, `/proc/uptime`, `/proc/net/dev`, `/proc/mounts` + `syscall.Statfs` on Linux (`collector_linux.go` with `//go:build linux`; stub for non-Linux dev).
- Agent connects via WebSocket to `<server_url>/api/agent/ws` with `Authorization: Bearer <token>`, falls back to `POST <server_url>/api/agent/push` if WS handshake returns non-101/400/426, and retries with jittered exponential backoff `1s -> 2s -> 4s ... 30s`. Agent strictly discards any unsolicited inbound frames (read-only guarantee).
- Hub hashes incoming Bearer token with SHA-256 and looks up `GetServerByTokenHash` (never storing raw agent token in DB — shown once on create/rotate).

- [ ] **Step 5: Run agent & ingest tests and verify Linux static cross-compilation**

Run:
```bash
go test -race ./internal/agent/... ./internal/ingest/... -v
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /tmp/servermonitor-agent-amd64 ./cmd/agent
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o /tmp/servermonitor-agent-arm64 ./cmd/agent
ls -lh /tmp/servermonitor-agent-amd64 /tmp/servermonitor-agent-arm64 && rm -f /tmp/servermonitor-agent-amd64 /tmp/servermonitor-agent-arm64
```
Expected: All tests PASS; both static Linux binaries build cleanly with zero CGO errors.

- [ ] **Step 6: Commit**

```bash
git add internal/agent internal/ingest cmd/agent
git commit -m "feat: add static Linux push agent and server ingestion hub"
```

---

### Task 9: Server HTTP REST API, Live Stream & `cmd/server` Wiring

**Files:**
- Create: `internal/api/router.go`
- Create: `internal/api/handlers_auth.go`
- Create: `internal/api/handlers_servers.go`
- Create: `internal/api/handlers_providers.go`
- Create: `internal/api/handlers_alerts.go`
- Create: `internal/api/web_embed.go`
- Create: `internal/api/webdist/index.html` (minimal placeholder replaced by Task 10 build)
- Create: `internal/api/handlers_test.go`
- Create: `cmd/server/main.go`

**Interfaces:**
- Consumes: `storage.DB`, `crypto.SecretBox`, `auth.Manager`, `provider.Registry`, `provider.Poller`, `notify.Registry`, `alert.Engine`, `ingest.Hub`.
- Produces:
  - `api.NewRouter(deps Dependencies) http.Handler` serving:
    - Public: `GET /api/health`, `GET /api/auth/status`, `POST /api/auth/setup`, `POST /api/auth/login`, `POST /api/auth/logout`, `GET /api/agent/ws`, `POST /api/agent/push`, `GET /api/agent/download/{arch}` (serves prebuilt agent binaries if present in binaries dir)
    - Auth-protected:
      - `GET/POST /api/servers`, `GET/PUT/DELETE /api/servers/{id}`, `POST /api/servers/{id}/rotate-token`, `GET /api/servers/{id}/install-script`, `GET /api/servers/{id}/metrics?from=&to=` (automatically picks `raw` for `<=6h`, `1m` for `<=48h`, `5m` for `<=14d`, `1h` for `>14d` + returns `quota_snapshots` & `provider_bandwidth` series)
      - `GET/POST /api/providers/accounts`, `PUT/DELETE /api/providers/accounts/{id}`, `POST /api/providers/accounts/{id}/test`, `POST /api/providers/accounts/{id}/discover`, `GET /api/providers/tencent/cam-policy`
      - `GET/POST /api/providers/bindings`, `PUT/DELETE /api/providers/bindings/{id}`, `POST /api/providers/bindings/{id}/sync`
      - `GET/POST /api/alerts/rules`, `PUT/DELETE /api/alerts/rules/{id}`, `GET /api/alerts/events`
      - `GET /api/channels/types` (returns `email` active + 5 reserved types), `GET/POST /api/channels`, `PUT/DELETE /api/channels/{id}`, `POST /api/channels/{id}/test`
      - `GET/PUT /api/settings`
      - `GET /api/ws/live` (authenticated WebSocket pushing live server updates to open browsers)
  - `cmd/server/main.go`: loads env config (`PORT`, `DATA_DIR`, `SERVERMONITOR_MASTER_KEY`, `SECURE_COOKIE`, `AGENT_BIN_DIR`), starts DB, seeds default alert rules, starts rollup ticker (5m), provider poller, alert engine, HTTP server with graceful `SIGINT`/`SIGTERM` shutdown.

- [ ] **Step 1: Write failing API integration tests in `internal/api/handlers_test.go`**

```go
func TestAuthLifecycleAndProtectedEndpoints(t *testing.T)                   // unauthenticated GET /api/servers -> 401; setup + login -> 200
func TestProviderAccount_NeverLeaksSecretsAndPreservesOnMaskedUpdate(t *testing.T) // [Review Focus #3] POST account with key/hash -> GET returns masked strings only (never plaintext); PUT with masked placeholder "********" preserves original decrypted secret in DB
func TestNotificationChannel_MasksSMTPPasswordAndSupportsTestSend(t *testing.T)    // [Review Focus #3] POST SMTP channel -> GET masks password; PUT with empty password preserves stored secret; POST /test delivers to mock SMTP server
func TestServerCRUD_MetricsResolutionSwitchingAndInstallScript(t *testing.T)       // verifies 1h range queries raw table, 30d range queries rollup table, install-script contains server URL + systemd unit
func TestProviderBindingAndManualSync_EndToEnd(t *testing.T)                       // creates RackNerd account + binding -> POST /sync -> GET /servers/{id}/metrics returns official quota snapshot
```

- [ ] **Step 2: Run API tests to verify failure**

Run: `go test ./internal/api/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/api/*` and `cmd/server/main.go`**

Use Go 1.22+ stdlib `http.ServeMux` method/path patterns (`"GET /api/servers/{id}"`) so zero extra router framework is needed. Ensure every secret-bearing update handler checks `crypto.IsMaskedOrEmpty` per field and merges with existing decrypted credentials before re-encrypting. On non-`/api/*` GET paths, serve embedded SPA files with fallback to `index.html` for client-side routing.

- [ ] **Step 4: Run full Go test suite & build server binary**

Run:
```bash
go test -race ./... -v
CGO_ENABLED=0 go build ./cmd/server
```
Expected: All Go tests PASS with `-race` clean; `server` binary compiles cleanly.

- [ ] **Step 5: Commit**

```bash
git add internal/api cmd/server
git commit -m "feat: add server REST API, live WS stream, and main entrypoint"
```

---

### Task 10: Web Frontend (React + TypeScript + ECharts), Embedding & Delivery Packaging

**Files:**
- Create: `web/package.json`, `web/tsconfig.json`, `web/vite.config.ts`, `web/index.html`, `web/src/main.tsx`, `web/src/index.css`
- Create: `web/src/types/models.ts`
- Create: `web/src/api/client.ts`
- Create: `web/src/components/Layout.tsx`
- Create: `web/src/components/QuotaCard.tsx`
- Create: `web/src/components/MetricCharts.tsx`
- Create: `web/src/pages/LoginPage.tsx`
- Create: `web/src/pages/OverviewPage.tsx`
- Create: `web/src/pages/ServerDetailPage.tsx`
- Create: `web/src/pages/ProvidersPage.tsx`
- Create: `web/src/pages/AlertsPage.tsx`
- Create: `web/src/pages/SettingsPage.tsx`
- Create: `web/src/App.tsx`
- Create: `web/src/components/QuotaCard.test.tsx` (Vitest unit tests for UI formatting & thresholds)
- Create: `Makefile`, `Dockerfile`, `docker-compose.yml`
- Modify: `internal/api/webdist/` (populated by build target; `.gitignore` ignores generated artifacts except placeholder if appropriate, or keep clean build script)

**Interfaces:**
- Consumes: All REST & WebSocket endpoints from Task 9.
- Produces:
  - Production SPA bundle embedded in `servermonitor-server`
  - `Makefile` targets: `build-ui`, `build-server`, `build-agent`, `build-all`, `test`
  - `Dockerfile` (multi-stage: `node:24-alpine` -> `golang:1.26-alpine` `CGO_ENABLED=0` -> `alpine:3.21` non-root user + `ca-certificates` + `tzdata`) & `docker-compose.yml`

- [ ] **Step 1: Scaffold Vite + React + TypeScript + Tailwind + ECharts + Vitest in `web/`**

Create `web/package.json` with `react`, `react-dom`, `react-router-dom`, `echarts`, `lucide-react`, and devDependencies `vite`, `@vitejs/plugin-react`, `typescript`, `tailwindcss`, `@tailwindcss/vite`, `vitest`, `@testing-library/react`, `jsdom`. Run `npm install` in `web/`.

- [ ] **Step 2: Write failing frontend component/helper tests in `web/src/components/QuotaCard.test.tsx`**

Test:
- Byte formatting (`1.65 TB of 1.95 TB Used / 309.9 GB Free` style accuracy) & color coding (`<70%` emerald/green, `70-85%` amber, `>=85%` red).
- Billing direction badge (`双向计费 (RX+TX)` for RackNerd vs `仅计出流量 (TX)` for Tencent Lighthouse) and CVM non-package display (shows billing mode without fake percentage).
- Timezone formatting helper renders UTC timestamps in `Asia/Shanghai`.

- [ ] **Step 3: Run Vitest to verify failure**

Run: `npm --prefix web test -- --run`
Expected: FAIL.

- [ ] **Step 4: Implement `web/src/*` pages, components, and API client**

Implement all spec §5.6 views cleanly in Chinese UI copy matching user's language, supporting dark/light theme toggle:
- `LoginPage`: calls `/api/auth/status`; shows First-Time Admin Setup Wizard when `needs_setup == true`, otherwise Login form.
- `OverviewPage`: summary cards (Online/Offline, Quota >= 80%, Active Alerts), provider filter & search, live-updating server cards via `/api/ws/live` with CPU/RAM/Disk bars, real-time RX/TX Mbps, and official quota progress bar.
- `ServerDetailPage`: header with specs/status/last-sync +「立即同步」button + Agent 安装命令弹窗; Hero `QuotaCard`; synchronized time range selector (`1h`, `6h`, `1d`, `7d`, `30d`, `custom`) driving 3 ECharts panels: (1) **Bandwidth Graph** (official cumulative curve + red quota limit line), (2) **Transfer Rate** (RX/TX/Total Mbps with Agent vs Provider Cloud Monitor source toggle), (3) **System Resources** (CPU, RAM, Disk, Load); plus Server Alert Rules & History tab.
- `ProvidersPage`: RackNerd (`ctrl.racknerd.com` Key/Hash) & Tencent Cloud (`SecretId`/`SecretKey`/Regions) account cards,「测试连接」, Tencent「发现并绑定实例」modal, and one-click copy「只读 CAM 权限策略 JSON」.
- `AlertsPage`: Global default rules + per-server override editor (Offline, Traffic Quota tiers, Bandwidth Spike static/baseline, Sync Error) + filterable Alert Events table.
- `SettingsPage`: SMTP Email channel form +「发送测试邮件」, reserved channel cards (Telegram / 企业微信 / 飞书 / 钉钉 / Webhook marked「接口已预留，待接入」), display timezone (`Asia/Shanghai`) & external dashboard URL settings.

- [ ] **Step 5: Run frontend unit tests and production build**

Run:
```bash
npm --prefix web test -- --run
npm --prefix web run build
```
Expected: All Vitest tests PASS; `web/dist` builds with zero TypeScript or Vite errors.

- [ ] **Step 6: Create `Makefile`, `Dockerfile`, `docker-compose.yml` and verify full end-to-end embedded build**

Create `Makefile` (`build-ui` copies `web/dist/*` into `internal/api/webdist/`, `build-server`, `build-agent` for `linux/amd64` & `linux/arm64`, `test`), multi-stage `Dockerfile`, and `docker-compose.yml`.

Run:
```bash
make build-all && make test
```
Expected: Embedded `servermonitor-server` binary + static `linux/amd64` & `linux/arm64` `servermonitor-agent` binaries compile cleanly; all Go (`-race`) and Vitest tests PASS.

- [ ] **Step 7: Commit**

```bash
git add web Makefile Dockerfile docker-compose.yml internal/api/webdist
git commit -m "feat: add embedded React + ECharts web UI and Docker/Make packaging"
```

---

## Self-Review Checklist (Verified)

- **Spec coverage**: All 7 spec sections covered — 13 SQLite tables + downsampling (Task 1), single-admin auth + rate limit + AES-256-GCM (Tasks 1–2), RackNerd SolusVM POST + cycle reset (Task 3), Tencent Cloud TC3 Lighthouse/CVM discovery + quota + `GetMonitorData` (Task 4), Poller + backfill + backoff (Task 5), Notifier interface + SMTP HTML/text + 5 reserved channels (Task 6), 4 alert rules + state machine + cooldown/latch (Task 7), static `CGO_ENABLED=0` Linux agent + WS/POST fallback + ring buffer + Hub (Task 8), REST API + secret masking + live WS + `cmd/server` (Task 9), full React/ECharts SPA + embedded binary + Docker (Task 10).
- **Review Focus coverage**: All 5 high-risk real-world failure modes explicitly pinned to tests in Tasks 1, 3, 5, 7, 8, and 9.
- **Type & interface consistency**: `ProviderAdapter`, `Notifier`, `storage.DB`, `crypto.SecretBox`, `auth.Manager`, `ingest.Hub`, and `alert.Engine` signatures align across every task's `Consumes`/`Produces` block.
