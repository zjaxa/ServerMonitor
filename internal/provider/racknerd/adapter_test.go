package racknerd_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/provider"
	"github.com/jay/servermonitor/internal/provider/racknerd"
)

func TestAdapterMetadataAndCapabilities(t *testing.T) {
	adapter := racknerd.NewAdapter(nil)
	if got := adapter.Type(); got != "racknerd_solusvm" {
		t.Fatalf("Type() = %q, want %q", got, "racknerd_solusvm")
	}

	caps := adapter.Capabilities()
	if caps.SupportsDiscovery {
		t.Fatalf("SupportsDiscovery = true, want false")
	}
	if !caps.SupportsQuota {
		t.Fatalf("SupportsQuota = false, want true")
	}
	if caps.SupportsBandwidthSeries {
		t.Fatalf("SupportsBandwidthSeries = true, want false")
	}

	pts, err := adapter.FetchBandwidthSeries(context.Background(), provider.RawCredentials{"key": "k", "hash": "h"}, provider.BindingConfig{}, time.Now().Add(-time.Hour), time.Now())
	if err != nil {
		t.Fatalf("FetchBandwidthSeries unexpected error: %v", err)
	}
	if len(pts) != 0 {
		t.Fatalf("FetchBandwidthSeries len = %d, want 0", len(pts))
	}

	if _, err := adapter.DiscoverResources(context.Background(), provider.RawCredentials{"key": "k", "hash": "h"}, provider.AccountConfig{}); !errors.Is(err, provider.ErrNotSupported) {
		t.Fatalf("DiscoverResources err = %v, want provider.ErrNotSupported", err)
	}
}

func TestFetchQuota_ParsesUnrootedSolusVMXMLViaPOST(t *testing.T) {
	const (
		secretKey  = "RN-KEY-SECRET-ABC"
		secretHash = "RN-HASH-SECRET-XYZ"
	)

	var (
		gotMethod      string
		gotPath        string
		gotRawQuery    string
		gotContentType string
		gotForm        url.Values
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotRawQuery = r.URL.RawQuery
		gotContentType = r.Header.Get("Content-Type")
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed reading body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		gotForm, err = url.ParseQuery(string(bodyBytes))
		if err != nil {
			t.Errorf("failed parsing form: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Real SolusVM PHP responses often return text/html with unrooted XML fragments.
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = io.WriteString(w, `<status>success</status><statusmsg></statusmsg><vmstat>online</vmstat><ipaddr>192.3.81.206</ipaddr><bw>2147483648000,1814194185830,333289462170,84.48</bw>`)
	}))
	defer srv.Close()

	adapter := racknerd.NewAdapter(srv.Client())
	creds := provider.RawCredentials{
		"key":       secretKey,
		"hash":      secretHash,
		"panel_url": srv.URL,
	}

	snap, err := adapter.FetchQuota(context.Background(), creds, provider.BindingConfig{
		ResourceType: provider.ResourceTypeSolusVMVPS,
		ExternalID:   "ddrn0",
	})
	if err != nil {
		t.Fatalf("FetchQuota() unexpected error: %v", err)
	}
	if snap == nil {
		t.Fatalf("FetchQuota() returned nil snapshot")
	}

	// Verify POST-only with credentials strictly in form body, NEVER in URL query.
	if gotMethod != http.MethodPost {
		t.Fatalf("HTTP method = %q, want POST", gotMethod)
	}
	if gotPath != "/api/client/command.php" {
		t.Fatalf("path = %q, want /api/client/command.php", gotPath)
	}
	if gotRawQuery != "" {
		t.Fatalf("URL raw query = %q, want empty (credentials must never be in URL query)", gotRawQuery)
	}
	if !strings.HasPrefix(gotContentType, "application/x-www-form-urlencoded") {
		t.Fatalf("Content-Type = %q, want application/x-www-form-urlencoded", gotContentType)
	}
	if gotForm.Get("key") != secretKey || gotForm.Get("hash") != secretHash {
		t.Fatalf("form credentials mismatch: key=%q hash=%q", gotForm.Get("key"), gotForm.Get("hash"))
	}
	if gotForm.Get("action") != "info" || gotForm.Get("bw") != "true" || gotForm.Get("ipaddr") != "true" {
		t.Fatalf("form params = %v, want action=info&bw=true&ipaddr=true", gotForm)
	}

	// Verify parsed quota values.
	if snap.TotalBytes != 2147483648000 {
		t.Errorf("TotalBytes = %d, want 2147483648000", snap.TotalBytes)
	}
	if snap.UsedBytes != 1814194185830 {
		t.Errorf("UsedBytes = %d, want 1814194185830", snap.UsedBytes)
	}
	if snap.FreeBytes != 333289462170 {
		t.Errorf("FreeBytes = %d, want 333289462170", snap.FreeBytes)
	}
	wantPct := float64(1814194185830) / float64(2147483648000) * 100
	if math.Abs(snap.UsedPct-wantPct) > 0.0001 {
		t.Errorf("UsedPct = %f, want %f", snap.UsedPct, wantPct)
	}
	if snap.BillingDirection != "both" {
		t.Errorf("BillingDirection = %q, want %q", snap.BillingDirection, "both")
	}
	if snap.Timestamp.IsZero() || snap.Timestamp.Location() != time.UTC {
		t.Errorf("Timestamp = %v (loc=%v), want non-zero UTC", snap.Timestamp, snap.Timestamp.Location())
	}
}

