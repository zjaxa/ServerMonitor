package tencent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jay/servermonitor/internal/provider"
)

const (
	// DefaultTimeout is the default HTTP client timeout for Tencent Cloud API requests.
	DefaultTimeout = 15 * time.Second

	serviceLighthouse = "lighthouse"
	serviceCVM        = "cvm"
	serviceMonitor    = "monitor"

	versionLighthouse = "2020-03-24"
	versionCVM        = "2017-03-12"
	versionMonitor    = "2018-07-24"

	defaultLighthouseEndpoint = "https://lighthouse.tencentcloudapi.com"
	defaultCVMEndpoint        = "https://cvm.tencentcloudapi.com"
	defaultMonitorEndpoint    = "https://monitor.tencentcloudapi.com"

	defaultValidateRegion = "ap-guangzhou"
	discoverPageLimit     = 100
	maxMonitorDataPoints  = 1440
	maxResponseBodyBytes  = 4 << 20 // 4 MiB

	lighthouseMBytesPerSecToBps = 8_000_000.0 // 1 MBytes/s = 8 Mbps = 8,000,000 bps
	cvmMbpsToBps                = 1_000_000.0 // 1 Mbps = 1,000,000 bps
	monitorSourceLabel          = "tc_monitor"
)

const readOnlyCAMPolicyJSON = `{
  "version": "2.0",
  "statement": [
    {
      "effect": "allow",
      "action": [
        "lighthouse:DescribeInstances",
        "lighthouse:DescribeInstancesTrafficPackages",
        "cvm:DescribeInstances",
        "monitor:GetMonitorData"
      ],
      "resource": [
        "*"
      ]
    }
  ]
}`

// ReadOnlyCAMPolicyJSON returns the exact least-privilege read-only Tencent Cloud CAM policy JSON
// covering only the 4 read-only actions invoked by this adapter.
func ReadOnlyCAMPolicyJSON() string {
	return readOnlyCAMPolicyJSON
}

// APIError represents a structured error returned in a Tencent Cloud API v3 Response.Error envelope.
type APIError struct {
	Service   string
	Action    string
	Code      string
	Message   string
	RequestID string
}

func (e *APIError) Error() string {
	if e.RequestID != "" {
		return fmt.Sprintf("tencent %s:%s failed (%s): %s (request_id=%s)", e.Service, e.Action, e.Code, e.Message, e.RequestID)
	}
	return fmt.Sprintf("tencent %s:%s failed (%s): %s", e.Service, e.Action, e.Code, e.Message)
}

type allowedActionSpec struct {
	version         string
	defaultEndpoint string
}

var allowedReadOnlyActions = map[string]allowedActionSpec{
	serviceLighthouse + ":DescribeInstances":                {version: versionLighthouse, defaultEndpoint: defaultLighthouseEndpoint},
	serviceLighthouse + ":DescribeInstancesTrafficPackages": {version: versionLighthouse, defaultEndpoint: defaultLighthouseEndpoint},
	serviceCVM + ":DescribeInstances":                       {version: versionCVM, defaultEndpoint: defaultCVMEndpoint},
	serviceMonitor + ":GetMonitorData":                      {version: versionMonitor, defaultEndpoint: defaultMonitorEndpoint},
}

// Adapter implements provider.ProviderAdapter for Tencent Cloud Lighthouse and CVM (strictly read-only).
type Adapter struct {
	httpClient *http.Client
	endpoints  map[string]string
	now        func() time.Time
}

// NewAdapter constructs a Tencent Cloud adapter. If httpClient is nil, a default client with 15s timeout is used.
func NewAdapter(httpClient *http.Client) *Adapter {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DefaultTimeout}
	}
	return &Adapter{
		httpClient: httpClient,
		now:        time.Now,
	}
}

// WithEndpoints returns a shallow copy of the adapter with custom service endpoint URLs (e.g. for testing).
// Supported service keys: "lighthouse", "cvm", "monitor".
func (a *Adapter) WithEndpoints(endpoints map[string]string) *Adapter {
	copied := make(map[string]string, len(a.endpoints)+len(endpoints))
	for k, v := range a.endpoints {
		copied[k] = v
	}
	for k, v := range endpoints {
		copied[k] = v
	}
	return &Adapter{
		httpClient: a.httpClient,
		endpoints:  copied,
		now:        a.now,
	}
}

