//go:build linux

package agent

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// LinuxCollector reads host telemetry directly from /proc and syscall.Statfs
// with zero external dependencies or CGO.
type LinuxCollector struct {
	mu          sync.Mutex
	nicOverride string

	hasPrev  bool
	prevCPU  CPUStat
	prevNet  NetDevStat
	prevTime time.Time
}

// NewSystemCollector returns a LinuxCollector reading /proc and statfs.
func NewSystemCollector(nicOverride string) Collector {
	return &LinuxCollector{
		nicOverride: strings.TrimSpace(nicOverride),
	}
}

// Collect gathers a single MetricPayload sample. The first call establishes
// baseline counters for CPU and NIC deltas; subsequent calls compute real rates.
func (c *LinuxCollector) Collect(ctx context.Context, includeMeta bool) (MetricPayload, error) {
	if err := ctx.Err(); err != nil {
		return MetricPayload{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now().UTC()

	statBytes, err := os.ReadFile("/proc/stat")
	if err != nil {
		return MetricPayload{}, fmt.Errorf("read /proc/stat: %w", err)
	}
	currCPU, err := ParseProcStat(string(statBytes))
	if err != nil {
		return MetricPayload{}, err
	}

	memBytes, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return MetricPayload{}, fmt.Errorf("read /proc/meminfo: %w", err)
	}
	memInfo, err := ParseProcMeminfo(string(memBytes))
	if err != nil {
		return MetricPayload{}, err
	}

	var load1 float64
	if loadBytes, err := os.ReadFile("/proc/loadavg"); err == nil {
		if v, err := ParseProcLoadavg(string(loadBytes)); err == nil {
			load1 = math.Round(v*100) / 100
		}
	}

	var uptimeSec int64
	if upBytes, err := os.ReadFile("/proc/uptime"); err == nil {
		if v, err := ParseProcUptime(string(upBytes)); err == nil {
			uptimeSec = v
		}
	}

	currNet, netErr := c.readNetDev()
	diskUsed, diskTotal := collectLinuxDiskUsage()

	var cpuPct float64
	var rxBps, txBps int64
	if c.hasPrev {
		cpuPct = math.Round(CalcCPUPercent(c.prevCPU, currCPU)*100) / 100
		elapsed := now.Sub(c.prevTime)
		if netErr == nil && c.prevNet.Name != "" && currNet.Name == c.prevNet.Name {
			rxBps = CalcNetRateBps(c.prevNet.RxBytes, currNet.RxBytes, elapsed)
			txBps = CalcNetRateBps(c.prevNet.TxBytes, currNet.TxBytes, elapsed)
		}
	}

	c.prevCPU = currCPU
	if netErr == nil {
		c.prevNet = currNet
	}
	c.prevTime = now
	c.hasPrev = true

	payload := MetricPayload{
		TS:             now.Unix(),
		CPUPct:         cpuPct,
		MemUsedBytes:   memInfo.UsedBytes,
		MemTotalBytes:  memInfo.TotalBytes,
		DiskUsedBytes:  diskUsed,
		DiskTotalBytes: diskTotal,
		Load1:          load1,
		RxBps:          rxBps,
		TxBps:          txBps,
		UptimeSec:      uptimeSec,
	}

	if includeMeta {
		payload.Meta = &HostMeta{
			OS:             readOSPrettyName(),
			Kernel:         readKernelRelease(),
			Arch:           runtime.GOARCH,
			CPUCores:       runtime.NumCPU(),
			MemTotalBytes:  memInfo.TotalBytes,
			DiskTotalBytes: diskTotal,
			NIC:            currNet.Name,
		}
	}

	return payload, nil
}

func (c *LinuxCollector) readNetDev() (NetDevStat, error) {
	netBytes, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return NetDevStat{}, fmt.Errorf("read /proc/net/dev: %w", err)
	}
	netContent := string(netBytes)

	if c.nicOverride != "" {
		return ParseProcNetDev(netContent, c.nicOverride)
	}

	// Prefer the default-route interface when available in /proc/net/dev.
	if routeBytes, err := os.ReadFile("/proc/net/route"); err == nil {
		if routeIface := ParseProcNetRoute(string(routeBytes)); routeIface != "" {
			if stat, err := ParseProcNetDev(netContent, routeIface); err == nil {
				return stat, nil
			}
		}
	}

	return ParseProcNetDev(netContent, "")
}

func collectLinuxDiskUsage() (usedBytes, totalBytes int64) {
	mountsBytes, err := os.ReadFile("/proc/mounts")
	var mounts []MountEntry
	if err == nil {
		mounts = ParseProcMounts(string(mountsBytes))
	}

	seenDevice := make(map[string]struct{})
	seenFsid := make(map[syscall.Fsid]struct{})
	var totalU, usedU uint64
	counted := 0

	// Process "/" first so bind-mounted aliases resolve cleanly to root.
	ordered := make([]MountEntry, 0, len(mounts))
	for _, m := range mounts {
		if m.MountPoint == "/" {
			ordered = append(ordered, m)
		}
	}
	for _, m := range mounts {
		if m.MountPoint != "/" {
			ordered = append(ordered, m)
		}
	}

	for _, m := range ordered {
		if !ShouldIncludeMount(m.FSType, m.MountPoint) {
			continue
		}
		if strings.HasPrefix(m.Device, "/") {
			if _, dup := seenDevice[m.Device]; dup {
				continue
			}
		}

		var st syscall.Statfs_t
		if err := syscall.Statfs(m.MountPoint, &st); err != nil {
			continue
		}
		if st.Bsize <= 0 || st.Blocks == 0 {
			continue
		}
		if _, dup := seenFsid[st.Fsid]; dup {
			continue
		}
		seenFsid[st.Fsid] = struct{}{}
		if strings.HasPrefix(m.Device, "/") {
			seenDevice[m.Device] = struct{}{}
		}

		bsize := uint64(st.Bsize)
		fsTotal := st.Blocks * bsize
		var fsUsed uint64
		if st.Blocks >= st.Bfree {
			fsUsed = (st.Blocks - st.Bfree) * bsize
		}
		totalU = saturatingAddUint64(totalU, fsTotal)
		usedU = saturatingAddUint64(usedU, fsUsed)
		counted++
	}

	if counted == 0 {
		var st syscall.Statfs_t
		if err := syscall.Statfs("/", &st); err == nil && st.Bsize > 0 && st.Blocks > 0 {
			bsize := uint64(st.Bsize)
			totalU = st.Blocks * bsize
			if st.Blocks >= st.Bfree {
				usedU = (st.Blocks - st.Bfree) * bsize
			}
		}
	}

	return clampUint64ToInt64(usedU), clampUint64ToInt64(totalU)
}

func readOSPrettyName() string {
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		if s := ParseOSRelease(string(data)); s != "" {
			return s
		}
	}
	return runtime.GOOS
}

func readKernelRelease() string {
	if data, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		return strings.TrimSpace(string(data))
	}
	return ""
}

func clampUint64ToInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}
