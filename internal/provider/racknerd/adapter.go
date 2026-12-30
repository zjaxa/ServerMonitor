package racknerd

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jay/servermonitor/internal/provider"
)

const (
	// DefaultPanelURL is the default SolusVM client control panel URL for RackNerd.
	DefaultPanelURL = "https://ctrl.racknerd.com"
	// DefaultTimeout is the default HTTP client timeout for RackNerd API requests.
	DefaultTimeout = 15 * time.Second

	commandPath            = "/api/client/command.php"
	maxResponseBodyBytes   = 1 << 20 // 1 MiB safety limit against huge HTML/error responses
	minCycleResetDropBytes = int64(100 * 1024 * 1024)
	minCycleResetDropRatio = 0.20
)

// Adapter implements provider.ProviderAdapter for RackNerd SolusVM client panels.
type Adapter struct {
	httpClient *http.Client
	now        func() time.Time
}

// NewAdapter constructs a RackNerd SolusVM adapter. If httpClient is nil, a default client with 15s timeout is used.
func NewAdapter(httpClient *http.Client) *Adapter {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DefaultTimeout}
	}
	return &Adapter{
		httpClient: httpClient,
		now:        time.Now,
	}
}

// Type returns the canonical provider type identifier.
func (a *Adapter) Type() string {
	return provider.ProviderTypeRackNerd
}

// Capabilities reports that RackNerd supports authoritative quota polling only.
func (a *Adapter) Capabilities() provider.ProviderCapabilities {
	return provider.ProviderCapabilities{
		SupportsDiscovery:       false,
		SupportsQuota:           true,
		SupportsBandwidthSeries: false,
	}
}

// ValidateCredentials verifies that the configured RackNerd API key and hash authenticate against the panel.
func (a *Adapter) ValidateCredentials(ctx context.Context, creds provider.RawCredentials, cfg provider.AccountConfig) error {
	key, hash, panelURL, err := parseCredentials(creds, cfg.PanelURL)
	if err != nil {
		return err
	}
	_, err = a.fetchInfo(ctx, key, hash, panelURL)
	return err
}

// DiscoverResources is not supported for single-VPS SolusVM credentials.
func (a *Adapter) DiscoverResources(context.Context, provider.RawCredentials, provider.AccountConfig) ([]provider.DiscoveredResource, error) {
	return nil, provider.ErrNotSupported
}

// FetchQuota fetches the authoritative bandwidth quota snapshot from SolusVM via HTTP POST.
func (a *Adapter) FetchQuota(ctx context.Context, creds provider.RawCredentials, _ provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
	key, hash, panelURL, err := parseCredentials(creds, "")
	if err != nil {
		return nil, err
	}

	info, err := a.fetchInfo(ctx, key, hash, panelURL)
	if err != nil {
		return nil, err
	}

	total, used, free, pct, err := parseBandwidthField(info.BW)
	if err != nil {
		return nil, err
	}

	return &provider.TrafficQuotaSnapshot{
		Timestamp:        a.now().UTC(),
		TotalBytes:       total,
		UsedBytes:        used,
		FreeBytes:        free,
		UsedPct:          pct,
		BillingDirection: provider.BillingDirectionBoth,
	}, nil
}

// FetchBandwidthSeries returns nil, nil because SolusVM client API does not expose historical bandwidth time series.
func (a *Adapter) FetchBandwidthSeries(context.Context, provider.RawCredentials, provider.BindingConfig, time.Time, time.Time) ([]provider.BandwidthPoint, error) {
	return nil, nil
}

// DetectCycleReset determines whether a new RackNerd monthly billing cycle has started.
// A reset triggers ONLY when used bytes dropped by strictly more than 20% AND strictly more than 100 MiB
// compared to the previous valid snapshot, preventing minor measurement jitter from unlocking alerts.
func DetectCycleReset(prevUsed, currUsed int64, prevCycleKey string, now time.Time) (string, bool) {
	newKey := fmt.Sprintf("rn-%s", now.UTC().Format("2006-01-02T15:04:05Z"))
	if prevUsed > 0 && currUsed >= 0 && currUsed < prevUsed {
		drop := prevUsed - currUsed
		dropRatio := float64(drop) / float64(prevUsed)
		if drop > minCycleResetDropBytes && dropRatio > minCycleResetDropRatio {
			return newKey, true
		}
	}
	if prevCycleKey == "" {
		return newKey, false
	}
	return prevCycleKey, false
}