// Type returns the canonical provider type identifier.
func (a *Adapter) Type() string {
	return provider.ProviderTypeTencent
}

// Capabilities reports that Tencent Cloud supports discovery, Lighthouse quota, and cloud-monitor bandwidth series.
func (a *Adapter) Capabilities() provider.ProviderCapabilities {
	return provider.ProviderCapabilities{
		SupportsDiscovery:       true,
		SupportsQuota:           true,
		SupportsBandwidthSeries: true,
	}
}

// ValidateCredentials verifies Tencent Cloud credentials with a minimal read-only DescribeInstances probe.
func (a *Adapter) ValidateCredentials(ctx context.Context, creds provider.RawCredentials, cfg provider.AccountConfig) error {
	secretID, secretKey, err := parseCredentials(creds)
	if err != nil {
		return err
	}

	region := defaultValidateRegion
	if regions := normalizeRegions(cfg.Regions); len(regions) > 0 {
		region = regions[0]
	}

	probeReq := map[string]any{"Offset": 0, "Limit": 1}
	var lhResp lighthouseDescribeResp
	err = a.callAPI(ctx, secretID, secretKey, serviceLighthouse, "DescribeInstances", region, probeReq, &lhResp)
	if err == nil {
		return nil
	}
	if isInvalidCredentialsError(err) {
		return err
	}

	// If Lighthouse is unauthorized for a CVM-only CAM sub-account, verify CVM read permission as fallback.
	if isUnauthorizedError(err) {
		var cvmResp cvmDescribeResp
		if cvmErr := a.callAPI(ctx, secretID, secretKey, serviceCVM, "DescribeInstances", region, probeReq, &cvmResp); cvmErr == nil {
			return nil
		}
	}
	return err
}

// DiscoverResources enumerates Lighthouse and CVM instances across all configured regions.
func (a *Adapter) DiscoverResources(ctx context.Context, creds provider.RawCredentials, cfg provider.AccountConfig) ([]provider.DiscoveredResource, error) {
	secretID, secretKey, err := parseCredentials(creds)
	if err != nil {
		return nil, err
	}

	regions := normalizeRegions(cfg.Regions)
	if len(regions) == 0 {
		return nil, errors.New("tencent: at least one region is required for discovery")
	}

	var (
		resources    []provider.DiscoveredResource
		successCalls int
		firstErr     error
	)

	for _, region := range regions {
		lhItems, lhErr := a.discoverLighthouseRegion(ctx, secretID, secretKey, region)
		if lhErr != nil {
			if isInvalidCredentialsError(lhErr) {
				return nil, lhErr
			}
			if firstErr == nil {
				firstErr = lhErr
			}
		} else {
			successCalls++
			resources = append(resources, lhItems...)
		}

		cvmItems, cvmErr := a.discoverCVMRegion(ctx, secretID, secretKey, region)
		if cvmErr != nil {
			if isInvalidCredentialsError(cvmErr) {
				return nil, cvmErr
			}
			if firstErr == nil {
				firstErr = cvmErr
			}
		} else {
			successCalls++
			resources = append(resources, cvmItems...)
		}
	}

	if successCalls == 0 && firstErr != nil {
		return nil, firstErr
	}
	return resources, nil
}

// FetchQuota retrieves the active monthly traffic package for Lighthouse instances.
// For CVM instances, returns (nil, nil) without fabricating an official traffic quota.
func (a *Adapter) FetchQuota(ctx context.Context, creds provider.RawCredentials, binding provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
	switch binding.ResourceType {
	case provider.ResourceTypeCVM:
		// CVM has no official monthly traffic package quota; do not fabricate one.
		return nil, nil
	case provider.ResourceTypeLighthouse:
		secretID, secretKey, err := parseCredentials(creds)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(binding.ExternalID) == "" || strings.TrimSpace(binding.Region) == "" {
			return nil, errors.New("tencent: external_id and region are required for lighthouse quota fetch")
		}
		return a.fetchLighthouseQuota(ctx, secretID, secretKey, binding.ExternalID, binding.Region)
	default:
		return nil, fmt.Errorf("tencent: unsupported resource_type %q for quota fetch", binding.ResourceType)
	}
}

