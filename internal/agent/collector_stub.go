//go:build !linux

package agent

import (
	"context"
	"runtime"
	"strings"
	"time"
)

// StubCollector provides a non-Linux fallback collector so the agent package
// and binary compile cleanly on macOS/Windows development machines.
type StubCollector struct {
	nicOverride string
	startedAt   time.Time
}

// NewSystemCollector returns a StubCollector on non-Linux platforms.
func NewSystemCollector(nicOverride string) Collector {
	return &StubCollector{
		nicOverride: strings.TrimSpace(nicOverride),
		startedAt:   time.Now().UTC(),
	}
}

// Collect returns a minimal synthetic payload on non-Linux systems.
func (c *StubCollector) Collect(ctx context.Context, includeMeta bool) (MetricPayload, error) {
	if err := ctx.Err(); err != nil {
		return MetricPayload{}, err
	}
	now := time.Now().UTC()
	nic := c.nicOverride
	if nic == "" {
		nic = "en0"
	}
	payload := MetricPayload{
		TS:        now.Unix(),
		UptimeSec: int64(now.Sub(c.startedAt).Seconds()),
	}
	if includeMeta {
		payload.Meta = &HostMeta{
			OS:       runtime.GOOS,
			Kernel:   runtime.GOOS,
			Arch:     runtime.GOARCH,
			CPUCores: runtime.NumCPU(),
			NIC:      nic,
		}
	}
	return payload, nil
}
