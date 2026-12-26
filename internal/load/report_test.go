package load

import (
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestRenderReportBuildsMessage(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	message := renderReport("srv", &snapshot{at: at})

	want := `Time: 2026-01-02 03:04:05
Load Avg: 0.00, 0.00, 0.00
Procs: 0 running, 0 blocked
CPU: 0.0%
Memory: 0.00 GB / 0.00 GB (0.0%)
Swap: 0.00 GB / 0.00 GB (0.0%)
Disk I/O: Read 0.00 MB/s, Write 0.00 MB/s
Network: In 0.00 Mbps, Out 0.00 Mbps
FS /: unknown

(PSI unavailable)`
	if message.Category != notify.CategoryLoad || message.Title != "💥 High Load: srv" || message.Body != want {
		t.Fatalf("unexpected message %q:\n%s", message.Title, message.Body)
	}

	withProcs := renderReport("srv", &snapshot{
		at:        at,
		processes: []*process{{pid: 42, user: "www-data", name: "caddy", unit: "caddy.service", cpuPct: 45.2, residentKB: 102400, memPct: 2.5}},
		self:      &process{pid: 99, cpuPct: 2.0, residentKB: 11264, memPct: 0.1},
	})
	wantWithProcs := want + "\n\nTop Processes:\n1. 45.2% CPU | 100M (2.5%) | www-data | caddy.service (pid 42)\n\nSelf-Diagnostics:\nsys-monitor: 2.0% CPU | 11M (0.1%) | pid 99"
	if withProcs.Body != wantWithProcs {
		t.Fatalf("unexpected report with processes:\n%s", withProcs.Body)
	}

	withFailed := renderReport("srv", &snapshot{at: at, failed: []string{"bad\u202e\n.service"}})
	if !strings.Contains(withFailed.Body, "Failed Services: bad\\u202e\\x0a.service\n") {
		t.Fatalf("expected failed unit names to be escaped, got:\n%s", withFailed.Body)
	}
}

func TestRenderDiskUsage(t *testing.T) {
	t.Parallel()

	if got := renderDiskUsage(diskUsage{path: "/srv", freeGB: 3.9023, known: true, usedPct: 7}); got != "FS /srv: 3.90 GB free (7% used)" {
		t.Fatalf("unexpected filesystem line: %q", got)
	}
	if got := renderDiskUsage(diskUsage{path: "/data", freeGB: 3.9023, known: true, usedPct: 7, inodesUsedPct: 12, inodesKnown: true}); got != "FS /data: 3.90 GB free (7% used, 12% inodes)" {
		t.Fatalf("unexpected filesystem line with inodes: %q", got)
	}
	if got := renderDiskUsage(diskUsage{path: "/mnt", inodesUsedPct: 12, inodesKnown: true}); got != "FS /mnt: unknown" {
		t.Fatalf("expected an unmeasured filesystem to stay unknown, got %q", got)
	}
	if got := renderDiskUsage(diskUsage{path: "/var"}); got != "FS /var: unknown" {
		t.Fatalf("expected an unknown filesystem, got %q", got)
	}
	if got := renderDiskUsage(diskUsage{freeGB: 6.5, known: true, usedPct: 33}); got != "FS /: 6.50 GB free (33% used)" {
		t.Fatalf("expected an empty path to fall back to the root filesystem, got %q", got)
	}
	if got := renderDiskUsage(diskUsage{}); got != "FS /: unknown" {
		t.Fatalf("expected an unknown empty path to fall back to the root filesystem, got %q", got)
	}
	multi := renderDiskUsages([]diskUsage{
		{path: "/", freeGB: 10, known: true, usedPct: 50},
		{path: "/data", freeGB: 20, known: true, usedPct: 25},
	})
	if multi != "FS /: 10.00 GB free (50% used)\nFS /data: 20.00 GB free (25% used)" {
		t.Fatalf("unexpected multi-mount output: %q", multi)
	}
	if got := renderDiskUsage(diskUsage{path: "/mnt/a\u202eb\nc", freeGB: 1, known: true, usedPct: 5}); got != "FS /mnt/a\\u202eb\\x0ac: 1.00 GB free (5% used)" {
		t.Fatalf("expected control and bidi characters in mount path to be escaped, got %q", got)
	}
}

func TestRenderPressure(t *testing.T) {
	t.Parallel()

	complete := pressure{
		available: true,
		cpuSome:   &psiSample{avg10: 25, avg60: 6},
		ioSome:    &psiSample{avg10: 30, avg60: 8},
		ioFull:    &psiSample{avg10: 12, avg60: 3},
		memSome:   &psiSample{avg10: 15, avg60: 7},
		memFull:   &psiSample{avg10: 2, avg60: 1},
	}
	want := `PSI (10s / 60s avg):
CPU some: 25.00% / 6.00%
IO some: 30.00% / 8.00%
IO full: 12.00% / 3.00%
Mem some: 15.00% / 7.00%
Mem full: 2.00% / 1.00%`
	if got := renderPressure(complete); got != want {
		t.Fatalf("unexpected pressure block:\n%s", got)
	}

	partial := pressure{available: true, cpuSome: &psiSample{avg10: 25, avg60: 6}}
	want = `PSI (10s / 60s avg):
CPU some: 25.00% / 6.00%
IO some: n/a / n/a
IO full: n/a / n/a
Mem some: n/a / n/a
Mem full: n/a / n/a`
	if got := renderPressure(partial); got != want {
		t.Fatalf("expected missing levels to be reported:\n%s", got)
	}

	if got := renderPressure(pressure{}); got != "(PSI unavailable)" {
		t.Fatalf("expected PSI to be reported as unavailable, got %q", got)
	}
}

func TestRenderPSISample(t *testing.T) {
	t.Parallel()

	if got := renderPSISample(nil); got != "n/a / n/a" {
		t.Fatalf("expected a missing sample, got %q", got)
	}
	if got := renderPSISample(&psiSample{avg10: 1.25, avg60: 3}); got != "1.25% / 3.00%" {
		t.Fatalf("unexpected pressure sample %q", got)
	}
}
