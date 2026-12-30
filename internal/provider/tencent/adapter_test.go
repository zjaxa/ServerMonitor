package tencent_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/provider"
	"github.com/jay/servermonitor/internal/provider/tencent"
)

func hmacSHA256Hex(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestSignTC3_MatchesOfficialSignatureAlgorithm(t *testing.T) {
	// Official Tencent Cloud TC3-HMAC-SHA256 algorithm vector (timestamp 1551113065 -> 2019-02-25 UTC).
	// Pass a UTC+8 timestamp representing the same instant (2019-02-26 00:44:25+08:00) to also verify UTC date conversion.
	ts := time.Unix(1551113065, 0).In(time.FixedZone("Asia/Shanghai", 8*3600))
	secretID := "AKIDTestSecretId123456"
	secretKey := "TestSecretKey987654321"
	service := "cvm"
	host := "cvm.tencentcloudapi.com"
	action := "DescribeInstances"
	version := "2017-03-12"
	region := "ap-guangzhou"
	payload := []byte(`{"Limit":1,"Offset":0}`)

	hdr := tencent.SignTC3(secretID, secretKey, service, host, action, version, region, payload, ts)

	if got := hdr.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, want %q", got, "application/json; charset=utf-8")
	}
	if got := hdr.Get("Host"); got != host {
		t.Errorf("Host = %q, want %q", got, host)
	}
	if got := hdr.Get("X-TC-Action"); got != action {
		t.Errorf("X-TC-Action = %q, want %q", got, action)
	}
	if got := hdr.Get("X-TC-Version"); got != version {
		t.Errorf("X-TC-Version = %q, want %q", got, version)
	}
	if got := hdr.Get("X-TC-Timestamp"); got != "1551113065" {
		t.Errorf("X-TC-Timestamp = %q, want %q", got, "1551113065")
	}
	if got := hdr.Get("X-TC-Region"); got != region {
		t.Errorf("X-TC-Region = %q, want %q", got, region)
	}

	// Independently verified exact TC3-HMAC-SHA256 Authorization vector.
	const wantExactAuth = "TC3-HMAC-SHA256 Credential=AKIDTestSecretId123456/2019-02-25/cvm/tc3_request, SignedHeaders=content-type;host;x-tc-action, Signature=345a9ea648dc0b316e328ba0a70bba5b97b0e8905550c78317e814a8d5c1096c"

	// Also cross-check step-by-step construction.
	canonicalHeaders := "content-type:application/json; charset=utf-8\nhost:cvm.tencentcloudapi.com\nx-tc-action:describeinstances\n"
	signedHeaders := "content-type;host;x-tc-action"
	canonicalRequest := "POST\n/\n\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + sha256Hex(payload)
	credentialScope := "2019-02-25/cvm/tc3_request"
	stringToSign := "TC3-HMAC-SHA256\n1551113065\n" + credentialScope + "\n" + sha256Hex([]byte(canonicalRequest))
	secretDate := hmacSHA256Hex([]byte("TC3"+secretKey), "2019-02-25")
	secretService := hmacSHA256Hex(secretDate, service)
	secretSigning := hmacSHA256Hex(secretService, "tc3_request")
	wantSig := hex.EncodeToString(hmacSHA256Hex(secretSigning, stringToSign))
	wantAuth := "TC3-HMAC-SHA256 Credential=" + secretID + "/" + credentialScope + ", SignedHeaders=" + signedHeaders + ", Signature=" + wantSig

	if wantAuth != wantExactAuth {
		t.Fatalf("internal vector mismatch: %s != %s", wantAuth, wantExactAuth)
	}
	if got := hdr.Get("Authorization"); got != wantExactAuth {
		t.Fatalf("Authorization mismatch:\n got: %s\nwant: %s", got, wantExactAuth)
	}

	// Determinism check: identical inputs produce identical Authorization header.
	hdr2 := tencent.SignTC3(secretID, secretKey, service, host, action, version, region, payload, ts.UTC())
	if hdr2.Get("Authorization") != wantAuth {
		t.Fatalf("SignTC3 is not deterministic across timezone representations")
	}
}

