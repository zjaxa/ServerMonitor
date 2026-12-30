package provider_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/provider"
)

type stubAdapter struct {
	typ string
}

func (s stubAdapter) Type() string { return s.typ }
func (s stubAdapter) Capabilities() provider.ProviderCapabilities {
	return provider.ProviderCapabilities{}
}
func (s stubAdapter) ValidateCredentials(context.Context, provider.RawCredentials, provider.AccountConfig) error {
	return nil
}
func (s stubAdapter) DiscoverResources(context.Context, provider.RawCredentials, provider.AccountConfig) ([]provider.DiscoveredResource, error) {
	return nil, nil
}
func (s stubAdapter) FetchQuota(context.Context, provider.RawCredentials, provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
	return nil, nil
}
func (s stubAdapter) FetchBandwidthSeries(context.Context, provider.RawCredentials, provider.BindingConfig, time.Time, time.Time) ([]provider.BandwidthPoint, error) {
	return nil, nil
}

func TestRegistry_RegisterGetListAndConcurrency(t *testing.T) {
	reg := provider.NewRegistry()
	reg.Register(stubAdapter{typ: "tencent_cloud"})
	reg.Register(stubAdapter{typ: "racknerd_solusvm"})

	gotTypes := reg.ListTypes()
	wantTypes := []string{"racknerd_solusvm", "tencent_cloud"}
	if !reflect.DeepEqual(gotTypes, wantTypes) {
		t.Fatalf("ListTypes() = %v, want %v", gotTypes, wantTypes)
	}

	adapter, ok := reg.Get("racknerd_solusvm")
	if !ok || adapter == nil || adapter.Type() != "racknerd_solusvm" {
		t.Fatalf("Get(racknerd_solusvm) = (%v, %v), want valid adapter", adapter, ok)
	}

	if _, ok := reg.Get("unknown"); ok {
		t.Fatalf("Get(unknown) = true, want false")
	}

	// Verify concurrent reads/writes are race-free.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				reg.Register(stubAdapter{typ: fmt.Sprintf("extra_%d", idx)})
			} else {
				_ = reg.ListTypes()
				_, _ = reg.Get("racknerd_solusvm")
			}
		}(i)
	}
	wg.Wait()
}

func TestRawCredentials_RedactsOnFormat(t *testing.T) {
	creds := provider.RawCredentials{
		"key":        "SUPER-SECRET-KEY-123",
		"hash":       "SUPER-SECRET-HASH-456",
		"secret_key": "TENCENT-SECRET-789",
	}

	formatted := fmt.Sprintf("%v %#v", creds, creds)
	for _, secret := range []string{"SUPER-SECRET-KEY-123", "SUPER-SECRET-HASH-456", "TENCENT-SECRET-789"} {
		if strings.Contains(formatted, secret) {
			t.Fatalf("formatted RawCredentials leaked secret %q: %s", secret, formatted)
		}
	}
}
