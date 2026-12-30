package agent

import (
	"math"
	"testing"
	"time"
)

func TestParseProcStat_CalculatesCPUPercent(t *testing.T) {
	// Ubuntu 18.04 /proc/stat fixture (10 fields: user nice system idle iowait irq softirq steal guest guest_nice)
	stat1 := `cpu  1000 100 500 8000 200 50 50 100 50 10
cpu0 500 50 250 4000 100 25 25 50 25 5
intr 123456 0 0
ctxt 987654
`
	// Delta:
	// user +200, nice +0, system +50, idle +700, iowait +50, irq +0, softirq +0, steal +0
	// guest +40 (already included in user -> MUST NOT be double-counted)
	// total delta = 200 + 50 + 700 + 50 = 1000
	// idle delta (idle + iowait) = 750
	// busy delta = 250 -> 25.0%
	stat2 := `cpu  1200 100 550 8700 250 50 50 100 90 10
cpu0 600 50 275 4350 125 25 25 50 45 5
`
	s1, err := ParseProcStat(stat1)
	if err != nil {
		t.Fatalf("ParseProcStat(stat1) error = %v", err)
	}
	s2, err := ParseProcStat(stat2)
	if err != nil {
		t.Fatalf("ParseProcStat(stat2) error = %v", err)
	}

	got := CalcCPUPercent(s1, s2)
	if math.Abs(got-25.0) > 0.001 {
		t.Fatalf("CalcCPUPercent() = %v, want 25.0", got)
	}

	// Equal samples -> 0%
	if z := CalcCPUPercent(s2, s2); z != 0 {
		t.Fatalf("CalcCPUPercent(equal) = %v, want 0", z)
	}

	// Counter regression -> 0% (never negative or huge)
	if r := CalcCPUPercent(s2, s1); r != 0 {
		t.Fatalf("CalcCPUPercent(regressed) = %v, want 0", r)
	}

	// 100% busy (only user/steal increased)
	s3 := s2
	s3.User += 400
	s3.Steal += 100
	if full := CalcCPUPercent(s2, s3); math.Abs(full-100.0) > 0.001 {
		t.Fatalf("CalcCPUPercent(100%% busy) = %v, want 100.0", full)
	}

	// Malformed input returns error
	if _, err := ParseProcStat("intr 1 2 3\n"); err == nil {
		t.Fatal("expected error for missing aggregate cpu line")
	}
	if _, err := ParseProcStat("cpu 100 200\n"); err == nil {
		t.Fatal("expected error for truncated cpu line")
	}
}

func TestParseProcMeminfo_UsesMemAvailableNotFree(t *testing.T) {
	// Realistic Ubuntu 18.04 / 1GB RAM RackNerd VPS /proc/meminfo
	// MemTotal = 1008944 kB, MemFree = 142316 kB, MemAvailable = 612480 kB
	// Real used MUST be MemTotal - MemAvailable = 396464 kB (NOT MemTotal - MemFree = 866628 kB)
	fixture := `MemTotal:        1008944 kB
MemFree:          142316 kB
MemAvailable:     612480 kB
Buffers:           54320 kB
Cached:           421000 kB
SwapCached:         1024 kB
Active:           310000 kB
Inactive:         412000 kB
SwapTotal:        524284 kB
SwapFree:         520000 kB
`
	info, err := ParseProcMeminfo(fixture)
	if err != nil {
		t.Fatalf("ParseProcMeminfo() error = %v", err)
	}

	wantTotal := int64(1008944) * 1024
	wantAvail := int64(612480) * 1024
	wantUsed := wantTotal - wantAvail

	if info.TotalBytes != wantTotal {
		t.Errorf("TotalBytes = %d, want %d", info.TotalBytes, wantTotal)
	}
	if info.AvailableBytes != wantAvail {
		t.Errorf("AvailableBytes = %d, want %d", info.AvailableBytes, wantAvail)
	}
	if info.UsedBytes != wantUsed {
		t.Errorf("UsedBytes = %d, want %d (must use MemTotal - MemAvailable, not MemFree)", info.UsedBytes, wantUsed)
	}

	// Fallback when MemAvailable is absent (older kernel): MemFree + Buffers + Cached
	legacyFixture := `MemTotal:        1000000 kB
MemFree:          100000 kB
Buffers:           50000 kB
Cached:           250000 kB
`
	legacy, err := ParseProcMeminfo(legacyFixture)
	if err != nil {
		t.Fatalf("ParseProcMeminfo(legacy) error = %v", err)
	}
	wantLegacyUsed := int64(600000) * 1024
	if legacy.UsedBytes != wantLegacyUsed {
		t.Errorf("legacy UsedBytes = %d, want %d", legacy.UsedBytes, wantLegacyUsed)
	}

	// Missing MemTotal must error
	if _, err := ParseProcMeminfo("MemFree: 1000 kB\n"); err == nil {
		t.Fatal("expected error when MemTotal missing")
	}
}