// FetchBandwidthSeries retrieves Cloud Monitor outbound/inbound bandwidth series normalized to bits per second (bps).
// Lighthouse metrics (QCE/LIGHTHOUSE) are reported in MBytes/s (* 8_000_000 bps).
// CVM metrics (QCE/CVM) are reported in Mbps (* 1_000_000 bps).
func (a *Adapter) FetchBandwidthSeries(ctx context.Context, creds provider.RawCredentials, binding provider.BindingConfig, from, to time.Time) ([]provider.BandwidthPoint, error) {
	secretID, secretKey, err := parseCredentials(creds)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(binding.ExternalID) == "" || strings.TrimSpace(binding.Region) == "" {
		return nil, errors.New("tencent: external_id and region are required for bandwidth series")
	}
	if to.Before(from) {
		return nil, errors.New("tencent: invalid time range (to before from)")
	}

	var namespace, outMetric, inMetric string
	var multiplier float64

	switch binding.ResourceType {
	case provider.ResourceTypeLighthouse:
		namespace = "QCE/LIGHTHOUSE"
		outMetric = "LighthouseOuttraffic"
		inMetric = "LighthouseIntraffic"
		multiplier = lighthouseMBytesPerSecToBps
	case provider.ResourceTypeCVM:
		namespace = "QCE/CVM"
		outMetric = "WanOuttraffic"
		inMetric = "WanIntraffic"
		multiplier = cvmMbpsToBps
	default:
		return nil, fmt.Errorf("tencent: unsupported resource_type %q for bandwidth series", binding.ResourceType)
	}

	period := 300
	if to.Sub(from) <= 24*time.Hour {
		period = 60
	}

	byTS := make(map[int64]*provider.BandwidthPoint)
	maxWindow := time.Duration(period*maxMonitorDataPoints) * time.Second

	fromUTC := from.UTC()
	toUTC := to.UTC()
	for chunkStart := fromUTC; !chunkStart.After(toUTC); {
		chunkEnd := chunkStart.Add(maxWindow)
		if chunkEnd.After(toUTC) {
			chunkEnd = toUTC
		}

		if err := a.fetchMonitorMetric(ctx, secretID, secretKey, binding.Region, binding.ExternalID, namespace, outMetric, period, chunkStart, chunkEnd, multiplier, true, byTS); err != nil {
			return nil, err
		}
		if err := a.fetchMonitorMetric(ctx, secretID, secretKey, binding.Region, binding.ExternalID, namespace, inMetric, period, chunkStart, chunkEnd, multiplier, false, byTS); err != nil {
			return nil, err
		}

		if !chunkEnd.Before(toUTC) {
			break
		}
		chunkStart = chunkEnd
	}

	timestamps := make([]int64, 0, len(byTS))
	for ts := range byTS {
		timestamps = append(timestamps, ts)
	}
	sort.Slice(timestamps, func(i, j int) bool { return timestamps[i] < timestamps[j] })

	points := make([]provider.BandwidthPoint, 0, len(timestamps))
	for _, ts := range timestamps {
		points = append(points, *byTS[ts])
	}
	return points, nil
}

type lighthouseDescribeResp struct {
	TotalCount  int `json:"TotalCount"`
	InstanceSet []struct {
		InstanceId         string   `json:"InstanceId"`
		InstanceName       string   `json:"InstanceName"`
		PublicAddresses    []string `json:"PublicAddresses"`
		InstanceChargeType string   `json:"InstanceChargeType"`
		InternetAccessible struct {
			InternetChargeType      string `json:"InternetChargeType"`
			InternetMaxBandwidthOut int64  `json:"InternetMaxBandwidthOut"`
		} `json:"InternetAccessible"`
	} `json:"InstanceSet"`
}

