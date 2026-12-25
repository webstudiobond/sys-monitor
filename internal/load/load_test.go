package load

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

func TestNewMonitorReadsHostProc(t *testing.T) {
	t.Parallel()

	monitor := NewMonitor(nil, configSettings(4.5), []string{"/", "/mnt/volumes"}, "srv")

	if monitor.procDir != defaultProcDir || monitor.server != "srv" || monitor.threshold != 4.5 || !slices.Equal(monitor.diskPaths, []string{"/", "/mnt/volumes"}) {
		t.Fatalf("unexpected monitor state: %+v", monitor)
	}
	if monitor.pause == nil || monitor.diskUsage == nil || monitor.userNames == nil {
		t.Fatal("expected the host defaults to be wired")
	}
	if got := monitor.Interval(); got != time.Minute {
		t.Fatalf("expected the configured interval, got %s", got)
	}
}

func TestMonitorReportIncludesMultipleFilesystems(t *testing.T) {
	t.Parallel()

	monitor, _, dir := testMonitor(t)
	monitor.diskPaths = []string{"/", "/srv/volumes"}
	monitor.pause = func(context.Context) error {
		writeSecondSample(t, dir)
		return nil
	}

	message, err := monitor.Report(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(message.Body, "FS /: 12.50 GB free (42% used)\nFS /srv/volumes: 12.50 GB free (42% used)\n") {
		t.Fatalf("expected both filesystems in report body:\n%s", message.Body)
	}
}

func TestMonitorOverloaded(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		cpu       string
		io        string
		memory    string
		loadavg   string
		threshold float64
		want      bool
	}{
		{name: "above the threshold without PSI", threshold: 4, want: true},
		{name: "above the threshold with confirming PSI", cpu: pressureCPU, io: pressureIO, memory: pressureMemory, threshold: 4, want: true},
		{name: "PSI peak without a sustained stall", cpu: pressureFading, threshold: 4},
		{name: "PSI too mild", io: pressureMild, threshold: 4},
		{name: "at the threshold despite severe PSI", io: pressureSevere, threshold: 4.25},
		{name: "below the threshold despite severe PSI", io: pressureSevere, loadavg: highLoadavg, threshold: 9},
		{name: "idle host", loadavg: lowLoadavg, threshold: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			writeProc(t, dir, "loadavg", loadavgFixture)
			if tc.loadavg != "" {
				writeProc(t, dir, "loadavg", tc.loadavg)
			}
			for name, content := range map[string]string{"cpu": tc.cpu, "io": tc.io, "memory": tc.memory} {
				if content != "" {
					writeProc(t, dir, "pressure/"+name, content)
				}
			}

			got, err := newMonitor(nil, configSettings(tc.threshold), "srv", dir).Overloaded()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestMonitorOverloadedPropagatesReadErrors(t *testing.T) {
	t.Parallel()

	if _, err := newMonitor(nil, configSettings(1), "srv", filepath.Join(t.TempDir(), "absent")).Overloaded(); err == nil || !strings.Contains(err.Error(), "open proc filesystem") {
		t.Fatalf("expected the missing proc filesystem to surface, got %v", err)
	}

	dir := t.TempDir()
	writeProc(t, dir, "loadavg", "broken\n")
	if _, err := newMonitor(nil, configSettings(1), "srv", dir).Overloaded(); err == nil || !strings.Contains(err.Error(), "malformed loadavg") {
		t.Fatalf("expected the malformed loadavg to surface, got %v", err)
	}
}

func TestMonitorReportRendersHighLoadMessage(t *testing.T) {
	t.Parallel()

	monitor, runner, dir := testMonitor(t)
	monitor.pause = func(context.Context) error {
		writeSecondSample(t, dir)
		return nil
	}

	message, err := monitor.Report(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	timeLine, tail, _ := strings.Cut(message.Body, "\n")
	if message.Title != "💥 High Load: srv" || !reportTimePattern.MatchString(timeLine) || tail != reportTail {
		t.Fatalf("unexpected message %q:\n%s", message.Title, message.Body)
	}
	if strings.Contains(message.Body, "top-secret-password") {
		t.Fatal("expected process command line secrets to never appear in report")
	}

	if len(runner.specs) != 1 || runner.specs[0].Name != cmdexec.BinSystemctl {
		t.Fatalf("expected a single systemctl call, got %+v", runner.specs)
	}
}

func TestMonitorReportSurvivesOptionalFailures(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeProc(t, dir, "loadavg", loadavgFixture)
	writeProc(t, dir, "stat", statFirst)
	writeProc(t, dir, "meminfo", meminfoFixture)

	runner := &fakeRunner{err: errors.New("systemctl is offline")}
	monitor := newMonitor(runner, configSettings(4), "srv", dir)
	monitor.pause = func(context.Context) error {
		writeProc(t, dir, "stat", statSecond)
		return nil
	}
	monitor.diskUsage = func(string) (diskUsage, error) {
		return diskUsage{}, errors.New("statfs is unavailable")
	}
	monitor.userNames = fakeUserNames

	message, err := monitor.Report(t.Context())
	if err != nil {
		t.Fatalf("expected the report to survive, got %v", err)
	}

	_, tail, _ := strings.Cut(message.Body, "\n")
	want := `Load Avg: 4.25, 3.10, 1.80
Procs: 4 running, 2 blocked
CPU: 53.3%
Memory: 8.00 GB / 16.00 GB (50.0%)
Swap: 0.10 GB / 2.00 GB (5.0%)
Disk I/O: Read 0.00 MB/s, Write 0.00 MB/s
Network: In 0.00 Mbps, Out 0.00 Mbps
FS /: unknown

(PSI unavailable)`
	if tail != want {
		t.Fatalf("unexpected message:\n%s", message.Body)
	}
	if len(runner.specs) != 1 {
		t.Fatalf("expected the failed units to be queried once, got %d calls", len(runner.specs))
	}
}

func TestMonitorReportRequiresCoreMetrics(t *testing.T) {
	t.Parallel()

	files := map[string]string{"loadavg": loadavgFixture, "stat": statFirst, "meminfo": meminfoFixture}
	for absent := range files {
		t.Run(absent, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			for name, content := range files {
				if name != absent {
					writeProc(t, dir, name, content)
				}
			}

			monitor := newMonitor(nil, configSettings(4), "srv", dir)
			monitor.pause = instantPause

			_, err := monitor.Report(t.Context())
			if err == nil || !strings.Contains(err.Error(), "read "+absent) {
				t.Fatalf("expected the unreadable %s to surface, got %v", absent, err)
			}
		})
	}
}

func TestMonitorReportRequiresProcFilesystem(t *testing.T) {
	t.Parallel()

	monitor := newMonitor(nil, configSettings(4), "srv", filepath.Join(t.TempDir(), "absent"))

	message, err := monitor.Report(t.Context())
	if err == nil || !strings.Contains(err.Error(), "open proc filesystem") {
		t.Fatalf("expected the missing proc filesystem to surface, got %v", err)
	}
	if message != nil {
		t.Fatalf("expected no report, got %+v", message)
	}
}

func TestMonitorReportRejectsMalformedSecondSample(t *testing.T) {
	t.Parallel()

	monitor, _, dir := testMonitor(t)
	monitor.pause = func(context.Context) error {
		writeProc(t, dir, "stat", "cpu1 8 7 6 5 4 3 2 1\n")
		return nil
	}

	message, err := monitor.Report(t.Context())
	if err == nil || !strings.Contains(err.Error(), "cpu summary line is missing") {
		t.Fatalf("expected the malformed second sample to surface, got %v", err)
	}
	if message != nil {
		t.Fatalf("expected no report, got %+v", message)
	}
}

func TestMonitorReportDefaultsToRootFilesystem(t *testing.T) {
	t.Parallel()

	monitor, _, _ := testMonitor(t)
	monitor.diskPaths = nil
	var measured []string
	monitor.diskUsage = func(path string) (diskUsage, error) {
		measured = append(measured, path)
		return fakeDiskUsage(path)
	}

	message, err := monitor.Report(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !slices.Equal(measured, []string{"/"}) || !strings.Contains(message.Body, "FS /: 12.50 GB free (42% used)\n") {
		t.Fatalf("expected the root filesystem to be measured and reported, measured %q:\n%s", measured, message.Body)
	}
}

func TestMonitorReportStopsWhenSamplingFails(t *testing.T) {
	t.Parallel()

	monitor, _, _ := testMonitor(t)
	monitor.pause = func(context.Context) error {
		return errors.New("timer broke")
	}
	if _, err := monitor.Report(t.Context()); err == nil || !strings.Contains(err.Error(), "wait for the second sample") {
		t.Fatalf("expected the sampling failure to surface, got %v", err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	monitor.pause = func(ctx context.Context) error {
		return ctx.Err()
	}
	if _, err := monitor.Report(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled context to surface, got %v", err)
	}
}

func TestPauseSamplingStopsOnCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := pauseSampling(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled context to end the sampling window, got %v", err)
	}
}

func TestPauseSamplingWaitsForTheSamplingWindow(t *testing.T) {
	t.Parallel()

	started := time.Now()
	if err := pauseSampling(t.Context()); err != nil {
		t.Fatalf("expected the sampling window to elapse, got %v", err)
	}
	if elapsed := time.Since(started); elapsed < sampleWindow {
		t.Fatalf("expected at least %s to elapse, got %s", sampleWindow, elapsed)
	}
}

func TestMonitorReportReadsProcessDetailsBeforeDiskUsage(t *testing.T) {
	t.Parallel()

	monitor, _, dir := testMonitor(t)
	monitor.pause = func(context.Context) error {
		writeSecondSample(t, dir)
		return nil
	}
	monitor.diskUsage = func(path string) (diskUsage, error) {
		writeProc(t, dir, "421/stat", processStatLine(421, "reused", "S", 1, 0, 99999))
		return fakeDiskUsage(path)
	}

	message, err := monitor.Report(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(message.Body, "php-fpm [php8.3-fpm.service] (pid 421)") {
		t.Fatalf("expected pid 421 details to be read before diskUsage ran:\n%s", message.Body)
	}
}

func TestMonitorReportIgnoresSlowDiskUsageInActivityWindow(t *testing.T) {
	t.Parallel()

	monitor, _, dir := testMonitor(t)
	monitor.pause = func(context.Context) error {
		writeSecondSample(t, dir)
		return nil
	}
	monitor.diskUsage = func(path string) (diskUsage, error) {
		time.Sleep(1200 * time.Millisecond)
		return fakeDiskUsage(path)
	}

	message, err := monitor.Report(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(message.Body, "Disk I/O: Read 0.50 MB/s, Write 0.25 MB/s\nNetwork: In 2.00 Mbps, Out 4.10 Mbps") {
		t.Fatalf("expected rates to exclude slow diskUsage time:\n%s", message.Body)
	}
}
