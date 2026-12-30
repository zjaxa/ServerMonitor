package agent

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// CPUStat represents aggregate jiffies parsed from the "cpu " line of /proc/stat.
// Note: guest and guest_nice are intentionally omitted because Linux already
// accounts for them inside User and Nice respectively.
type CPUStat struct {
	User    uint64
	Nice    uint64
	System  uint64
	Idle    uint64
	Iowait  uint64
	IRQ     uint64
	SoftIRQ uint64
	Steal   uint64
}

// IdleTotal returns total idle jiffies (idle + iowait).
func (s CPUStat) IdleTotal() uint64 {
	return s.Idle + s.Iowait
}

// Total returns total aggregate CPU jiffies.
func (s CPUStat) Total() uint64 {
	return s.User + s.Nice + s.System + s.Idle + s.Iowait + s.IRQ + s.SoftIRQ + s.Steal
}

// MemInfo holds parsed memory statistics in bytes from /proc/meminfo.
type MemInfo struct {
	TotalBytes     int64
	UsedBytes      int64
	AvailableBytes int64
}

// NetDevStat holds raw byte counters for a single interface from /proc/net/dev.
type NetDevStat struct {
	Name    string
	RxBytes uint64
	TxBytes uint64
}

// MountEntry represents a parsed line from /proc/mounts.
type MountEntry struct {
	Device     string
	MountPoint string
	FSType     string
}

var virtualNICPrefixes = []string{
	"docker",
	"veth",
	"br-",
	"virbr",
	"cni",
	"flannel",
	"tailscale",
	"wg",
}

var excludedFSTypes = map[string]struct{}{
	"tmpfs":       {},
	"devtmpfs":    {},
	"overlay":     {},
	"squashfs":    {},
	"proc":        {},
	"sysfs":       {},
	"devpts":      {},
	"mqueue":      {},
	"hugetlbfs":   {},
	"pstore":      {},
	"securityfs":  {},
	"debugfs":     {},
	"tracefs":     {},
	"fusectl":     {},
	"autofs":      {},
	"nsfs":        {},
	"configfs":    {},
	"efivarfs":    {},
	"bpf":         {},
	"rpc_pipefs":  {},
	"binfmt_misc": {},
	"ramfs":       {},
	"selinuxfs":   {},
	"fuse.lxcfs":  {},
	"iso9660":     {},
}

var excludedMountPrefixes = []string{
	"/proc",
	"/sys",
	"/dev",
	"/run",
	"/snap",
	"/var/lib/docker",
	"/var/lib/containerd",
}

// ParseProcStat parses the aggregate "cpu " line from /proc/stat content.
func ParseProcStat(content string) (CPUStat, error) {
	for _, line := range strings.Split(content, "\n") {
		if !strings.HasPrefix(line, "cpu ") && !strings.HasPrefix(line, "cpu\t") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return CPUStat{}, fmt.Errorf("invalid /proc/stat cpu line: expected >=5 fields, got %d", len(fields))
		}
		parseAt := func(idx int) (uint64, error) {
			if idx >= len(fields) {
				return 0, nil
			}
			v, err := strconv.ParseUint(fields[idx], 10, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid /proc/stat field[%d] %q: %w", idx, fields[idx], err)
			}
			return v, nil
		}

		var stat CPUStat
		var err error
		if stat.User, err = parseAt(1); err != nil {
			return CPUStat{}, err
		}
		if stat.Nice, err = parseAt(2); err != nil {
			return CPUStat{}, err
		}
		if stat.System, err = parseAt(3); err != nil {
			return CPUStat{}, err
		}
		if stat.Idle, err = parseAt(4); err != nil {
			return CPUStat{}, err
		}
		if stat.Iowait, err = parseAt(5); err != nil {
			return CPUStat{}, err
		}
		if stat.IRQ, err = parseAt(6); err != nil {
			return CPUStat{}, err
		}
		if stat.SoftIRQ, err = parseAt(7); err != nil {
			return CPUStat{}, err
		}
		if stat.Steal, err = parseAt(8); err != nil {
			return CPUStat{}, err
		}
		return stat, nil
	}
	return CPUStat{}, errors.New("aggregate cpu line not found in /proc/stat")
}