func TestReadOnlyCAMPolicyJSON(t *testing.T) {
	raw := tencent.ReadOnlyCAMPolicyJSON()
	var policy struct {
		Version   string `json:"version"`
		Statement []struct {
			Effect   string   `json:"effect"`
			Action   []string `json:"action"`
			Resource []string `json:"resource"`
		} `json:"statement"`
	}
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		t.Fatalf("ReadOnlyCAMPolicyJSON() invalid JSON: %v\nraw=%s", err, raw)
	}
	if policy.Version != "2.0" {
		t.Fatalf("policy.version = %q, want 2.0", policy.Version)
	}
	if len(policy.Statement) != 1 || policy.Statement[0].Effect != "allow" {
		t.Fatalf("unexpected statement: %+v", policy.Statement)
	}
	wantActions := []string{
		"lighthouse:DescribeInstances",
		"lighthouse:DescribeInstancesTrafficPackages",
		"cvm:DescribeInstances",
		"monitor:GetMonitorData",
	}
	if !reflect.DeepEqual(policy.Statement[0].Action, wantActions) {
		t.Fatalf("actions = %v, want %v", policy.Statement[0].Action, wantActions)
	}
}

func TestAdapterMetadataAndCapabilities(t *testing.T) {
	adapter := tencent.NewAdapter(nil)
	if got := adapter.Type(); got != "tencent_cloud" {
		t.Fatalf("Type() = %q, want tencent_cloud", got)
	}
	caps := adapter.Capabilities()
	if !caps.SupportsDiscovery || !caps.SupportsQuota || !caps.SupportsBandwidthSeries {
		t.Fatalf("Capabilities() = %+v, want all true", caps)
	}
}