func TestParseProcNetDev_ExcludesVirtualNICsAndSelectsPrimary(t *testing.T) {
	// Contains all excluded virtual prefixes + no-space-after-colon formatting on eth0
	fixture := `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 999999999  99999    0    0    0     0          0         0 999999999  99999    0    0    0     0       0          0
docker0:  88888888   8888    0    0    0     0          0         0  77777777   7777    0    0    0     0       0          0
veth9a3f21: 66666666 6666    0    0    0     0          0         0  55555555   5555    0    0    0     0       0          0
br-1234abcd: 44444444 4444   0    0    0     0          0         0  33333333   3333    0    0    0     0       0          0
virbr0:   22222222   2222    0    0    0     0          0         0  11111111   1111    0    0    0     0       0          0
cni0:     10101010   1010    0    0    0     0          0         0  20202020   2020    0    0    0     0       0          0
flannel.1: 30303030  3030    0    0    0     0          0         0  40404040   4040    0    0    0     0       0          0
tailscale0: 50505050 5050    0    0    0     0          0         0  60606060   6060    0    0    0     0       0          0
wg0:      70707070   7070    0    0    0     0          0         0  80808080   8080    0    0    0     0       0          0
  eth1:          0      0    0    0    0     0          0         0         0      0    0    0    0     0       0          0
  eth0:12345678901 543210    0    0    0     0          0         0 9876543210 432100    0    0    0     0       0          0
`
	got, err := ParseProcNetDev(fixture, "")
	if err != nil {
		t.Fatalf("ParseProcNetDev(auto) error = %v", err)
	}
	if got.Name != "eth0" {
		t.Errorf("Name = %q, want %q", got.Name, "eth0")
	}
	if got.RxBytes != 12345678901 {
		t.Errorf("RxBytes = %d, want 12345678901", got.RxBytes)
	}
	if got.TxBytes != 9876543210 {
		t.Errorf("TxBytes = %d, want 9876543210", got.TxBytes)
	}

	// Explicit manual NIC override MUST select the requested NIC even if virtual
	override, err := ParseProcNetDev(fixture, "wg0")
	if err != nil {
		t.Fatalf("ParseProcNetDev(wg0) error = %v", err)
	}
	if override.Name != "wg0" || override.RxBytes != 70707070 || override.TxBytes != 80808080 {
		t.Errorf("override = %+v, want wg0 (70707070, 80808080)", override)
	}

	// Missing manual NIC returns error
	if _, err := ParseProcNetDev(fixture, "ens99"); err == nil {
		t.Fatal("expected error for missing manual NIC ens99")
	}

	// Only virtual NICs without override returns error
	virtualOnly := `Inter-|   Receive |  Transmit
 face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed
    lo: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0
docker0: 200 2 0 0 0 0 0 0 200 2 0 0 0 0 0 0
`
	if _, err := ParseProcNetDev(virtualOnly, ""); err == nil {
		t.Fatal("expected error when only virtual NICs exist")
	}
}

func TestParseProcNetRoute_FindsDefaultInterface(t *testing.T) {
	fixture := `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0100A8C0	0003	0	0	100	00000000	0	0	0
ens3	00000000	0100000A	0003	0	0	50	00000000	0	0	0
wg0	00000000	00000000	0001	0	0	10	00000000	0	0	0
eth0	0000A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
`
	// wg0 is virtual -> ignored; ens3 has lower metric (50) than eth0 (100) -> picks ens3
	if got := ParseProcNetRoute(fixture); got != "ens3" {
		t.Fatalf("ParseProcNetRoute() = %q, want %q", got, "ens3")
	}
}

func TestCalcNetRateBps_RebootOrWrapReturnsZeroNotUnderflow(t *testing.T) {
	// [Review Focus #2] CRITICAL: VPS reboot or 32/64-bit wrap where curr < prev MUST return 0, never uint64 underflow.
	cases := []struct {
		name    string
		prev    uint64
		curr    uint64
		elapsed time.Duration
		want    int64
	}{
		{
			name:    "normal 5s delta (1 MB in 5s = 1.6 Mbps)",
			prev:    1_000_000,
			curr:    2_000_000,
			elapsed: 5 * time.Second,
			want:    1_600_000,
		},
		{
			name:    "VPS reboot counter reset (prev=999M curr=12K)",
			prev:    999_000_000,
			curr:    12_000,
			elapsed: 5 * time.Second,
			want:    0,
		},
		{
			name:    "32-bit counter wraparound",
			prev:    math.MaxUint32 - 500,
			curr:    1024,
			elapsed: 5 * time.Second,
			want:    0,
		},
		{
			name:    "64-bit counter wraparound",
			prev:    math.MaxUint64 - 10,
			curr:    500,
			elapsed: 5 * time.Second,
			want:    0,
		},
		{
			name:    "no traffic change",
			prev:    555_555,
			curr:    555_555,
			elapsed: 5 * time.Second,
			want:    0,
		},
		{
			name:    "zero elapsed duration",
			prev:    100,
			curr:    200,
			elapsed: 0,
			want:    0,
		},
		{
			name:    "negative elapsed duration (clock skew)",
			prev:    100,
			curr:    200,
			elapsed: -2 * time.Second,
			want:    0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CalcNetRateBps(tc.prev, tc.curr, tc.elapsed)
			if got != tc.want {
				t.Errorf("CalcNetRateBps(%d, %d, %v) = %d, want %d", tc.prev, tc.curr, tc.elapsed, got, tc.want)
			}
			if got < 0 {
				t.Errorf("CalcNetRateBps returned negative rate: %d", got)
			}
		})
	}
}

