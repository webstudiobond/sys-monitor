package load

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseCPUTimes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		wantErr string
		want    cpuTimes
	}{
		{name: "first sample", raw: statFirst, want: cpuTimes{total: 980, idle: 820}},
		{name: "second sample", raw: statSecond, want: cpuTimes{total: 1280, idle: 960}},
		{name: "malformed summary", raw: "cpu  100 x 50 800 20 0 10 0 0 0\n", wantErr: "malformed cpu summary"},
		{name: "missing summary", raw: "cpu0 1 2 3 4 5 6 7 8\n", wantErr: "cpu summary line is missing"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseCPUTimes([]byte(tc.raw))
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case got != tc.want:
				t.Fatalf("expected %+v, got %+v", tc.want, got)
			}
		})
	}
}

func TestReadCountersRejectsMalformedCPUSummary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{name: "missing summary", raw: "cpu1 8 7 6 5 4 3 2 1\n", wantErr: "cpu summary line is missing"},
		{name: "malformed summary", raw: "cpu  7 x 5 800 20 0 10 0 0 0\n", wantErr: "malformed cpu summary"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			writeProc(t, dir, "stat", tc.raw)

			sample, err := readCounters(openFixtureProc(t, dir))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected %q, got %v", tc.wantErr, err)
			}
			if sample != nil {
				t.Fatalf("expected no counters, got %+v", sample)
			}
		})
	}
}

func TestParseDiskCounters(t *testing.T) {
	t.Parallel()

	if got := parseDiskCounters([]byte(diskFirst)); got != (diskCounters{sectorsRead: 20000, sectorsWritten: 10000}) {
		t.Fatalf("unexpected first disk sample: %+v", got)
	}
	if got := parseDiskCounters([]byte(diskSecond)); got != (diskCounters{sectorsRead: 21024, sectorsWritten: 10512}) {
		t.Fatalf("unexpected second disk sample: %+v", got)
	}
	if got := parseDiskCounters([]byte("8 0 sda 1 1 one 1 1 1 1 1\nshort\n")); got != (diskCounters{}) {
		t.Fatalf("expected malformed lines to be skipped, got %+v", got)
	}
}