func TestDiscoverResources_CombinesLighthouseAndCVMAcrossRegions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "TC3-HMAC-SHA256 ") {
			t.Errorf("missing TC3 Authorization header: %q", r.Header.Get("Authorization"))
		}
		action := r.Header.Get("X-TC-Action")
		version := r.Header.Get("X-TC-Version")
		region := r.Header.Get("X-TC-Region")

		w.Header().Set("Content-Type", "application/json")
		switch {
		case action == "DescribeInstances" && version == "2020-03-24" && region == "ap-shanghai":
			_, _ = io.WriteString(w, `{
				"Response": {
					"TotalCount": 1,
					"InstanceSet": [{
						"InstanceId": "lhins-sh01",
						"InstanceName": "tx-sh-01",
						"PublicAddresses": ["124.222.1.10"],
						"InternetAccessible": {
							"InternetChargeType": "TRAFFIC_PACKAGE",
							"InternetMaxBandwidthOut": 5
						}
					}],
					"RequestId": "req-lh-sh"
				}
			}`)
		case action == "DescribeInstances" && version == "2020-03-24" && region == "ap-guangzhou":
			_, _ = io.WriteString(w, `{"Response": {"TotalCount": 0, "InstanceSet": [], "RequestId": "req-lh-gz"}}`)
		case action == "DescribeInstances" && version == "2017-03-12" && region == "ap-shanghai":
			_, _ = io.WriteString(w, `{
				"Response": {
					"TotalCount": 1,
					"InstanceSet": [{
						"InstanceId": "ins-sh01",
						"InstanceName": "cvm-sh-01",
						"PublicIpAddresses": ["119.29.2.20"],
						"InternetAccessible": {
							"InternetChargeType": "TRAFFIC_POSTPAID_BY_HOUR",
							"InternetMaxBandwidthOut": 100
						}
					}],
					"RequestId": "req-cvm-sh"
				}
			}`)
		case action == "DescribeInstances" && version == "2017-03-12" && region == "ap-guangzhou":
			_, _ = io.WriteString(w, `{
				"Response": {
					"TotalCount": 1,
					"InstanceSet": [{
						"InstanceId": "ins-gz01",
						"InstanceName": "cvm-gz-01",
						"PublicIpAddresses": ["119.29.3.30"],
						"InternetAccessible": {
							"InternetChargeType": "BANDWIDTH_PREPAID",
							"InternetMaxBandwidthOut": 10
						}
					}],
					"RequestId": "req-cvm-gz"
				}
			}`)
		default:
			t.Errorf("unexpected request action=%q version=%q region=%q", action, version, region)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{
		"lighthouse": srv.URL,
		"cvm":        srv.URL,
		"monitor":    srv.URL,
	})

	creds := provider.RawCredentials{
		"secret_id":  "AKID-TEST",
		"secret_key": "SECRET-KEY-TEST",
	}
	cfg := provider.AccountConfig{
		Regions: []string{"ap-shanghai", "ap-guangzhou"},
	}

	resources, err := adapter.DiscoverResources(context.Background(), creds, cfg)
	if err != nil {
		t.Fatalf("DiscoverResources() unexpected error: %v", err)
	}

	want := []provider.DiscoveredResource{
		{
			ResourceType:     provider.ResourceTypeLighthouse,
			ExternalID:       "lhins-sh01",
			Name:             "tx-sh-01",
			Region:           "ap-shanghai",
			PublicIP:         "124.222.1.10",
			BillingMode:      "TRAFFIC_PACKAGE",
			MaxBandwidthMbps: 5,
		},
		{
			ResourceType:     provider.ResourceTypeCVM,
			ExternalID:       "ins-sh01",
			Name:             "cvm-sh-01",
			Region:           "ap-shanghai",
			PublicIP:         "119.29.2.20",
			BillingMode:      "TRAFFIC_POSTPAID_BY_HOUR",
			MaxBandwidthMbps: 100,
		},
		{
			ResourceType:     provider.ResourceTypeCVM,
			ExternalID:       "ins-gz01",
			Name:             "cvm-gz-01",
			Region:           "ap-guangzhou",
			PublicIP:         "119.29.3.30",
			BillingMode:      "BANDWIDTH_PREPAID",
			MaxBandwidthMbps: 10,
		},
	}

	if !reflect.DeepEqual(resources, want) {
		t.Fatalf("DiscoverResources() mismatch:\n got: %+v\nwant: %+v", resources, want)
	}
}