func (a *Adapter) discoverLighthouseRegion(ctx context.Context, secretID, secretKey, region string) ([]provider.DiscoveredResource, error) {
	var out []provider.DiscoveredResource
	for offset := 0; ; {
		req := map[string]any{
			"Offset": offset,
			"Limit":  discoverPageLimit,
		}
		var resp lighthouseDescribeResp
		if err := a.callAPI(ctx, secretID, secretKey, serviceLighthouse, "DescribeInstances", region, req, &resp); err != nil {
			return nil, err
		}
		for _, inst := range resp.InstanceSet {
			pubIP := ""
			if len(inst.PublicAddresses) > 0 {
				pubIP = inst.PublicAddresses[0]
			}
			billingMode := inst.InternetAccessible.InternetChargeType
			if billingMode == "" {
				billingMode = "TRAFFIC_PACKAGE"
			}
			out = append(out, provider.DiscoveredResource{
				ResourceType:     provider.ResourceTypeLighthouse,
				ExternalID:       inst.InstanceId,
				Name:             inst.InstanceName,
				Region:           region,
				PublicIP:         pubIP,
				BillingMode:      billingMode,
				MaxBandwidthMbps: inst.InternetAccessible.InternetMaxBandwidthOut,
			})
		}
		offset += len(resp.InstanceSet)
		if len(resp.InstanceSet) == 0 || offset >= resp.TotalCount {
			break
		}
	}
	return out, nil
}

type cvmDescribeResp struct {
	TotalCount  int `json:"TotalCount"`
	InstanceSet []struct {
		InstanceId         string   `json:"InstanceId"`
		InstanceName       string   `json:"InstanceName"`
		PublicIpAddresses  []string `json:"PublicIpAddresses"`
		InstanceChargeType string   `json:"InstanceChargeType"`
		InternetAccessible struct {
			InternetChargeType      string `json:"InternetChargeType"`
			InternetMaxBandwidthOut int64  `json:"InternetMaxBandwidthOut"`
		} `json:"InternetAccessible"`
	} `json:"InstanceSet"`
}

func (a *Adapter) discoverCVMRegion(ctx context.Context, secretID, secretKey, region string) ([]provider.DiscoveredResource, error) {
	var out []provider.DiscoveredResource
	for offset := 0; ; {
		req := map[string]any{
			"Offset": offset,
			"Limit":  discoverPageLimit,
		}
		var resp cvmDescribeResp
		if err := a.callAPI(ctx, secretID, secretKey, serviceCVM, "DescribeInstances", region, req, &resp); err != nil {
			return nil, err
		}
		for _, inst := range resp.InstanceSet {
			pubIP := ""
			if len(inst.PublicIpAddresses) > 0 {
				pubIP = inst.PublicIpAddresses[0]
			}
			billingMode := inst.InternetAccessible.InternetChargeType
			if billingMode == "" {
				billingMode = inst.InstanceChargeType
			}
			out = append(out, provider.DiscoveredResource{
				ResourceType:     provider.ResourceTypeCVM,
				ExternalID:       inst.InstanceId,
				Name:             inst.InstanceName,
				Region:           region,
				PublicIP:         pubIP,
				BillingMode:      billingMode,
				MaxBandwidthMbps: inst.InternetAccessible.InternetMaxBandwidthOut,
			})
		}
		offset += len(resp.InstanceSet)
		if len(resp.InstanceSet) == 0 || offset >= resp.TotalCount {
			break
		}
	}
	return out, nil
}

type trafficPackage struct {
	TrafficPackageId        string `json:"TrafficPackageId"`
	TrafficUsed             int64  `json:"TrafficUsed"`
	TrafficPackageTotal     int64  `json:"TrafficPackageTotal"`
	TrafficPackageRemaining int64  `json:"TrafficPackageRemaining"`
	TrafficOverflow         int64  `json:"TrafficOverflow"`
	StartTime               string `json:"StartTime"`
	EndTime                 string `json:"EndTime"`
	Deadline                string `json:"Deadline"`
	Status                  string `json:"Status"`
}

type lighthouseTrafficPackagesResp struct {
	TotalCount                int `json:"TotalCount"`
	InstanceTrafficPackageSet []struct {
		InstanceId        string           `json:"InstanceId"`
		TrafficPackageSet []trafficPackage `json:"TrafficPackageSet"`
	} `json:"InstanceTrafficPackageSet"`
}