// CalcCPUPercent computes aggregate CPU utilization percentage [0, 100] from
// two consecutive CPUStat snapshots.
func CalcCPUPercent(prev, curr CPUStat) float64 {
	prevTotal := prev.Total()
	currTotal := curr.Total()
	if currTotal <= prevTotal {
		return 0
	}
	totalDelta := currTotal - prevTotal

	var idleDelta uint64
	if curr.IdleTotal() >= prev.IdleTotal() {
		idleDelta = curr.IdleTotal() - prev.IdleTotal()
	}
	if idleDelta >= totalDelta {
		return 0
	}
	busyDelta := totalDelta - idleDelta
	pct := (float64(busyDelta) / float64(totalDelta)) * 100.0
	if pct < 0 || math.IsNaN(pct) || math.IsInf(pct, 0) {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

// ParseProcMeminfo parses /proc/meminfo and computes real memory usage using
// MemTotal - MemAvailable (falling back to MemFree + Buffers + Cached only if
// MemAvailable is absent).
func ParseProcMeminfo(content string) (MemInfo, error) {
	var (
		memTotalKB     int64
		memAvailableKB int64
		memFreeKB      int64
		buffersKB      int64
		cachedKB       int64
		hasTotal       bool
		hasAvailable   bool
	)

	for _, line := range strings.Split(content, "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		val, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || val < 0 {
			continue
		}
		switch key {
		case "MemTotal":
			memTotalKB = val
			hasTotal = true
		case "MemAvailable":
			memAvailableKB = val
			hasAvailable = true
		case "MemFree":
			memFreeKB = val
		case "Buffers":
			buffersKB = val
		case "Cached":
			cachedKB = val
		}
	}

	if !hasTotal || memTotalKB <= 0 {
		return MemInfo{}, errors.New("MemTotal not found in /proc/meminfo")
	}

	totalBytes := memTotalKB * 1024
	var availBytes int64
	if hasAvailable {
		availBytes = memAvailableKB * 1024
	} else {
		availBytes = (memFreeKB + buffersKB + cachedKB) * 1024
	}
	if availBytes < 0 {
		availBytes = 0
	}
	if availBytes > totalBytes {
		availBytes = totalBytes
	}

	return MemInfo{
		TotalBytes:     totalBytes,
		AvailableBytes: availBytes,
		UsedBytes:      totalBytes - availBytes,
	}, nil
}

// ParseProcLoadavg parses the 1-minute load average from /proc/loadavg.
func ParseProcLoadavg(content string) (float64, error) {
	fields := strings.Fields(content)
	if len(fields) == 0 {
		return 0, errors.New("empty /proc/loadavg")
	}
	load1, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(load1) || math.IsInf(load1, 0) || load1 < 0 {
		return 0, fmt.Errorf("invalid load1 value %q", fields[0])
	}
	return load1, nil
}

// ParseProcUptime parses host uptime in whole seconds from /proc/uptime.
func ParseProcUptime(content string) (int64, error) {
	fields := strings.Fields(content)
	if len(fields) == 0 {
		return 0, errors.New("empty /proc/uptime")
	}
	sec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 {
		return 0, fmt.Errorf("invalid uptime value %q", fields[0])
	}
	return int64(sec), nil
}

// IsVirtualNIC reports whether a Linux interface name belongs to loopback or a
// known container/VPN/virtual bridge prefix.
func IsVirtualNIC(name string) bool {
	n := strings.TrimSpace(name)
	if n == "" || n == "lo" {
		return true
	}
	for _, prefix := range virtualNICPrefixes {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// ParseProcNetDev parses /proc/net/dev and selects either the explicitly
// requested preferredNIC or the primary non-virtual interface (highest total
// rx+tx bytes, breaking ties by appearance order).
func ParseProcNetDev(content string, preferredNIC string) (NetDevStat, error) {
	preferredNIC = strings.TrimSpace(preferredNIC)
	var (
		selected    NetDevStat
		hasSelected bool
		bestTraffic uint64
	)

	for _, line := range strings.Split(content, "\n") {
		iface, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		iface = strings.TrimSpace(iface)
		if iface == "" {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		rx, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		tx, err := strconv.ParseUint(fields[8], 10, 64)
		if err != nil {
			continue
		}

		stat := NetDevStat{
			Name:    iface,
			RxBytes: rx,
			TxBytes: tx,
		}
		if preferredNIC != "" {
			if iface == preferredNIC {
				return stat, nil
			}
			continue
		}
		if IsVirtualNIC(iface) {
			continue
		}
		traffic := saturatingAddUint64(rx, tx)
		if !hasSelected || traffic > bestTraffic {
			selected = stat
			hasSelected = true
			bestTraffic = traffic
		}
	}

	if preferredNIC != "" {
		return NetDevStat{}, fmt.Errorf("network interface %q not found in /proc/net/dev", preferredNIC)
	}
	if !hasSelected {
		return NetDevStat{}, errors.New("no non-virtual network interface found in /proc/net/dev")
	}
	return selected, nil
}

// ParseProcNetRoute returns the non-virtual interface associated with the lowest
// metric IPv4 default route (00000000 / 00000000) in /proc/net/route, or "" if none.
func ParseProcNetRoute(content string) string {
	bestIface := ""
	bestMetric := int64(math.MaxInt64)

	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if i == 0 {
			continue // header
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		iface := fields[0]
		dest := fields[1]
		flagsHex := fields[3]
		metricStr := fields[6]
		mask := fields[7]

		if dest != "00000000" || mask != "00000000" {
			continue
		}
		if IsVirtualNIC(iface) {
			continue
		}
		flags, err := strconv.ParseUint(flagsHex, 16, 64)
		if err != nil || flags&0x1 == 0 { // RTF_UP
			continue
		}
		metric, err := strconv.ParseInt(metricStr, 10, 64)
		if err != nil {
			continue
		}
		if bestIface == "" || metric < bestMetric {
			bestIface = iface
			bestMetric = metric
		}
	}
	return bestIface
}

// CalcNetRateBps converts two consecutive cumulative byte counters over elapsed
// duration into bits per second (bps).
// CRITICAL [Review Focus #2]: when currBytes < prevBytes (VPS reboot or 32/64-bit
// counter wrap) or elapsed <= 0, returns 0 rather than underflowing uint64.
func CalcNetRateBps(prevBytes, currBytes uint64, elapsed time.Duration) int64 {
	if elapsed <= 0 || currBytes < prevBytes {
		return 0
	}
	deltaBytes := currBytes - prevBytes
	if deltaBytes == 0 {
		return 0
	}
	bps := (float64(deltaBytes) * 8.0) / elapsed.Seconds()
	if bps <= 0 || math.IsNaN(bps) || math.IsInf(bps, 0) {
		return 0
	}
	if bps >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(bps))
}

// ShouldIncludeMount reports whether a mounted filesystem should be counted
// toward host disk usage, excluding Linux pseudo, virtual, and container mounts.
func ShouldIncludeMount(fsType, mountPoint string) bool {
	fs := strings.ToLower(strings.TrimSpace(fsType))
	mp := strings.TrimSpace(mountPoint)
	if fs == "" || mp == "" {
		return false
	}
	if strings.HasPrefix(fs, "cgroup") {
		return false
	}
	if _, excluded := excludedFSTypes[fs]; excluded {
		return false
	}
	for _, prefix := range excludedMountPrefixes {
		if mp == prefix || strings.HasPrefix(mp, prefix+"/") {
			return false
		}
	}
	return true
}

// ParseProcMounts parses /proc/mounts content into MountEntry slices.
func ParseProcMounts(content string) []MountEntry {
	var entries []MountEntry
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		entries = append(entries, MountEntry{
			Device:     unescapeMountField(fields[0]),
			MountPoint: unescapeMountField(fields[1]),
			FSType:     fields[2],
		})
	}
	return entries
}

// ParseOSRelease extracts a human-readable OS name from /etc/os-release content.
func ParseOSRelease(content string) string {
	var prettyName, name, versionID string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "PRETTY_NAME":
			prettyName = v
		case "NAME":
			name = v
		case "VERSION_ID":
			versionID = v
		}
	}
	if prettyName != "" {
		return prettyName
	}
	if name != "" && versionID != "" {
		return name + " " + versionID
	}
	return name
}

func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	r := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return r.Replace(s)
}

func saturatingAddUint64(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}