type solusVMInfo struct {
	XMLName   xml.Name `xml:"root"`
	Status    string   `xml:"status"`
	StatusMsg string   `xml:"statusmsg"`
	BW        string   `xml:"bw"`
	IPAddress string   `xml:"ipaddress"`
	IPAddr    string   `xml:"ipaddr"`
	Hostname  string   `xml:"hostname"`
	VMStat    string   `xml:"vmstat"`
}

func (a *Adapter) fetchInfo(ctx context.Context, key, hash, panelURL string) (*solusVMInfo, error) {
	endpoint, err := buildEndpointURL(panelURL)
	if err != nil {
		return nil, err
	}

	form := url.Values{}
	form.Set("key", key)
	form.Set("hash", hash)
	form.Set("action", "info")
	form.Set("bw", "true")
	form.Set("ipaddr", "true")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("racknerd: build request: %s", sanitizeSecrets(err.Error(), key, hash))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("racknerd: request failed: %s", sanitizeSecrets(err.Error(), key, hash))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("racknerd: read response: %s", sanitizeSecrets(err.Error(), key, hash))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusForbidden && isCloudflareChallenge(resp.Header, body) {
			return nil, errors.New("racknerd: blocked by Cloudflare anti-bot challenge (HTTP 403) — contact RackNerd support to allow this server IP on /api/client/command.php, or enable Local NIC Monthly Traffic Quota on the server")
		}
		return nil, fmt.Errorf("racknerd: panel returned HTTP %d", resp.StatusCode)
	}

	info, err := parseSolusVMXML(body)
	if err != nil {
		return nil, fmt.Errorf("racknerd: %s", sanitizeSecrets(err.Error(), key, hash))
	}
	return info, nil
}

func parseSolusVMXML(raw []byte) (*solusVMInfo, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil, errors.New("empty response from panel")
	}

	// Reject HTML maintenance/error pages even if returned with HTTP 200.
	lower := strings.ToLower(string(trimmed))
	if strings.HasPrefix(lower, "<!doctype") ||
		strings.HasPrefix(lower, "<html") ||
		strings.Contains(lower, "<html") ||
		strings.Contains(lower, "<head>") ||
		strings.Contains(lower, "<body") {
		return nil, errors.New("panel returned HTML page instead of SolusVM XML")
	}

	// Strip optional XML declaration before wrapping unrooted XML fragments in <root>...</root>.
	if bytes.HasPrefix(trimmed, []byte("<?xml")) {
		if idx := bytes.Index(trimmed, []byte("?>")); idx >= 0 {
			trimmed = bytes.TrimSpace(trimmed[idx+2:])
		}
	}

	wrapped := make([]byte, 0, len(trimmed)+len("<root></root>"))
	wrapped = append(wrapped, "<root>"...)
	wrapped = append(wrapped, trimmed...)
	wrapped = append(wrapped, "</root>"...)

	// Decode token-by-token so both bare SolusVM XML fragments (<status>...</status><bw>...</bw>)
	// and panel-wrapped XML documents (such as RackNerd's <ctrl><status>...</status><bw>...</bw></ctrl>)
	// are parsed cleanly while still enforcing well-formed XML.
	dec := xml.NewDecoder(bytes.NewReader(wrapped))
	var info solusVMInfo
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid XML response: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch strings.ToLower(se.Name.Local) {
		case "status":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return nil, fmt.Errorf("invalid XML response: %w", err)
			}
			info.Status = v
		case "statusmsg":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return nil, fmt.Errorf("invalid XML response: %w", err)
			}
			info.StatusMsg = v
		case "bw":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return nil, fmt.Errorf("invalid XML response: %w", err)
			}
			info.BW = v
		case "ipaddress":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return nil, fmt.Errorf("invalid XML response: %w", err)
			}
			info.IPAddress = v
		case "ipaddr":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return nil, fmt.Errorf("invalid XML response: %w", err)
			}
			info.IPAddr = v
		case "hostname":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return nil, fmt.Errorf("invalid XML response: %w", err)
			}
			info.Hostname = v
		case "vmstat":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return nil, fmt.Errorf("invalid XML response: %w", err)
			}
			info.VMStat = v
		}
	}

	status := strings.ToLower(strings.TrimSpace(info.Status))
	if status == "" {
		return nil, errors.New("missing <status> element in response")
	}
	if status != "success" {
		msg := strings.TrimSpace(info.StatusMsg)
		if msg == "" {
			msg = status
		}
		return nil, fmt.Errorf("panel returned error status: %s", msg)
	}

	return &info, nil
}