func TestIsWholeDisk(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		want bool
	}{
		{name: "sda", want: true},
		{name: "sdaa", want: true},
		{name: "vda", want: true},
		{name: "xvda", want: true},
		{name: "hda", want: true},
		{name: "nvme0n1", want: true},
		{name: "nvme1n2", want: true},
		{name: "mmcblk0", want: true},
		{name: "rbd0", want: true},
		{name: "sda1", want: false},
		{name: "vda5", want: false},
		{name: "xvda1", want: false},
		{name: "nvme0n1p1", want: false},
		{name: "mmcblk0p1", want: false},
		{name: "mmcblk0boot0", want: false},
		{name: "dm-0", want: false},
		{name: "md0", want: false},
		{name: "loop0", want: false},
		{name: "sr0", want: false},
		{name: "zram0", want: false},
		{name: "ram0", want: false},
		{name: "fd0", want: false},
		{name: "nbd0", want: false},
		{name: "", want: false},
		{name: "sd", want: false},
		{name: "nvme0", want: false},
		{name: "nvme0n", want: false},
	}

	for _, tc := range cases {
		if got := isWholeDisk(tc.name); got != tc.want {
			t.Errorf("isWholeDisk(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseDiskCountersSkipsPartitionsAndStackedDevices(t *testing.T) {
	t.Parallel()

	raw := strings.Join([]string{
		"7 0 loop0 100 0 800 10 0 0 0 0 0 0 0 0 0 0",
		"252 0 vda 100 0 1000 10 50 0 500 5 0 0 0 0 0 0",
		"252 1 vda1 50 0 500 5 25 0 250 3 0 0 0 0 0 0",
		"252 2 vda2 50 0 500 5 25 0 250 2 0 0 0 0 0 0",
		"11 0 sr0 10 0 200 1 0 0 0 0 0 0 0 0 0 0",
		"253 0 dm-0 90 0 900 9 40 0 400 4 0 0 0 0 0 0",
		"259 0 nvme0n1 20 0 200 2 10 0 100 1 0 0 0 0 0 0",
		"259 1 nvme0n1p1 20 0 200 2 10 0 100 1 0 0 0 0 0 0",
	}, "\n")

	want := diskCounters{sectorsRead: 1200, sectorsWritten: 600}
	if got := parseDiskCounters([]byte(raw)); got != want {
		t.Fatalf("expected whole-disk totals %+v, got %+v", want, got)
	}
}

func TestParseNetCounters(t *testing.T) {
	t.Parallel()

	if got := parseNetCounters([]byte(netFirst)); got != (netCounters{rxBytes: 2000000, txBytes: 1000500}) {
		t.Fatalf("unexpected first network sample: %+v", got)
	}
	if got := parseNetCounters([]byte(netSecond)); got != (netCounters{rxBytes: 2250000, txBytes: 1513000}) {
		t.Fatalf("unexpected second network sample: %+v", got)
	}
	if got := parseNetCounters([]byte("eth0: broken\nlo: 1 2\n")); got != (netCounters{}) {
		t.Fatalf("expected malformed lines to be skipped, got %+v", got)
	}
}

func TestIsVirtualInterface(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		want bool
	}{
		{name: "eth0", want: false},
		{name: "ens3", want: false},
		{name: "ens18", want: false},
		{name: "enp3s0", want: false},
		{name: "eno1", want: false},
		{name: "wlan0", want: false},
		{name: "bond0", want: false},
		{name: "lo", want: true},
		{name: "wg0", want: true},
		{name: "wg1", want: true},
		{name: "tailscale0", want: true},
		{name: "docker0", want: true},
		{name: "br-90f549ffcfa0", want: true},
		{name: "vethb96ed07", want: true},
		{name: "virbr0", want: true},
		{name: "vmbr0", want: true},
		{name: "cni0", want: true},
		{name: "flannel.1", want: true},
		{name: "cali123", want: true},
		{name: "cilium_host", want: true},
		{name: "podman0", want: true},
		{name: "lxcbr0", want: true},
		{name: "lxdbr0", want: true},
		{name: "incusbr0", want: true},
		{name: "tun0", want: true},
		{name: "tap0", want: true},
		{name: "dummy0", want: true},
		{name: "sit0", want: true},
		{name: "gre0", want: true},
		{name: "ip6tnl0", want: true},
		{name: "ip6gre0", want: true},
		{name: "ifb0", want: true},
		{name: "", want: true},
	}

	for _, tc := range cases {
		if got := isVirtualInterface(tc.name); got != tc.want {
			t.Errorf("isVirtualInterface(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseNetCountersSkipsVirtualInterfaces(t *testing.T) {
	t.Parallel()

	raw := strings.Join([]string{
		"Inter-|   Receive |  Transmit",
		" face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed",
		"    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0",
		"  ens18: 4000 10 0 0 0 0 0 0 2000 5 0 0 0 0 0 0",
		"   wg0: 500 2 0 0 0 0 0 0 500 2 0 0 0 0 0 0",
		"docker0: 300 3 0 0 0 0 0 0 300 3 0 0 0 0 0 0",
		"br-17db3d877efc: 200 1 0 0 0 0 0 0 200 1 0 0 0 0 0 0",
		"veth5780bce: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0",
		"  eth0: 1000 4 0 0 0 0 0 0 500 2 0 0 0 0 0 0",
	}, "\n")

	want := netCounters{rxBytes: 5000, txBytes: 2500}
	if got := parseNetCounters([]byte(raw)); got != want {
		t.Fatalf("expected physical interface totals %+v, got %+v", want, got)
	}
}

func TestParseProcCounts(t *testing.T) {
	t.Parallel()

	if got := parseProcCounts([]byte(statSecond)); got != (procCounts{running: 4, blocked: 2}) {
		t.Fatalf("unexpected process counts: %+v", got)
	}
	if got := parseProcCounts([]byte("procs_running many\nprocs_blocked -x\n")); got != (procCounts{}) {
		t.Fatalf("expected malformed counts to be skipped, got %+v", got)
	}
}

func TestCounterDelta(t *testing.T) {
	t.Parallel()

	if counterDelta(5, 9) != 4 || counterDelta(9, 5) != 0 || counterDelta(3, 3) != 0 {
		t.Fatal("unexpected counter delta")
	}
}

func TestCPUPercentage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		want   string
		before cpuTimes
		after  cpuTimes
	}{
		{name: "busy host", before: cpuTimes{total: 100, idle: 50}, after: cpuTimes{total: 200, idle: 100}, want: "50.0"},
		{name: "fully busy", before: cpuTimes{total: 100, idle: 50}, after: cpuTimes{total: 200, idle: 50}, want: "100.0"},
		{name: "idle host", before: cpuTimes{total: 100, idle: 50}, after: cpuTimes{total: 200, idle: 150}, want: "0.0"},
		{name: "without elapsed ticks", before: cpuTimes{total: 100, idle: 50}, after: cpuTimes{total: 100, idle: 50}, want: "0.0"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := fixed(cpuPercentage(tc.before, tc.after), 1); got != tc.want {
				t.Fatalf("expected %s%%, got %s%%", tc.want, got)
			}
		})
	}
}

func TestActivityBetween(t *testing.T) {
	t.Parallel()

	before, after := sampleCounters()

	nominal := activityBetween(before, after, 0)
	if got := []string{fixed(nominal.cpuPct, 1), fixed(nominal.diskReadMBps, 2), fixed(nominal.diskWriteMBps, 2), fixed(nominal.netRxMbps, 2), fixed(nominal.netTxMbps, 2)}; !slices.Equal(got, []string{"53.3", "0.50", "0.25", "2.00", "4.10"}) {
		t.Fatalf("expected rates over the nominal second, got %v", got)
	}
	if nominal.procs != (procCounts{running: 4, blocked: 2}) {
		t.Fatalf("expected the process counts of the second sample, got %+v", nominal.procs)
	}

	measured := activityBetween(before, after, 2*time.Second)
	if got := []string{fixed(measured.cpuPct, 1), fixed(measured.diskReadMBps, 2), fixed(measured.diskWriteMBps, 2), fixed(measured.netRxMbps, 2), fixed(measured.netTxMbps, 2)}; !slices.Equal(got, []string{"53.3", "0.25", "0.12", "1.00", "2.05"}) {
		t.Fatalf("expected rates over the measured window, got %v", got)
	}
}

func TestActivityBetweenResetsCounters(t *testing.T) {
	t.Parallel()

	before, after := sampleCounters()

	if got := activityBetween(after, before, time.Second); got != (activity{procs: before.procs}) {
		t.Fatalf("expected reset counters to yield zero rates, got %+v", got)
	}
}

func TestActivityBetweenClampsNegativeCPUPercentage(t *testing.T) {
	t.Parallel()

	before := &counters{cpu: cpuTimes{total: 100, idle: 10}}
	after := &counters{cpu: cpuTimes{total: 150, idle: 80}}

	if got := activityBetween(before, after, time.Second); got.cpuPct != 0 {
		t.Fatalf("expected negative cpu percentage to clamp to 0, got %v", got.cpuPct)
	}
}

func TestActivityBetweenAvoidsDiskCounterOverflow(t *testing.T) {
	t.Parallel()

	before := &counters{}
	after := &counters{disk: diskCounters{sectorsRead: math.MaxUint64, sectorsWritten: math.MaxUint64}}
	want := float64(uint64(1) << 53)

	got := activityBetween(before, after, time.Second)
	if got.diskReadMBps != want || got.diskWriteMBps != want {
		t.Fatalf("expected %v MB/s without uint64 overflow, got read=%v write=%v", want, got.diskReadMBps, got.diskWriteMBps)
	}
}

func TestParseCPUCores(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want int
	}{
		{name: "single core from fixture", raw: statFirst, want: 1},
		{name: "four cores", raw: "cpu  10 0 10 80 0 0 0 0 0 0\ncpu0 2 0 2 20\ncpu1 3 0 2 20\ncpu2 2 0 3 20\ncpu3 3 0 3 20\ncpufreq 100\n", want: 4},
		{name: "no per cpu lines defaults to one", raw: "cpu  10 0 10 80 0 0 0 0 0 0\nintr 12\n", want: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := parseCPUCores([]byte(tc.raw)); got != tc.want {
				t.Fatalf("parseCPUCores() = %d, want %d", got, tc.want)
			}
		})
	}
}