func (a *Adapter) fetchLighthouseQuota(ctx context.Context, secretID, secretKey, instanceID, region string) (*provider.TrafficQuotaSnapshot, error) {
	req := map[string]any{
		"InstanceIds": []string{instanceID},
	}
	var resp lighthouseTrafficPackagesResp
	if err := a.callAPI(ctx, secretID, secretKey, serviceLighthouse, "DescribeInstancesTrafficPackages", region, req, &resp); err != nil {
		return nil, err
	}

	var pkgs []trafficPackage
	for _, item := range resp.InstanceTrafficPackageSet {
		if item.InstanceId == instanceID || len(resp.InstanceTrafficPackageSet) == 1 {
			pkgs = item.TrafficPackageSet
			break
		}
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("tencent: no traffic packages returned for lighthouse instance %s", instanceID)
	}

	nowUTC := a.now().UTC()
	active := selectActiveTrafficPackage(pkgs, nowUTC)

	var cycleStart, cycleEnd *time.Time
	if t, ok := parseTencentTime(active.StartTime); ok {
		cycleStart = &t
	}
	endStr := active.EndTime
	if endStr == "" {
		endStr = active.Deadline
	}
	endKeyPart := strings.TrimSpace(endStr)
	if t, ok := parseTencentTime(endStr); ok {
		cycleEnd = &t
		endKeyPart = t.UTC().Format(time.RFC3339)
	}

	var usedPct float64
	if active.TrafficPackageTotal > 0 {
		usedPct = float64(active.TrafficUsed) / float64(active.TrafficPackageTotal) * 100
	}

	return &provider.TrafficQuotaSnapshot{
		Timestamp:        nowUTC,
		TotalBytes:       active.TrafficPackageTotal,
		UsedBytes:        active.TrafficUsed,
		FreeBytes:        active.TrafficPackageRemaining,
		UsedPct:          usedPct,
		BillingDirection: provider.BillingDirectionOutbound,
		CycleStart:       cycleStart,
		CycleEnd:         cycleEnd,
		CycleKey:         fmt.Sprintf("lh-%s-%s", instanceID, endKeyPart),
	}, nil
}

func selectActiveTrafficPackage(pkgs []trafficPackage, now time.Time) trafficPackage {
	for _, p := range pkgs {
		if strings.EqualFold(strings.TrimSpace(p.Status), "IN_USE") {
			return p
		}
	}
	for _, p := range pkgs {
		if strings.EqualFold(strings.TrimSpace(p.Status), "NETWORK_NORMAL") {
			return p
		}
	}
	for _, p := range pkgs {
		start, okS := parseTencentTime(p.StartTime)
		end, okE := parseTencentTime(p.EndTime)
		if okS && okE && !now.Before(start) && now.Before(end) {
			return p
		}
	}
	return pkgs[0]
}

type getMonitorDataResp struct {
	Period     int    `json:"Period"`
	MetricName string `json:"MetricName"`
	DataPoints []struct {
		Timestamps []int64   `json:"Timestamps"`
		Values     []float64 `json:"Values"`
	} `json:"DataPoints"`
}

func (a *Adapter) fetchMonitorMetric(
	ctx context.Context,
	secretID, secretKey, region, instanceID, namespace, metricName string,
	period int,
	from, to time.Time,
	multiplier float64,
	isOutbound bool,
	byTS map[int64]*provider.BandwidthPoint,
) error {
	req := map[string]any{
		"Namespace":  namespace,
		"MetricName": metricName,
		"Period":     period,
		"StartTime":  from.UTC().Format(time.RFC3339),
		"EndTime":    to.UTC().Format(time.RFC3339),
		"Instances": []map[string]any{
			{
				"Dimensions": []map[string]string{
					{
						"Name":  "InstanceId",
						"Value": instanceID,
					},
				},
			},
		},
	}

	var resp getMonitorDataResp
	if err := a.callAPI(ctx, secretID, secretKey, serviceMonitor, "GetMonitorData", region, req, &resp); err != nil {
		return err
	}

	for _, dp := range resp.DataPoints {
		n := len(dp.Timestamps)
		if len(dp.Values) < n {
			n = len(dp.Values)
		}
		for i := 0; i < n; i++ {
			ts := dp.Timestamps[i]
			val := dp.Values[i]
			if val < 0 {
				val = 0
			}
			bps := val * multiplier

			pt, ok := byTS[ts]
			if !ok {
				pt = &provider.BandwidthPoint{
					Timestamp: time.Unix(ts, 0).UTC(),
					Source:    monitorSourceLabel,
				}
				byTS[ts] = pt
			}
			if isOutbound {
				pt.TxBps = bps
			} else {
				pt.RxBps = bps
			}
		}
	}
	return nil
}

type responseEnvelope struct {
	Response json.RawMessage `json:"Response"`
}