func parseBandwidthField(bw string) (total, used, free int64, usedPct float64, err error) {
	bw = strings.TrimSpace(bw)
	if bw == "" {
		return 0, 0, 0, 0, errors.New("racknerd: missing <bw> field in response")
	}
	parts := strings.Split(bw, ",")
	if len(parts) != 4 {
		return 0, 0, 0, 0, fmt.Errorf("racknerd: unexpected <bw> format (got %d fields, want 4)", len(parts))
	}

	total, err = strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil || total < 0 {
		return 0, 0, 0, 0, errors.New("racknerd: invalid total bytes in <bw> field")
	}
	used, err = strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil || used < 0 {
		return 0, 0, 0, 0, errors.New("racknerd: invalid used bytes in <bw> field")
	}
	free, err = strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
	if err != nil {
		return 0, 0, 0, 0, errors.New("racknerd: invalid free bytes in <bw> field")
	}
	reportedPct, err := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
	if err != nil || math.IsNaN(reportedPct) || math.IsInf(reportedPct, 0) {
		return 0, 0, 0, 0, errors.New("racknerd: invalid percentage in <bw> field")
	}

	if total > 0 {
		usedPct = float64(used) / float64(total) * 100
	} else {
		usedPct = reportedPct
	}
	return total, used, free, usedPct, nil
}

func parseCredentials(creds provider.RawCredentials, cfgPanelURL string) (key, hash, panelURL string, err error) {
	key = strings.TrimSpace(creds["key"])
	if key == "" {
		key = strings.TrimSpace(creds["api_key"])
	}
	hash = strings.TrimSpace(creds["hash"])
	if hash == "" {
		hash = strings.TrimSpace(creds["api_hash"])
	}
	if key == "" || hash == "" {
		return "", "", "", errors.New("racknerd: api key and hash are required")
	}

	panelURL = strings.TrimSpace(cfgPanelURL)
	if panelURL == "" {
		panelURL = strings.TrimSpace(creds["panel_url"])
	}
	if panelURL == "" {
		panelURL = DefaultPanelURL
	}
	return key, hash, panelURL, nil
}

func buildEndpointURL(panelURL string) (string, error) {
	raw := strings.TrimSpace(panelURL)
	if raw == "" {
		raw = DefaultPanelURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("racknerd: invalid panel_url")
	}
	u.RawQuery = ""
	u.Fragment = ""

	trimmedPath := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(trimmedPath, commandPath) {
		u.Path = trimmedPath
	} else {
		u.Path = trimmedPath + commandPath
	}
	return u.String(), nil
}

func isCloudflareChallenge(h http.Header, body []byte) bool {
	if strings.EqualFold(strings.TrimSpace(h.Get("Cf-Mitigated")), "challenge") {
		return true
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "challenges.cloudflare.com") ||
		(strings.Contains(lower, "just a moment") && strings.Contains(strings.ToLower(h.Get("Server")), "cloudflare"))
}

func sanitizeSecrets(msg string, secrets ...string) string {
	out := msg
	for _, s := range secrets {
		if s == "" {
			continue
		}
		out = strings.ReplaceAll(out, s, "[REDACTED]")
		if esc := url.QueryEscape(s); esc != "" && esc != s {
			out = strings.ReplaceAll(out, esc, "[REDACTED]")
		}
	}
	return out
}