func TestDiscoverResources_PaginationAndPartialServiceError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ver := r.Header.Get("X-TC-Version")
		var req struct {
			Offset int `json:"Offset"`
			Limit  int `json:"Limit"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")

		if ver == "2020-03-24" {
			// Paginated Lighthouse across 2 pages.
			if req.Offset == 0 {
				_, _ = io.WriteString(w, `{"Response":{"TotalCount":2,"InstanceSet":[{"InstanceId":"lhins-1","InstanceName":"lh-1","PublicAddresses":["1.1.1.1"]}],"RequestId":"p1"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"Response":{"TotalCount":2,"InstanceSet":[{"InstanceId":"lhins-2","InstanceName":"lh-2","PublicAddresses":["2.2.2.2"]}],"RequestId":"p2"}}`)
			return
		}
		// CVM returns non-fatal region unsupported while Lighthouse succeeded.
		_, _ = io.WriteString(w, `{"Response":{"Error":{"Code":"InvalidParameterValue.RegionNotSupported","Message":"Region not supported"},"RequestId":"cvm-err"}}`)
	}))
	defer srv.Close()

	adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{
		"lighthouse": srv.URL,
		"cvm":        srv.URL,
	})
	resources, err := adapter.DiscoverResources(
		context.Background(),
		provider.RawCredentials{"secret_id": "AKID", "secret_key": "SKEY"},
		provider.AccountConfig{Regions: []string{"ap-singapore"}},
	)
	if err != nil {
		t.Fatalf("DiscoverResources() unexpected error: %v", err)
	}
	if len(resources) != 2 || resources[0].ExternalID != "lhins-1" || resources[1].ExternalID != "lhins-2" {
		t.Fatalf("resources = %+v, want [lhins-1, lhins-2]", resources)
	}
}

func TestFetchQuota_LighthouseTrafficPackage(t *testing.T) {
	cases := []struct {
		name           string
		activeStatus   string
		expectedUsed   int64
		expectedTotal  int64
		expectedRemain int64
		expectedEnd    string
	}{
		{
			name:           "selects IN_USE traffic package",
			activeStatus:   "IN_USE",
			expectedUsed:   225485783040,
			expectedTotal:  1073741824000,
			expectedRemain: 848256040960,
			expectedEnd:    "2027-01-01T00:00:00Z",
		},
		{
			name:           "selects NETWORK_NORMAL traffic package",
			activeStatus:   "NETWORK_NORMAL",
			expectedUsed:   536870912000,
			expectedTotal:  1073741824000,
			expectedRemain: 536870912000,
			expectedEnd:    "2027-02-01T00:00:00Z",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotAction, gotVersion, gotRegion string
			var gotReq struct {
				InstanceIds []string `json:"InstanceIds"`
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAction = r.Header.Get("X-TC-Action")
				gotVersion = r.Header.Get("X-TC-Version")
				gotRegion = r.Header.Get("X-TC-Region")
				body, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(body, &gotReq)

				resp := map[string]any{
					"Response": map[string]any{
						"TotalCount": 1,
						"InstanceTrafficPackageSet": []map[string]any{
							{
								"InstanceId": "lhins-sh01",
								"TrafficPackageSet": []map[string]any{
									{
										"TrafficPackageId":        "lhtp-old",
										"TrafficUsed":             999,
										"TrafficPackageTotal":     1000,
										"TrafficPackageRemaining": 1,
										"StartTime":               "2026-11-01T00:00:00Z",
										"EndTime":                 "2026-12-01T00:00:00Z",
										"Status":                  "EXPIRED",
									},
									{
										"TrafficPackageId":        "lhtp-active",
										"TrafficUsed":             tc.expectedUsed,
										"TrafficPackageTotal":     tc.expectedTotal,
										"TrafficPackageRemaining": tc.expectedRemain,
										"StartTime":               "2026-12-01T00:00:00Z",
										"EndTime":                 tc.expectedEnd,
										"Status":                  tc.activeStatus,
									},
								},
							},
						},
						"RequestId": "req-quota-1",
					},
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer srv.Close()

			adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{
				"lighthouse": srv.URL,
			})
			creds := provider.RawCredentials{"secret_id": "AKID", "secret_key": "SKEY"}
			binding := provider.BindingConfig{
				ResourceType: provider.ResourceTypeLighthouse,
				ExternalID:   "lhins-sh01",
				Region:       "ap-shanghai",
			}

			snap, err := adapter.FetchQuota(context.Background(), creds, binding)
			if err != nil {
				t.Fatalf("FetchQuota() unexpected error: %v", err)
			}
			if snap == nil {
				t.Fatalf("FetchQuota() returned nil snapshot")
			}

			if gotAction != "DescribeInstancesTrafficPackages" || gotVersion != "2020-03-24" || gotRegion != "ap-shanghai" {
				t.Errorf("headers mismatch: action=%q version=%q region=%q", gotAction, gotVersion, gotRegion)
			}
			if !reflect.DeepEqual(gotReq.InstanceIds, []string{"lhins-sh01"}) {
				t.Errorf("request InstanceIds = %v, want [lhins-sh01]", gotReq.InstanceIds)
			}
			if snap.TotalBytes != tc.expectedTotal || snap.UsedBytes != tc.expectedUsed || snap.FreeBytes != tc.expectedRemain {
				t.Errorf("bytes mismatch: total=%d used=%d free=%d", snap.TotalBytes, snap.UsedBytes, snap.FreeBytes)
			}
			wantPct := float64(tc.expectedUsed) / float64(tc.expectedTotal) * 100
			if math.Abs(snap.UsedPct-wantPct) > 0.0001 {
				t.Errorf("UsedPct = %f, want %f", snap.UsedPct, wantPct)
			}
			if snap.BillingDirection != "outbound" {
				t.Errorf("BillingDirection = %q, want outbound", snap.BillingDirection)
			}
			if snap.CycleStart == nil || snap.CycleStart.UTC().Format(time.RFC3339) != "2026-12-01T00:00:00Z" {
				t.Errorf("CycleStart = %v, want 2026-12-01T00:00:00Z", snap.CycleStart)
			}
			if snap.CycleEnd == nil || snap.CycleEnd.UTC().Format(time.RFC3339) != tc.expectedEnd {
				t.Errorf("CycleEnd = %v, want %s", snap.CycleEnd, tc.expectedEnd)
			}
			wantKey := "lh-lhins-sh01-" + tc.expectedEnd
			if snap.CycleKey != wantKey {
				t.Errorf("CycleKey = %q, want %q", snap.CycleKey, wantKey)
			}
		})
	}
}

func TestFetchQuota_CVMReturnsNilQuotaWithoutFabrication(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{
		"lighthouse": srv.URL,
		"cvm":        srv.URL,
		"monitor":    srv.URL,
	})
	creds := provider.RawCredentials{"secret_id": "AKID", "secret_key": "SKEY"}
	binding := provider.BindingConfig{
		ResourceType: provider.ResourceTypeCVM,
		ExternalID:   "ins-gz01",
		Region:       "ap-guangzhou",
		BillingMode:  "TRAFFIC_POSTPAID_BY_HOUR",
	}

	snap, err := adapter.FetchQuota(context.Background(), creds, binding)
	if err != nil {
		t.Fatalf("FetchQuota(CVM) unexpected error: %v", err)
	}
	if snap != nil {
		t.Fatalf("FetchQuota(CVM) returned non-nil snapshot %+v, want nil (no fabricated quota)", snap)
	}
	if hits.Load() != 0 {
		t.Fatalf("FetchQuota(CVM) made %d HTTP calls, want 0", hits.Load())
	}
}

func TestFetchBandwidthSeries_LighthouseAndCVM(t *testing.T) {
	const (
		secretID  = "AKID-SENSITIVE-111"
		secretKey = "SECRET-KEY-SENSITIVE-999"
	)

	t.Run("Lighthouse QCE/LIGHTHOUSE MBytes/s to bps (*8_000_000) with Period=60", func(t *testing.T) {
		var seenMetrics []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-TC-Action") != "GetMonitorData" || r.Header.Get("X-TC-Version") != "2018-07-24" {
				t.Errorf("unexpected headers: action=%q version=%q", r.Header.Get("X-TC-Action"), r.Header.Get("X-TC-Version"))
			}
			var req struct {
				Namespace  string `json:"Namespace"`
				MetricName string `json:"MetricName"`
				Period     int    `json:"Period"`
				Instances  []struct {
					Dimensions []struct {
						Name  string `json:"Name"`
						Value string `json:"Value"`
					} `json:"Dimensions"`
				} `json:"Instances"`
			}
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("invalid json: %v", err)
			}
			if req.Namespace != "QCE/LIGHTHOUSE" {
				t.Errorf("Namespace = %q, want QCE/LIGHTHOUSE", req.Namespace)
			}
			if req.Period != 60 {
				t.Errorf("Period = %d, want 60 for <=24h span", req.Period)
			}
			if len(req.Instances) != 1 || len(req.Instances[0].Dimensions) != 1 ||
				req.Instances[0].Dimensions[0].Name != "InstanceId" || req.Instances[0].Dimensions[0].Value != "lhins-sh01" {
				t.Errorf("unexpected Instances dimensions: %+v", req.Instances)
			}
			seenMetrics = append(seenMetrics, req.MetricName)

			w.Header().Set("Content-Type", "application/json")
			switch req.MetricName {
			case "LighthouseOuttraffic":
				_, _ = io.WriteString(w, `{"Response":{"Period":60,"MetricName":"LighthouseOuttraffic","DataPoints":[{"Timestamps":[1735516800,1735516860],"Values":[1.5,2.0]}],"RequestId":"r1"}}`)
			case "LighthouseIntraffic":
				_, _ = io.WriteString(w, `{"Response":{"Period":60,"MetricName":"LighthouseIntraffic","DataPoints":[{"Timestamps":[1735516800,1735516860],"Values":[0.5,1.0]}],"RequestId":"r2"}}`)
			default:
				t.Errorf("unexpected MetricName: %q", req.MetricName)
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{"monitor": srv.URL})
		from := time.Unix(1735516800, 0).UTC()
		to := from.Add(2 * time.Hour)

		pts, err := adapter.FetchBandwidthSeries(
			context.Background(),
			provider.RawCredentials{"secret_id": secretID, "secret_key": secretKey},
			provider.BindingConfig{
				ResourceType: provider.ResourceTypeLighthouse,
				ExternalID:   "lhins-sh01",
				Region:       "ap-shanghai",
			},
			from, to,
		)
		if err != nil {
			t.Fatalf("FetchBandwidthSeries(Lighthouse) unexpected error: %v", err)
		}
		if len(seenMetrics) != 2 {
			t.Fatalf("seenMetrics = %v, want 2 metrics", seenMetrics)
		}
		if len(pts) != 2 {
			t.Fatalf("len(pts) = %d, want 2", len(pts))
		}
		if pts[0].Timestamp.Unix() != 1735516800 || pts[0].TxBps != 12_000_000 || pts[0].RxBps != 4_000_000 || pts[0].Source != "tc_monitor" {
			t.Errorf("pts[0] = %+v, want ts=1735516800 tx=12000000 rx=4000000 source=tc_monitor", pts[0])
		}
		if pts[1].Timestamp.Unix() != 1735516860 || pts[1].TxBps != 16_000_000 || pts[1].RxBps != 8_000_000 || pts[1].Source != "tc_monitor" {
			t.Errorf("pts[1] = %+v, want ts=1735516860 tx=16000000 rx=8000000 source=tc_monitor", pts[1])
		}
	})

	t.Run("CVM QCE/CVM Mbps to bps (*1_000_000) with Period=300 for >24h", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Namespace  string `json:"Namespace"`
				MetricName string `json:"MetricName"`
				Period     int    `json:"Period"`
			}
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &req)
			if req.Namespace != "QCE/CVM" {
				t.Errorf("Namespace = %q, want QCE/CVM", req.Namespace)
			}
			if req.Period != 300 {
				t.Errorf("Period = %d, want 300 for >24h span", req.Period)
			}

			w.Header().Set("Content-Type", "application/json")
			switch req.MetricName {
			case "WanOuttraffic":
				_, _ = io.WriteString(w, `{"Response":{"Period":300,"MetricName":"WanOuttraffic","DataPoints":[{"Timestamps":[1735516800,1735517100],"Values":[12.5,5.0]}],"RequestId":"r3"}}`)
			case "WanIntraffic":
				_, _ = io.WriteString(w, `{"Response":{"Period":300,"MetricName":"WanIntraffic","DataPoints":[{"Timestamps":[1735516800,1735517100],"Values":[3.2,1.0]}],"RequestId":"r4"}}`)
			default:
				t.Errorf("unexpected MetricName: %q", req.MetricName)
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{"monitor": srv.URL})
		from := time.Unix(1735516800, 0).UTC()
		to := from.Add(48 * time.Hour)

		pts, err := adapter.FetchBandwidthSeries(
			context.Background(),
			provider.RawCredentials{"secret_id": secretID, "secret_key": secretKey},
			provider.BindingConfig{
				ResourceType: provider.ResourceTypeCVM,
				ExternalID:   "ins-gz01",
				Region:       "ap-guangzhou",
			},
			from, to,
		)
		if err != nil {
			t.Fatalf("FetchBandwidthSeries(CVM) unexpected error: %v", err)
		}
		if len(pts) != 2 {
			t.Fatalf("len(pts) = %d, want 2", len(pts))
		}
		if pts[0].Timestamp.Unix() != 1735516800 || pts[0].TxBps != 12_500_000 || pts[0].RxBps != 3_200_000 || pts[0].Source != "tc_monitor" {
			t.Errorf("pts[0] = %+v, want ts=1735516800 tx=12500000 rx=3200000 source=tc_monitor", pts[0])
		}
		if pts[1].Timestamp.Unix() != 1735517100 || pts[1].TxBps != 5_000_000 || pts[1].RxBps != 1_000_000 || pts[1].Source != "tc_monitor" {
			t.Errorf("pts[1] = %+v, want ts=1735517100 tx=5000000 rx=1000000 source=tc_monitor", pts[1])
		}
	})

	t.Run("API error never leaks SecretKey or SecretId", func(t *testing.T) {
		var hits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Response":{"Error":{"Code":"AuthFailure.SignatureFailure","Message":"Signature invalid for key `+secretKey+` and id `+secretID+`"},"RequestId":"req-err"}}`)
		}))
		defer srv.Close()

		adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{"monitor": srv.URL})
		from := time.Unix(1735516800, 0).UTC()
		to := from.Add(time.Hour)

		pts, err := adapter.FetchBandwidthSeries(
			context.Background(),
			provider.RawCredentials{"secret_id": secretID, "secret_key": secretKey},
			provider.BindingConfig{
				ResourceType: provider.ResourceTypeCVM,
				ExternalID:   "ins-gz01",
				Region:       "ap-guangzhou",
			},
			from, to,
		)
		if hits != 1 {
			t.Fatalf("hits = %d, want 1", hits)
		}
		if err == nil {
			t.Fatalf("expected error, got nil (pts=%v)", pts)
		}
		if !strings.Contains(err.Error(), "AuthFailure.SignatureFailure") {
			t.Fatalf("error = %q, want AuthFailure.SignatureFailure", err.Error())
		}
		if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), secretID) {
			t.Fatalf("error leaked credentials: %q", err.Error())
		}
	})

	t.Run("7-day backfill chunks into multiple windows and merges sorted points", func(t *testing.T) {
		var outCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				MetricName string `json:"MetricName"`
				Period     int    `json:"Period"`
				StartTime  string `json:"StartTime"`
			}
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &req)
			if req.Period != 300 {
				t.Errorf("Period = %d, want 300", req.Period)
			}
			w.Header().Set("Content-Type", "application/json")
			if req.MetricName == "WanOuttraffic" {
				call := outCalls.Add(1)
				if call == 1 {
					_, _ = io.WriteString(w, `{"Response":{"DataPoints":[{"Timestamps":[1735517100,1735516800],"Values":[2.0,1.0]}]}}`)
					return
				}
				_, _ = io.WriteString(w, `{"Response":{"DataPoints":[{"Timestamps":[1736035200],"Values":[3.0]}]}}`)
				return
			}
			_, _ = io.WriteString(w, `{"Response":{"DataPoints":[{"Timestamps":[1735516800],"Values":[0.5]}]}}`)
		}))
		defer srv.Close()

		adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{"monitor": srv.URL})
		from := time.Unix(1735516800, 0).UTC()
		to := from.Add(7 * 24 * time.Hour)

		pts, err := adapter.FetchBandwidthSeries(
			context.Background(),
			provider.RawCredentials{"secret_id": secretID, "secret_key": secretKey},
			provider.BindingConfig{
				ResourceType: provider.ResourceTypeCVM,
				ExternalID:   "ins-gz01",
				Region:       "ap-guangzhou",
			},
			from, to,
		)
		if err != nil {
			t.Fatalf("FetchBandwidthSeries(7d) unexpected error: %v", err)
		}
		if outCalls.Load() != 2 {
			t.Fatalf("expected 2 chunk calls for 7-day span, got %d", outCalls.Load())
		}
		if len(pts) != 3 {
			t.Fatalf("len(pts) = %d, want 3", len(pts))
		}
		if pts[0].Timestamp.Unix() != 1735516800 || pts[1].Timestamp.Unix() != 1735517100 || pts[2].Timestamp.Unix() != 1736035200 {
			t.Fatalf("points not sorted ascending: %+v", pts)
		}
		if pts[0].TxBps != 1_000_000 || pts[0].RxBps != 500_000 || pts[2].TxBps != 3_000_000 || pts[2].RxBps != 0 {
			t.Fatalf("unexpected merged values: %+v", pts)
		}
	})
}