type responseErrorProbe struct {
	Error *struct {
		Code    string `json:"Code"`
		Message string `json:"Message"`
	} `json:"Error"`
	RequestId string `json:"RequestId"`
}

func (a *Adapter) callAPI(
	ctx context.Context,
	secretID, secretKey, service, action, region string,
	reqBody any,
	respOut any,
) error {
	spec, ok := allowedReadOnlyActions[service+":"+action]
	if !ok {
		return fmt.Errorf("tencent: action %s:%s is not in read-only allowlist", service, action)
	}

	endpoint := spec.defaultEndpoint
	if a.endpoints != nil {
		if custom := strings.TrimSpace(a.endpoints[service]); custom != "" {
			endpoint = custom
		}
	}

	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return fmt.Errorf("tencent: invalid endpoint for service %s", service)
	}

	var payload []byte
	if reqBody == nil {
		payload = []byte("{}")
	} else {
		payload, err = json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("tencent: marshal request for %s:%s: %s", service, action, sanitizeSecrets(err.Error(), secretID, secretKey))
		}
	}

	headers := SignTC3(secretID, secretKey, service, u.Host, action, spec.version, region, payload, a.now().UTC())

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("tencent: build request for %s:%s: %s", service, action, sanitizeSecrets(err.Error(), secretID, secretKey))
	}
	req.Host = u.Host
	for k, vals := range headers {
		if strings.EqualFold(k, "Host") {
			continue
		}
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("tencent: request %s:%s failed: %s", service, action, sanitizeSecrets(err.Error(), secretID, secretKey))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return fmt.Errorf("tencent: read response for %s:%s: %s", service, action, sanitizeSecrets(err.Error(), secretID, secretKey))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("tencent: %s:%s returned HTTP %d", service, action, resp.StatusCode)
	}

	var env responseEnvelope
	if err := json.Unmarshal(body, &env); err != nil || len(env.Response) == 0 {
		return fmt.Errorf("tencent: invalid JSON envelope from %s:%s", service, action)
	}

	var probe responseErrorProbe
	if err := json.Unmarshal(env.Response, &probe); err != nil {
		return fmt.Errorf("tencent: malformed Response object from %s:%s", service, action)
	}
	if probe.Error != nil && probe.Error.Code != "" {
		return &APIError{
			Service:   service,
			Action:    action,
			Code:      probe.Error.Code,
			Message:   sanitizeSecrets(probe.Error.Message, secretID, secretKey),
			RequestID: probe.RequestId,
		}
	}

	if respOut != nil {
		if err := json.Unmarshal(env.Response, respOut); err != nil {
			return fmt.Errorf("tencent: decode response for %s:%s: %w", service, action, err)
		}
	}
	return nil
}

func parseCredentials(creds provider.RawCredentials) (secretID, secretKey string, err error) {
	secretID = strings.TrimSpace(creds["secret_id"])
	if secretID == "" {
		secretID = strings.TrimSpace(creds["SecretId"])
	}
	secretKey = strings.TrimSpace(creds["secret_key"])
	if secretKey == "" {
		secretKey = strings.TrimSpace(creds["SecretKey"])
	}
	if secretID == "" || secretKey == "" {
		return "", "", errors.New("tencent: secret_id and secret_key are required")
	}
	return secretID, secretKey, nil
}

func normalizeRegions(regions []string) []string {
	seen := make(map[string]struct{}, len(regions))
	out := make([]string, 0, len(regions))
	for _, r := range regions {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if _, dup := seen[r]; dup {
			continue
		}
		seen[r] = struct{}{}
		out = append(out, r)
	}
	return out
}

func parseTencentTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02 15:04:05", s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func isUnauthorizedError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return strings.HasPrefix(apiErr.Code, "UnauthorizedOperation") ||
		strings.Contains(apiErr.Code, "UnauthorizedOperation")
}

func isInvalidCredentialsError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if isUnauthorizedError(err) {
		return false
	}
	return strings.HasPrefix(apiErr.Code, "AuthFailure.") || apiErr.Code == "AuthFailure"
}

func sanitizeSecrets(msg string, secrets ...string) string {
	out := msg
	for _, s := range secrets {
		if s == "" {
			continue
		}
		out = strings.ReplaceAll(out, s, "[REDACTED]")
	}
	return out
}
