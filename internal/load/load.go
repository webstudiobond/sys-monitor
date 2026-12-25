// Package load detects sustained host overload from kernel metrics and renders a diagnostic report.
package load

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	defaultProcDir     = "/proc"
	sampleWindow       = time.Second
	failedUnitsTimeout = 10 * time.Second
	topProcessLimit    = 5
)

// Monitor decides whether the host is overloaded and builds the high load report.
type Monitor struct {
	pause     func(context.Context) error
	diskUsage func(string) (diskUsage, error)
	runner    cmdexec.Runner
	userNames func(int) string
	procDir   string
	server    string
	diskPaths []string
	threshold float64
	interval  time.Duration
	selfPID   int
}

// NewMonitor creates a monitor that reads kernel metrics from the host proc filesystem.
func NewMonitor(runner cmdexec.Runner, settings config.LoadConfig, diskPaths []string, serverName string) *Monitor {
	monitor := newMonitor(runner, settings, serverName, defaultProcDir)
	if len(diskPaths) > 0 {
		monitor.diskPaths = slices.Clone(diskPaths)
	}
	monitor.selfPID = os.Getpid()
	return monitor
}

func newMonitor(runner cmdexec.Runner, settings config.LoadConfig, serverName, procDir string) *Monitor {
	return &Monitor{
		pause:     pauseSampling,
		diskUsage: measureDisk,
		runner:    runner,
		userNames: systemUserName,
		procDir:   procDir,
		server:    serverName,
		diskPaths: []string{"/"},
		threshold: settings.Threshold,
		interval:  settings.CheckInterval,
	}
}

// Interval returns the delay between two consecutive checks.
func (m *Monitor) Interval() time.Duration {
	return m.interval
}

// Overloaded reports whether the host satisfies the alert rule: the one minute load average is
// above the threshold and, when the kernel exposes pressure stall information, some resource stalls
// both right now and over the last minute.
func (m *Monitor) Overloaded() (bool, error) {
	proc, err := openProc(m.procDir)
	if err != nil {
		return false, err
	}

	avg, err := readLoadAverage(proc)
	if err != nil {
		return false, errors.Join(err, proc.close())
	}
	overloaded := avg.exceeds(m.threshold) && readPressure(proc).confirms()
	slog.Debug("load average checked", "load1", avg.one, "threshold", m.threshold, "overloaded", overloaded)
	return overloaded, proc.close()
}

// Report samples the host for one second and renders the high load report regardless of the alert
// rule, which makes it suitable for a manual diagnostic run.
func (m *Monitor) Report(ctx context.Context) (message *notify.Message, err error) {
	proc, err := openProc(m.procDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, proc.close())
	}()

	load, err := readLoadAverage(proc)
	if err != nil {
		return nil, err
	}
	before, err := readCounters(proc)
	if err != nil {
		return nil, err
	}
	sampled := time.Now()
	if pauseErr := m.pause(ctx); pauseErr != nil {
		return nil, fmt.Errorf("wait for the second sample: %w", pauseErr)
	}
	after, err := readCounters(proc)
	if err != nil {
		return nil, err
	}
	elapsed := time.Since(sampled)
	memory, err := readMemory(proc)
	if err != nil {
		return nil, err
	}
	processes, self := m.readProcesses(proc, before, after, memory.totalKB)

	paths := m.diskPaths
	if len(paths) == 0 {
		paths = []string{"/"}
	}
	disks := make([]diskUsage, 0, len(paths))
	for _, mountPath := range paths {
		usage, usageErr := m.diskUsage(mountPath)
		if usageErr != nil {
			slog.Warn("filesystem usage is unavailable", "path", mountPath, "error", usageErr)
			disks = append(disks, diskUsage{path: mountPath})
			continue
		}
		disks = append(disks, usage)
	}
	unitsCtx, cancel := context.WithTimeout(ctx, failedUnitsTimeout)
	defer cancel()
	failed, unitsErr := failedUnits(unitsCtx, m.runner)
	if unitsErr != nil {
		slog.Warn("failed units are unavailable", "error", unitsErr)
	}

	return renderReport(m.server, &snapshot{
		processes: processes,
		self:      self,
		failed:    failed,
		at:        time.Now(),
		activity:  activityBetween(before, after, elapsed),
		disks:     disks,
		load:      load,
		memory:    memory,
		pressure:  readPressure(proc),
	}), nil
}

func pauseSampling(ctx context.Context) error {
	timer := time.NewTimer(sampleWindow)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("sampling window: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}