func TestValidateCredentials_SuccessFallbackAndFailure(t *testing.T) {
	t.Run("succeeds via lighthouse DescribeInstances", func(t *testing.T) {
		var hits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Response":{"TotalCount":0,"InstanceSet":[],"RequestId":"req-ok"}}`)
		}))
		defer srv.Close()

		adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{"lighthouse": srv.URL, "cvm": srv.URL})
		err := adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"secret_id": "AKID", "secret_key": "SKEY"},
			provider.AccountConfig{Regions: []string{"ap-shanghai"}},
		)
		if err != nil {
			t.Fatalf("ValidateCredentials() unexpected error: %v", err)
		}
		if hits != 1 {
			t.Fatalf("hits = %d, want 1", hits)
		}
	})

	t.Run("falls back to CVM when Lighthouse unauthorized", func(t *testing.T) {
		var calls []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ver := r.Header.Get("X-TC-Version")
			calls = append(calls, ver)
			w.Header().Set("Content-Type", "application/json")
			if ver == "2020-03-24" {
				_, _ = io.WriteString(w, `{"Response":{"Error":{"Code":"AuthFailure.UnauthorizedOperation","Message":"Not authorized for lighthouse"},"RequestId":"req-unauth"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"Response":{"TotalCount":0,"InstanceSet":[],"RequestId":"req-cvm-ok"}}`)
		}))
		defer srv.Close()

		adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{"lighthouse": srv.URL, "cvm": srv.URL})
		err := adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"secret_id": "AKID", "secret_key": "SKEY"},
			provider.AccountConfig{},
		)
		if err != nil {
			t.Fatalf("ValidateCredentials() unexpected error: %v", err)
		}
		if !reflect.DeepEqual(calls, []string{"2020-03-24", "2017-03-12"}) {
			t.Fatalf("calls = %v, want [2020-03-24 2017-03-12]", calls)
		}
	})

	t.Run("fails immediately on invalid secret without leaking secret", func(t *testing.T) {
		const secretKey = "DO-NOT-LEAK-THIS-SECRET"
		var hits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Response":{"Error":{"Code":"AuthFailure.SecretIdNotFound","Message":"bad creds `+secretKey+`"},"RequestId":"req-bad"}}`)
		}))
		defer srv.Close()

		adapter := tencent.NewAdapter(srv.Client()).WithEndpoints(map[string]string{"lighthouse": srv.URL, "cvm": srv.URL})
		err := adapter.ValidateCredentials(
			context.Background(),
			provider.RawCredentials{"secret_id": "BAD-ID", "secret_key": secretKey},
			provider.AccountConfig{Regions: []string{"ap-guangzhou"}},
		)
		if hits != 1 {
			t.Fatalf("hits = %d, want 1 (should fail fast without fallback)", hits)
		}
		if err == nil || !strings.Contains(err.Error(), "AuthFailure.SecretIdNotFound") {
			t.Fatalf("err = %v, want AuthFailure.SecretIdNotFound", err)
		}
		if strings.Contains(err.Error(), secretKey) {
			t.Fatalf("err leaked secret key: %q", err.Error())
		}
	})
}