func TestFetchQuota_RejectsHTMLMaintenanceAndErrorStatus(t *testing.T) {
	const (
		secretKey  = "SUPER-SENSITIVE-KEY-999"
		secretHash = "SUPER-SENSITIVE-HASH-888"
	)

	cases := []struct {
		name            string
		statusCode      int
		body            string
		wantErrContains string
	}{
		{
			name:            "http 502 html maintenance page",
			statusCode:      http.StatusBadGateway,
			body:            `<!DOCTYPE html><html><head><title>502 Bad Gateway</title></head><body><h1>Maintenance</h1></body></html>`,
			wantErrContains: "HTTP 502",
		},
		{
			name:            "http 200 html maintenance page",
			statusCode:      http.StatusOK,
			body:            `<html><body><p>Panel under scheduled maintenance</p></body></html>`,
			wantErrContains: "HTML",
		},
		{
			name:            "http 200 xhtml without status tag",
			statusCode:      http.StatusOK,
			body:            `<div><p>Unexpected page</p></div>`,
			wantErrContains: "missing <status>",
		},
		{
			name:            "solusvm error status echoing credentials",
			statusCode:      http.StatusOK,
			body:            `<status>error</status><statusmsg>Invalid key ` + secretKey + ` or hash ` + secretHash + `</statusmsg>`,
			wantErrContains: "Invalid key",
		},
		{
			name:            "empty response body",
			statusCode:      http.StatusOK,
			body:            `   `,
			wantErrContains: "empty response",
		},
		{
			name:            "malformed bw field",
			statusCode:      http.StatusOK,
			body:            `<status>success</status><bw>not,enough</bw>`,
			wantErrContains: "unexpected <bw> format",
		},
		{
			name:            "missing bw field",
			statusCode:      http.StatusOK,
			body:            `<status>success</status><statusmsg></statusmsg>`,
			wantErrContains: "missing <bw>",
		},
		{
			name:            "NaN percentage in bw field",
			statusCode:      http.StatusOK,
			body:            `<status>success</status><bw>1000,100,900,NaN</bw>`,
			wantErrContains: "invalid percentage",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(tc.statusCode)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			adapter := racknerd.NewAdapter(srv.Client())
			creds := provider.RawCredentials{
				"key":       secretKey,
				"hash":      secretHash,
				"panel_url": srv.URL,
			}

			snap, err := adapter.FetchQuota(context.Background(), creds, provider.BindingConfig{})
			if hits != 1 {
				t.Fatalf("server hit count = %d, want 1", hits)
			}
			if err == nil {
				t.Fatalf("FetchQuota() returned nil error (snap=%+v), want error", snap)
			}
			if snap != nil {
				t.Fatalf("FetchQuota() returned non-nil snapshot on error: %+v", snap)
			}
			errStr := err.Error()
			if !strings.Contains(errStr, tc.wantErrContains) {
				t.Fatalf("error = %q, want to contain %q", errStr, tc.wantErrContains)
			}
			if strings.Contains(errStr, secretKey) {
				t.Fatalf("error leaked secret key: %q", errStr)
			}
			if strings.Contains(errStr, secretHash) {
				t.Fatalf("error leaked secret hash: %q", errStr)
			}
		})
	}
}