func TestShouldIncludeMount_ExcludesPseudoFilesystems(t *testing.T) {
	included := []struct {
		fsType     string
		mountPoint string
	}{
		{"ext4", "/"},
		{"ext3", "/boot"},
		{"xfs", "/data"},
		{"btrfs", "/home"},
		{"zfs", "/tank"},
	}
	for _, tc := range included {
		if !ShouldIncludeMount(tc.fsType, tc.mountPoint) {
			t.Errorf("ShouldIncludeMount(%q, %q) = false, want true", tc.fsType, tc.mountPoint)
		}
	}

	excluded := []struct {
		fsType     string
		mountPoint string
	}{
		{"tmpfs", "/run"},
		{"devtmpfs", "/dev"},
		{"overlay", "/var/lib/docker/overlay2/abc/merged"},
		{"squashfs", "/snap/core18/2785"},
		{"proc", "/proc"},
		{"sysfs", "/sys"},
		{"cgroup", "/sys/fs/cgroup/cpu"},
		{"cgroup2", "/sys/fs/cgroup"},
		{"devpts", "/dev/pts"},
		{"mqueue", "/dev/mqueue"},
		{"hugetlbfs", "/dev/hugepages"},
		{"pstore", "/sys/fs/pstore"},
		{"securityfs", "/sys/kernel/security"},
		{"debugfs", "/sys/kernel/debug"},
		{"tracefs", "/sys/kernel/tracing"},
		{"fusectl", "/sys/fs/fuse/connections"},
		{"autofs", "/proc/sys/fs/binfmt_misc"},
		{"nsfs", "/run/docker/netns/default"},
		{"ext4", "/var/lib/docker/containers/abc"},
		{"", "/"},
		{"ext4", ""},
	}
	for _, tc := range excluded {
		if ShouldIncludeMount(tc.fsType, tc.mountPoint) {
			t.Errorf("ShouldIncludeMount(%q, %q) = true, want false", tc.fsType, tc.mountPoint)
		}
	}
}

func TestParseProcMounts_UnescapesSpaces(t *testing.T) {
	fixture := `/dev/vda1 / ext4 rw,relatime 0 0
tmpfs /run tmpfs rw,nosuid 0 0
/dev/vdb1 /mnt/my\040disk xfs rw 0 0
`
	mounts := ParseProcMounts(fixture)
	if len(mounts) != 3 {
		t.Fatalf("len(mounts) = %d, want 3", len(mounts))
	}
	if mounts[2].Device != "/dev/vdb1" || mounts[2].MountPoint != "/mnt/my disk" || mounts[2].FSType != "xfs" {
		t.Errorf("mounts[2] = %+v, want device=/dev/vdb1 mount='/mnt/my disk' fs=xfs", mounts[2])
	}
}

func TestParseProcLoadavgAndUptime(t *testing.T) {
	load1, err := ParseProcLoadavg("0.42 0.35 0.28 1/128 4567\n")
	if err != nil {
		t.Fatalf("ParseProcLoadavg() error = %v", err)
	}
	if math.Abs(load1-0.42) > 0.0001 {
		t.Errorf("load1 = %v, want 0.42", load1)
	}
	if _, err := ParseProcLoadavg(""); err == nil {
		t.Fatal("expected error for empty loadavg")
	}

	uptime, err := ParseProcUptime("86401.79 170000.12\n")
	if err != nil {
		t.Fatalf("ParseProcUptime() error = %v", err)
	}
	if uptime != 86401 {
		t.Errorf("uptime = %d, want 86401", uptime)
	}
	if _, err := ParseProcUptime("invalid"); err == nil {
		t.Fatal("expected error for invalid uptime")
	}
}

func TestParseOSRelease(t *testing.T) {
	ubuntu1804 := `NAME="Ubuntu"
VERSION="18.04.6 LTS (Bionic Beaver)"
ID=ubuntu
PRETTY_NAME="Ubuntu 18.04.6 LTS"
VERSION_ID="18.04"
`
	if got := ParseOSRelease(ubuntu1804); got != "Ubuntu 18.04.6 LTS" {
		t.Errorf("ParseOSRelease() = %q, want %q", got, "Ubuntu 18.04.6 LTS")
	}

	fallback := `NAME="Debian GNU/Linux"
VERSION_ID="12"
`
	if got := ParseOSRelease(fallback); got != "Debian GNU/Linux 12" {
		t.Errorf("ParseOSRelease(fallback) = %q, want %q", got, "Debian GNU/Linux 12")
	}
}