func TestDetectCycleReset_DropsOver20PctAnd100MBOnly(t *testing.T) {
	const (
		mb = int64(1024 * 1024)
		gb = int64(1024 * 1024 * 1024)
		tb = int64(1024 * 1024 * 1024 * 1024)
	)
	now := time.Date(2026, 12, 30, 8, 15, 30, 0, time.FixedZone("CST", 8*3600))
	wantNewKey := "rn-2026-12-30T00:15:30Z"
	prevKey := "rn-2026-11-30T00:00:00Z"

	cases := []struct {
		name      string
		prevUsed  int64
		currUsed  int64
		prevKey   string
		wantKey   string
		wantReset bool
	}{
		{
			name:      "1.65TB to 5GB triggers reset",
			prevUsed:  1650 * gb,
			currUsed:  5 * gb,
			prevKey:   prevKey,
			wantKey:   wantNewKey,
			wantReset: true,
		},
		{
			name:      "1.65TB to 1.64TB minor jitter does not reset",
			prevUsed:  1650 * gb,
			currUsed:  1640 * gb,
			prevKey:   prevKey,
			wantKey:   prevKey,
			wantReset: false,
		},
		{
			name:      "50MB to 1MB under 100MB absolute drop does not reset",
			prevUsed:  50 * mb,
			currUsed:  1 * mb,
			prevKey:   prevKey,
			wantKey:   prevKey,
			wantReset: false,
		},
		{
			name:      "exact 20 percent drop does not reset (must be strictly greater)",
			prevUsed:  1000 * mb,
			currUsed:  800 * mb,
			prevKey:   prevKey,
			wantKey:   prevKey,
			wantReset: false,
		},
		{
			name:      "exact 100MB drop does not reset (must be strictly greater)",
			prevUsed:  100 * mb,
			currUsed:  0,
			prevKey:   prevKey,
			wantKey:   prevKey,
			wantReset: false,
		},
		{
			name:      "just over 20 percent and over 100MB triggers reset",
			prevUsed:  1 * tb,
			currUsed:  799 * gb,
			prevKey:   prevKey,
			wantKey:   wantNewKey,
			wantReset: true,
		},
		{
			name:      "normal usage increase keeps cycle key",
			prevUsed:  500 * gb,
			currUsed:  600 * gb,
			prevKey:   prevKey,
			wantKey:   prevKey,
			wantReset: false,
		},
		{
			name:      "initial snapshot with empty prevKey initializes key without reset",
			prevUsed:  0,
			currUsed:  100 * gb,
			prevKey:   "",
			wantKey:   wantNewKey,
			wantReset: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotKey, gotReset := racknerd.DetectCycleReset(tc.prevUsed, tc.currUsed, tc.prevKey, now)
			if gotReset != tc.wantReset {
				t.Errorf("DetectCycleReset() reset = %v, want %v", gotReset, tc.wantReset)
			}
			if gotKey != tc.wantKey {
				t.Errorf("DetectCycleReset() cycleKey = %q, want %q", gotKey, tc.wantKey)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestValidateCredentials_DefaultURLAndCustomURL(t *testing.T) {
	t.Run("defaults to https://ctrl.racknerd.com when panel_url empty", func(t *testing.T) {
		var capturedURL string
		var capturedMethod string
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				capturedURL = r.URL.String()
				capturedMethod = r.Method
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/html"}},
					Body:       io.NopCloser(strings.NewReader(`<status>success</status><bw>1000,100,900,10</bw>`)),
				}, nil
			}),
		}

		adapter := racknerd.NewAdapter(client)
		err := adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"key": "k1", "hash": "h1"},
			provider.AccountConfig{},
		)
		if err != nil {
			t.Fatalf("ValidateCredentials() unexpected error: %v", err)
		}
		if capturedMethod != http.MethodPost {
			t.Fatalf("method = %q, want POST", capturedMethod)
		}
		if capturedURL != "https://ctrl.racknerd.com/api/client/command.php" {
			t.Fatalf("URL = %q, want %q", capturedURL, "https://ctrl.racknerd.com/api/client/command.php")
		}
	})

	t.Run("validates against custom mock server URL via AccountConfig", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/client/command.php" {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><status>success</status><bw>1000,200,800,20</bw>`)
		}))
		defer srv.Close()

		adapter := racknerd.NewAdapter(srv.Client())
		err := adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"key": "k2", "hash": "h2"},
			provider.AccountConfig{PanelURL: srv.URL + "/"},
		)
		if err != nil {
			t.Fatalf("ValidateCredentials() unexpected error: %v", err)
		}

		// Also accepts panel_url that already includes /api/client/command.php.
		err = adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"key": "k2", "hash": "h2"},
			provider.AccountConfig{PanelURL: srv.URL + "/api/client/command.php"},
		)
		if err != nil {
			t.Fatalf("ValidateCredentials(full path) unexpected error: %v", err)
		}
	})

	t.Run("rejects missing credentials", func(t *testing.T) {
		adapter := racknerd.NewAdapter(nil)
		if err := adapter.ValidateCredentials(context.Background(), provider.RawCredentials{"key": "only-key"}, provider.AccountConfig{}); err == nil {
			t.Fatalf("expected error for missing hash")
		}
		if err := adapter.ValidateCredentials(context.Background(), provider.RawCredentials{"hash": "only-hash"}, provider.AccountConfig{}); err == nil {
			t.Fatalf("expected error for missing key")
		}
	})

	t.Run("reports clear error on Cloudflare challenge HTTP 403", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hdr := make(http.Header)
				hdr.Set("Server", "cloudflare")
				hdr.Set("Cf-Mitigated", "challenge")
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Header:     hdr,
					Body:       io.NopCloser(strings.NewReader(`<!DOCTYPE html><html><head><title>Just a moment...</title></head></html>`)),
				}, nil
			}),
		}
		adapter := racknerd.NewAdapter(client)
		err := adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"key": "k-secret", "hash": "h-secret"},
			provider.AccountConfig{PanelURL: "https://ctrl.racknerd.com"},
		)
		if err == nil {
			t.Fatalf("expected error on Cloudflare 403")
		}
		if !strings.Contains(err.Error(), "Cloudflare anti-bot challenge") {
			t.Fatalf("error = %q, want mention of Cloudflare anti-bot challenge", err.Error())
		}
		if strings.Contains(err.Error(), "k-secret") || strings.Contains(err.Error(), "h-secret") {
			t.Fatalf("error leaked credentials: %q", err.Error())
		}
	})

	t.Run("parses RackNerd ctrl wrapped XML response (<ctrl>...</ctrl>)", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/xml; charset=UTF-8"}},
					Body: io.NopCloser(strings.NewReader(
						`<?xml version="1.0" encoding="UTF-8"?><ctrl><status>success</status><statusmsg></statusmsg><hostname>ddrn0</hostname><ipaddress>192.3.81.206</ipaddress><bw>2147483648000,1814194185830,333289462170,84</bw></ctrl>`,
					)),
				}, nil
			}),
		}
		adapter := racknerd.NewAdapter(client)
		snap, err := adapter.FetchQuota(
			context.Background(),
			provider.RawCredentials{"key": "k1", "hash": "h1", "panel_url": "https://ctrl.racknerd.com/api/client/command.php"},
			provider.BindingConfig{},
		)
		if err != nil {
			t.Fatalf("FetchQuota(<ctrl>) unexpected error: %v", err)
		}
		if snap.TotalBytes != 2147483648000 || snap.UsedBytes != 1814194185830 || snap.FreeBytes != 333289462170 {
			t.Fatalf("unexpected quota bytes: %+v", snap)
		}
		if snap.BillingDirection != provider.BillingDirectionBoth {
			t.Fatalf("BillingDirection = %q, want both", snap.BillingDirection)
		}
	})

	t.Run("parses RackNerd ctrl wrapped error status", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/xml; charset=UTF-8"}},
					Body: io.NopCloser(strings.NewReader(
						`<?xml version="1.0" encoding="UTF-8"?><ctrl><status>error</status><statusmsg>Invalid key or hash</statusmsg></ctrl>`,
					)),
				}, nil
			}),
		}
		adapter := racknerd.NewAdapter(client)
		err := adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"key": "k1", "hash": "h1"},
			provider.AccountConfig{},
		)
		if err == nil || !strings.Contains(err.Error(), "Invalid key or hash") {
			t.Fatalf("err = %v, want Invalid key or hash", err)
		}
	})
}
