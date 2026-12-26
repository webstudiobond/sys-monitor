package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/audit"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/load"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/ntp"
	"github.com/webstudiobond/sys-monitor/internal/oom"
	"github.com/webstudiobond/sys-monitor/internal/reboot"
	"github.com/webstudiobond/sys-monitor/internal/state"
	"github.com/webstudiobond/sys-monitor/internal/storage"
)

func TestDefaultMonitorsReadTheHost(t *testing.T) {
	t.Parallel()

	loadMonitor := defaultLoadMonitor(nil, config.LoadConfig{}, []string{"/"}, "")
	diskMonitor := defaultDiskMonitor(config.DiskConfig{CheckInterval: 5 * time.Minute}, "")
	auditMonitor := defaultAuditMonitor(nil, nil, audit.Settings{})
	kernelMonitor := defaultKernelMonitor(nil, nil, kernel.Settings{}, kernelConsumersFor(testConfig()))
	rebootMonitor := defaultRebootMonitor(nil, reboot.Settings{})
	if _, ok := loadMonitor.(*load.Monitor); !ok {
		t.Fatalf("expected the host load monitor, got %T", loadMonitor)
	}
	if _, ok := diskMonitor.(*load.DiskMonitor); !ok {
		t.Fatalf("expected the host disk monitor, got %T", diskMonitor)
	}
	if _, ok := auditMonitor.(*audit.Monitor); !ok {
		t.Fatalf("expected the host audit monitor, got %T", auditMonitor)
	}
	if _, ok := kernelMonitor.(*kernel.Monitor); !ok {
		t.Fatalf("expected the host kernel journal monitor, got %T", kernelMonitor)
	}
	if _, ok := rebootMonitor.(*reboot.Monitor); !ok {
		t.Fatalf("expected the host reboot monitor, got %T", rebootMonitor)
	}
	unitMonitor := defaultUnitMonitor(nil, config.UnitsConfig{CheckInterval: time.Minute, Watch: []string{"backup.service"}}, "", "")
	if _, ok := unitMonitor.(*load.UnitMonitor); !ok {
		t.Fatalf("expected the host unit monitor, got %T", unitMonitor)
	}
	if unitMonitor.Interval() != time.Minute || !unitMonitor.HasWatches() {
		t.Fatalf("expected the watched units and the interval to reach the unit monitor: %+v", unitMonitor)
	}
	modeMonitor := defaultMountModes(config.DiskConfig{
		Mounts:   []config.DiskMountConfig{{Path: sandboxMountAt(1)}},
		ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: 45 * time.Second},
	}, "", "")
	if _, ok := modeMonitor.(*load.MountModes); !ok {
		t.Fatalf("expected the host read-only remount monitor, got %T", modeMonitor)
	}
	if modeMonitor.Interval() != 45*time.Second || !modeMonitor.Active() {
		t.Fatalf("expected the interval and the watched mount to reach the read-only remount monitor: %+v", modeMonitor)
	}
	if hostEnvironment(nil).statePath != audit.DefaultStatePath {
		t.Fatalf("expected the state of the systemd state directory, got %q", audit.DefaultStatePath)
	}
}

func TestHostEnvironmentWiresNTP(t *testing.T) {
	t.Parallel()

	ntpMonitor := defaultNTPMonitor(config.NTPConfig{Enabled: true, CheckInterval: 2 * time.Minute, Grace: 5 * time.Minute, Cooldown: time.Hour}, "")
	if _, ok := ntpMonitor.(*ntp.Monitor); !ok {
		t.Fatalf("expected the host clock monitor, got %T", ntpMonitor)
	}
	if ntpMonitor.Interval() != 2*time.Minute {
		t.Fatalf("expected the configured interval to reach the clock monitor, got %s", ntpMonitor.Interval())
	}
	env := hostEnvironment(nil)
	if env.newNTP == nil || env.queryClock == nil {
		t.Fatal("expected the host environment to wire the clock monitor and status query")
	}
	pending := defaultPendingRebootMonitor(config.RebootRequiredConfig{Enabled: true, CheckInterval: 15 * time.Minute, Grace: time.Hour, Cooldown: 24 * time.Hour}, "", "")
	if _, ok := pending.(*reboot.PendingMonitor); !ok {
		t.Fatalf("expected the host pending reboot monitor, got %T", pending)
	}
	if pending.Interval() != 15*time.Minute {
		t.Fatalf("expected the configured interval to reach the pending reboot monitor, got %s", pending.Interval())
	}
	if env.newPendingReboot == nil {
		t.Fatal("expected the host environment to wire the pending reboot monitor")
	}
}

func TestKernelConsumersForFollowsTheSwitches(t *testing.T) {
	t.Parallel()

	settings := testConfig()
	want := kernelConsumers{
		OOM:     &oom.Settings{ServerName: testServerName, Window: 15 * time.Minute},
		Storage: &storage.Settings{ServerName: testServerName, Burst: 30 * time.Second, Cooldown: time.Hour},
	}
	got := kernelConsumersFor(settings)
	if got.OOM == nil || got.Storage == nil || *got.OOM != *want.OOM || *got.Storage != *want.Storage || !got.enabled() {
		t.Fatalf("expected every enabled monitor to consume the kernel journal: %+v", got)
	}

	settings.OOM = config.OOMConfig{}
	settings.Storage = config.StorageConfig{}
	if got := kernelConsumersFor(settings); got.enabled() {
		t.Fatalf("expected no consumer while both monitors are off, got %+v", got)
	}
}

func TestKernelMonitorReportsOOMKillsThroughTheRealPipeline(t *testing.T) {
	t.Parallel()

	at := time.Now()
	path := filepath.Join(t.TempDir(), "state.json")
	runner := &streamRunner{lines: []string{
		journalJSON(t, "s=k;i=1", at, "cache-node invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL), order=0, oom_score_adj=0"),
		journalJSON(t, "s=k;i=2", at, "oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=/system.slice/app-aaaa.scope,task_memcg=/system.slice/app-aaaa.scope/init.scope,task=worker,pid=501,uid=1000"),
		journalJSON(t, "s=k;i=3", at, "Memory cgroup out of memory: Killed process 501 (worker) total-vm:2202009kB, anon-rss:492032kB, file-rss:4884kB, shmem-rss:0kB, UID:1000 pgtables:192kB oom_score_adj:200"),
	}}
	sender := newRecordingSender()
	monitor := defaultKernelMonitor(runner, notify.NewDispatcher(notify.Routing{}, sender), kernel.Settings{
		ServerName: testServerName,
		StatePath:  path,
	}, kernelConsumers{OOM: &oom.Settings{ServerName: testServerName, Window: 15 * time.Minute}})

	stop := startLoop(t, "kernel monitor", func(ctx context.Context) {
		monitor.Run(ctx, func() {})
	})

	message := sender.await(t)
	if message.Category != notify.CategoryOOM || message.Title != "💀 OOM Kill: srv" ||
		!strings.Contains(message.Body, "Victim: worker (pid 501, uid 1000, oom_score_adj 200)\n") ||
		!strings.Contains(message.Body, "Scope: memory cgroup /system.slice/app-aaaa.scope\n") ||
		!strings.Contains(message.Body, "Task cgroup: /system.slice/app-aaaa.scope/init.scope\n") ||
		!strings.HasSuffix(message.Body, "Trigger: cache-node invoked oom-killer") {
		t.Fatalf("expected a detailed OOM alert, got %+v", message)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if current, err := state.Load(path); err == nil && current.KernelCursor == "s=k;i=3" {
			stop(t)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("expected the reported kill to advance the persisted kernel cursor")
}

func TestKernelMonitorFeedsEveryConsumerFromOneJournal(t *testing.T) {
	t.Parallel()

	at := time.Now().Add(time.Hour)
	path := filepath.Join(t.TempDir(), "state.json")
	runner := &streamRunner{lines: []string{
		journalJSON(t, "s=k;i=1", at, "I/O error, dev sdz, sector 2048 op 0x0:(read) flags 0x0 phys_seg 1 prio class 0"),
		journalJSON(t, "s=k;i=2", at, "cache-node invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL), order=0, oom_score_adj=0"),
		journalJSON(t, "s=k;i=3", at, "oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=/system.slice/app-aaaa.scope,task_memcg=/system.slice/app-aaaa.scope/init.scope,task=worker,pid=501,uid=1000"),
		journalJSON(t, "s=k;i=4", at, "Memory cgroup out of memory: Killed process 501 (worker) total-vm:2202009kB, anon-rss:492032kB, file-rss:4884kB, shmem-rss:0kB, UID:1000 pgtables:192kB oom_score_adj:200"),
	}}
	sender := newRecordingSender()
	monitor := defaultKernelMonitor(runner, notify.NewDispatcher(notify.Routing{}, sender), kernel.Settings{
		ServerName: testServerName,
		StatePath:  path,
	}, kernelConsumers{
		OOM:     &oom.Settings{ServerName: testServerName, Window: 15 * time.Minute},
		Storage: &storage.Settings{ServerName: testServerName, Cooldown: time.Hour},
	})

	stop := startLoop(t, "kernel monitor", func(ctx context.Context) {
		monitor.Run(ctx, func() {})
	})
	defer stop(t)

	storageReport := sender.await(t)
	wantBody := regexp.MustCompile(`^Time: \d{4}-\d\d-\d\d \d\d:\d\d:\d\d\n\nBlock I/O — sdz: 1 message, (\d\d:\d\d:\d\d) - (\d\d:\d\d:\d\d)\n  I/O error, dev sdz, sector 2048 op 0x0:\(read\) flags 0x0 phys_seg 1 prio class 0$`)
	stamps := wantBody.FindStringSubmatch(storageReport.Body)
	if storageReport.Category != notify.CategoryStorage || storageReport.Title != "🗄 Storage Error: srv" || stamps == nil || stamps[1] != stamps[2] {
		t.Fatalf("expected a storage error alert, got %+v", storageReport)
	}

	oomReport := sender.await(t)
	if oomReport.Category != notify.CategoryOOM || oomReport.Title != "💀 OOM Kill: srv" {
		t.Fatalf("expected the OOM kill to reach its own consumer, got %+v", oomReport)
	}
	if got := runner.sessions.Load(); got != 1 {
		t.Fatalf("expected one kernel journal stream for both consumers, got %d sessions", got)
	}
}

func TestRunDaemonStartsBothMonitorsAndNotifiesSystemd(t *testing.T) {
	rig := newTestRig(t, testConfig())
	stop := rig.runUntilCanceled(t)

	rig.notify.await(t, "READY=1")
	select {
	case <-rig.audit.started:
	case <-time.After(5 * time.Second):
		t.Fatal("expected the audit monitor to start")
	}

	if rig.audit.settings.ServerName != testServerName || rig.audit.settings.StatePath != rig.env.statePath || rig.audit.notifier == nil {
		t.Fatalf("unexpected audit monitor wiring: %+v", rig.audit)
	}
	if len(rig.audit.settings.Whitelist) != 1 || rig.audit.settings.RepeatWindow != 10*time.Minute {
		t.Fatalf("expected the whitelist and the repeat window to reach the audit monitor: %+v", rig.audit.settings)
	}
	if rig.load.settings != testSettings() || rig.load.server != testServerName {
		t.Fatalf("unexpected load monitor wiring: %+v", rig.load)
	}

	assertSystemdHandshake(t, rig, stop)
}

func TestRunDaemonFailsWithoutConfiguration(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.env.loadConfig = failedConfigLoad

	err := run(t.Context(), []string{"-d"}, io.Discard, io.Discard, rig.env)
	if err == nil || !strings.Contains(err.Error(), "load configuration: configuration is missing") {
		t.Fatalf("expected the configuration failure to surface, got %v", err)
	}
	if len(rig.notify.recorded()) != 0 {
		t.Fatalf("expected no systemd notification without a configuration, got %v", rig.notify.recorded())
	}
}

func TestRunDaemonPingsTheWatchdogWhileMonitorsProgress(t *testing.T) {
	rig := newTestRig(t, testConfig())
	rig.env.watchdogInterval = fastWatchdog
	rig.runUntilCanceled(t)

	rig.notify.await(t, "WATCHDOG=1")
}

func TestRunDaemonWithholdsWatchdogPingsFromSilentMonitor(t *testing.T) {
	rig := newTestRig(t, testConfig())
	rig.env.watchdogInterval = fastWatchdog
	rig.audit.progress = false
	rig.runUntilCanceled(t)

	rig.notify.await(t, "READY=1")
	time.Sleep(80 * time.Millisecond)
	if slices.Contains(rig.notify.recorded(), "WATCHDOG=1") {
		t.Fatalf("expected a silent monitor to withhold the watchdog pings, got %v", rig.notify.recorded())
	}
}

func TestRunDaemonStartsKernelMonitorForEveryEnabledConsumer(t *testing.T) {
	tests := []struct {
		name       string
		oom        bool
		storage    bool
		wantKernel bool
	}{
		{name: "both consumers", oom: true, storage: true, wantKernel: true},
		{name: "only OOM kills", oom: true, wantKernel: true},
		{name: "only storage errors", storage: true, wantKernel: true},
		{name: "nothing to consume"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := testConfig()
			settings.OOM.Enabled = tc.oom
			settings.Storage.Enabled = tc.storage
			rig := newTestRig(t, settings)
			stop := rig.runUntilCanceled(t)

			if tc.wantKernel {
				select {
				case <-rig.kernel.started:
				case <-time.After(5 * time.Second):
					t.Fatal("expected the kernel journal monitor to start")
				}
				if rig.kernel.settings.ServerName != testServerName || rig.kernel.settings.StatePath != rig.env.statePath || rig.kernel.notifier == nil {
					t.Fatalf("unexpected kernel journal monitor wiring: %+v", rig.kernel)
				}
			} else {
				rig.notify.await(t, "READY=1")
				select {
				case <-rig.kernel.started:
					t.Fatal("expected no kernel journal monitor without a consumer")
				case <-time.After(80 * time.Millisecond):
				}
			}
			stop(t)

			if (rig.kernel.consumers.OOM != nil) != tc.oom || (rig.kernel.consumers.Storage != nil) != tc.storage {
				t.Fatalf("expected only the enabled monitors to consume the kernel journal, got %+v", rig.kernel.consumers)
			}
		})
	}
}

func TestRunDaemonStartsRebootMonitorOnlyWhenEnabled(t *testing.T) {
	enabled := newTestRig(t, testConfig())
	stop := enabled.runUntilCanceled(t)
	select {
	case <-enabled.reboot.started:
	case <-time.After(5 * time.Second):
		t.Fatal("expected the reboot monitor to start")
	}
	if !enabled.reboot.observed.Load() || enabled.reboot.premature.Load() {
		t.Fatal("expected the running boot to be observed before the other monitors start")
	}
	if enabled.reboot.settings.ServerName != testServerName || enabled.reboot.settings.StatePath != enabled.env.statePath || enabled.reboot.notifier == nil {
		t.Fatalf("unexpected reboot monitor wiring: %+v", enabled.reboot)
	}
	stop(t)

	settings := testConfig()
	settings.Reboot = config.RebootConfig{}
	disabled := newTestRig(t, settings)
	stopDisabled := disabled.runUntilCanceled(t)
	disabled.notify.await(t, "READY=1")
	select {
	case <-disabled.reboot.started:
		t.Fatal("expected no reboot monitor while reboot reports are disabled")
	case <-time.After(80 * time.Millisecond):
	}
	if disabled.reboot.observed.Load() {
		t.Fatal("expected the running boot to stay unobserved while reboot reports are disabled")
	}
	stopDisabled(t)
}

func TestRunDaemonRunsTheHostRebootMonitor(t *testing.T) {
	rig := newTestRig(t, testConfig())
	rig.env.newReboot = defaultRebootMonitor

	stop := rig.runUntilCanceled(t)
	rig.notify.await(t, "READY=1")
	assertSystemdHandshake(t, rig, stop)
}

func TestRunDaemonWithholdsWatchdogPingsFromSilentKernelMonitor(t *testing.T) {
	tests := []struct {
		name    string
		oom     bool
		storage bool
	}{
		{name: "only OOM kills", oom: true},
		{name: "only storage errors", storage: true},
		{name: "both consumers", oom: true, storage: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := testConfig()
			settings.OOM.Enabled = tc.oom
			settings.Storage.Enabled = tc.storage
			rig := newTestRig(t, settings)
			rig.env.watchdogInterval = fastWatchdog
			rig.kernel.progress = false
			rig.runUntilCanceled(t)

			rig.notify.await(t, "READY=1")
			time.Sleep(80 * time.Millisecond)
			if slices.Contains(rig.notify.recorded(), "WATCHDOG=1") {
				t.Fatalf("expected a silent kernel stream to withhold the watchdog pings, got %v", rig.notify.recorded())
			}
		})
	}
}

func TestRunDaemonPingsTheWatchdogWithoutKernelConsumers(t *testing.T) {
	settings := testConfig()
	settings.OOM = config.OOMConfig{}
	settings.Storage = config.StorageConfig{}
	rig := newTestRig(t, settings)
	rig.env.watchdogInterval = fastWatchdog
	rig.runUntilCanceled(t)

	rig.notify.await(t, "WATCHDOG=1")
}

func TestRunWithDaemonFlagsStartsTheDaemon(t *testing.T) {
	for _, flag := range []string{"-d", "--daemon"} {
		t.Run(flag, func(t *testing.T) {
			rig := newTestRig(t, testConfig())
			rig.runUntilFlagged(t, flag)

			rig.notify.await(t, "READY=1")
			select {
			case <-rig.audit.started:
			case <-time.After(5 * time.Second):
				t.Fatal("expected the daemon to start the audit monitor")
			}
		})
	}
}

func TestRunWithoutArgumentsPrintsVersionAndUsage(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	assertRunResult(t, nil, rig, "", "", true)
	rig.sender.expectSilence(t)
	if len(rig.notify.recorded()) != 0 {
		t.Fatalf("expected no systemd notification when printing usage, got %v", rig.notify.recorded())
	}
}

func TestRunDaemonStartsDiskMonitorOnlyWhenAlertsConfigured(t *testing.T) {
	tests := []struct {
		name      string
		wantPaths []string
		mounts    []config.DiskMountConfig
		alerts    bool
	}{
		{name: "display only mounts", mounts: []config.DiskMountConfig{{Path: "/"}}},
		{
			name:      "space threshold",
			mounts:    []config.DiskMountConfig{{Path: "/", ThresholdPct: 85}, {Path: "/srv/docker"}},
			wantPaths: []string{"/", "/srv/docker"},
			alerts:    true,
		},
		{
			name:      "inode threshold only",
			mounts:    []config.DiskMountConfig{{Path: "/srv/files", InodeThresholdPct: 90}},
			wantPaths: []string{"/srv/files"},
			alerts:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Disk.Mounts = tc.mounts
			rig := newTestRig(t, cfg)
			rig.disk.alertOn = tc.alerts
			stop := rig.runUntilCanceled(t)

			if !tc.alerts {
				rig.notify.await(t, "READY=1")
				rig.sender.expectSilence(t)
				if rig.disk.checks.Load() != 0 {
					t.Fatalf("expected disk monitor not to run for display-only mounts, got %d checks", rig.disk.checks.Load())
				}
				stop(t)
				return
			}

			msg := rig.sender.await(t)
			if !rig.disk.hasAlerts {
				t.Fatalf("expected the configured thresholds %+v to enable the disk monitor", tc.mounts)
			}
			if msg.Category != notify.CategoryDisk || !slices.Equal(rig.load.diskPaths, tc.wantPaths) {
				t.Fatalf("expected disk alert and propagated mount paths, got msg=%+v paths=%v", msg, rig.load.diskPaths)
			}
			stop(t)
		})
	}
}

func TestRunDaemonStartsMountModesOnlyWhenActive(t *testing.T) {
	tests := []struct {
		name     string
		mounts   []config.DiskMountConfig
		readOnly config.ReadOnlyConfig
		want     bool
	}{
		{
			name:     "a mount that is writable by design",
			mounts:   []config.DiskMountConfig{{Path: "/", ReadOnly: true}, {Path: sandboxMountAt(1)}},
			readOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: 45 * time.Second},
			want:     true,
		},
		{name: "monitoring switched off", mounts: []config.DiskMountConfig{{Path: "/"}}},
		{
			name:     "only mounts declared read-only",
			mounts:   []config.DiskMountConfig{{Path: "/mnt/snapshot", ReadOnly: true}},
			readOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: 45 * time.Second},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := testConfig()
			settings.Disk.Mounts = tc.mounts
			settings.Disk.ReadOnly = tc.readOnly
			rig := newTestRig(t, settings)
			rig.modes.alertOn = tc.want
			stop := rig.runUntilCanceled(t)

			if !tc.want {
				rig.notify.await(t, "READY=1")
				rig.sender.expectSilence(t)
				if rig.modes.checks.Load() != 0 {
					t.Fatalf("expected the read-only remount monitor not to run, got %d checks", rig.modes.checks.Load())
				}
				stop(t)
				return
			}

			message := rig.sender.await(t)
			if message.Category != notify.CategoryStorage || message.Title != "🔒 Read-Only Filesystem: srv" {
				t.Fatalf("expected a read-only filesystem alert, got %+v", message)
			}
			if rig.modes.server != testServerName || rig.modes.statePath != rig.env.statePath || !rig.modes.active {
				t.Fatalf("unexpected read-only remount monitor wiring: %+v", rig.modes)
			}
			stop(t)
		})
	}
}

func TestRunDaemonStartsNTPMonitorOnlyWhenEnabled(t *testing.T) {
	tests := []struct {
		name string
		ntp  config.NTPConfig
		want bool
	}{
		{name: "clock sync disabled"},
		{
			name: "enabled",
			ntp:  config.NTPConfig{Enabled: true, CheckInterval: 5 * time.Minute, Grace: 10 * time.Minute, Cooldown: time.Hour},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := testConfig()
			settings.NTP = tc.ntp
			rig := newTestRig(t, settings)
			rig.ntp.alertOn = tc.want
			stop := rig.runUntilCanceled(t)

			if !tc.want {
				rig.notify.await(t, "READY=1")
				rig.sender.expectSilence(t)
				if rig.ntp.checks.Load() != 0 {
					t.Fatalf("expected the clock monitor not to run while disabled, got %d checks", rig.ntp.checks.Load())
				}
				stop(t)
				return
			}

			message := rig.sender.await(t)
			if message.Category != notify.CategoryNTP || message.Title != "🕐 Clock Unsynchronized: srv" {
				t.Fatalf("expected an unsynchronized clock alert, got %+v", message)
			}
			if rig.ntp.server != testServerName || rig.ntp.settings != tc.ntp {
				t.Fatalf("unexpected clock monitor wiring: %+v", rig.ntp)
			}
			stop(t)
		})
	}
}

func TestRunDaemonStartsPendingRebootMonitorOnlyWhenEnabled(t *testing.T) {
	tests := []struct {
		name     string
		required config.RebootRequiredConfig
		want     bool
	}{
		{name: "pending reboot disabled"},
		{
			name:     "pending reboot enabled",
			required: config.RebootRequiredConfig{Enabled: true, CheckInterval: 15 * time.Minute, Grace: time.Hour, Cooldown: 24 * time.Hour},
			want:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := testConfig()
			settings.Reboot.Required = tc.required
			rig := newTestRig(t, settings)
			rig.pending.alertOn = tc.want
			stop := rig.runUntilCanceled(t)

			if !tc.want {
				rig.notify.await(t, "READY=1")
				rig.sender.expectSilence(t)
				if rig.pending.checks.Load() != 0 {
					t.Fatalf("expected the pending reboot monitor not to run while disabled, got %d checks", rig.pending.checks.Load())
				}
				stop(t)
				return
			}

			message := rig.sender.await(t)
			if message.Category != notify.CategoryReboot || message.Title != "🔁 Reboot Required: srv" {
				t.Fatalf("expected a pending reboot alert, got %+v", message)
			}
			if rig.pending.server != testServerName || rig.pending.statePath != rig.env.statePath || rig.pending.settings != tc.required {
				t.Fatalf("unexpected pending reboot monitor wiring: %+v", rig.pending)
			}
			stop(t)
		})
	}
}

func TestRunDaemonLeavesHiddenMountsOutOfEveryMonitor(t *testing.T) {
	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	root := config.DiskMountConfig{Path: "/"}
	hiddenMount := config.DiskMountConfig{Path: sandboxMountAt(2), ThresholdPct: 85}
	declared := config.DiskMountConfig{Path: sandboxMountAt(3), ReadOnly: true}
	settings := testConfig()
	settings.ServerName = "sandbox.example.com"
	settings.Disk.Mounts = []config.DiskMountConfig{root, hiddenMount, declared}
	rig := newTestRig(t, settings)
	logs := captureLogs(t)
	var checked []string
	rig.env.hiddenMounts = func(paths []string) ([]string, error) {
		checked = paths
		return []string{hiddenMount.Path}, nil
	}
	rig.env.now = func() time.Time { return now }
	stop := rig.runUntilCanceled(t)

	message := rig.sender.await(t)
	want := "Alert Time: 2026-06-01 12:00:00\n\nThe systemd sandbox hides these configured mounts, so the daemon cannot measure them: " +
		hiddenMount.Path + ".\nAdd a systemd drop-in that exposes them; the README describes it."
	if message.Category != notify.CategoryHealthcheck || message.Title != "⚠ sys-monitor: sandbox.example.com" || message.Body != want {
		t.Fatalf("expected one alert about the hidden mounts, got %+v", message)
	}
	rig.sender.expectSilence(t)

	visible := []config.DiskMountConfig{root, declared}
	if !slices.Equal(checked, []string{root.Path, hiddenMount.Path, declared.Path}) {
		t.Fatalf("expected every configured mount to be checked, got %q", checked)
	}
	if !slices.Equal(rig.load.diskPaths, []string{root.Path, declared.Path}) {
		t.Fatalf("expected the hidden mount to stay out of the load report, got %q", rig.load.diskPaths)
	}
	if !slices.Equal(rig.disk.mounts, visible) {
		t.Fatalf("expected the hidden mount to stay out of the disk monitor, got %+v", rig.disk.mounts)
	}
	if !slices.Equal(rig.modes.settings.Mounts, visible) {
		t.Fatalf("expected the hidden mount to stay out of the read-only remount monitor, got %+v", rig.modes.settings.Mounts)
	}
	if !slices.Equal(settings.Disk.Mounts, []config.DiskMountConfig{root, hiddenMount, declared}) {
		t.Fatalf("expected the loaded configuration to stay untouched, got %+v", settings.Disk.Mounts)
	}
	if !strings.Contains(logs.String(), "the systemd sandbox hides configured mounts") {
		t.Fatalf("expected the hidden mounts to be logged as an error, got %q", logs.String())
	}
	stop(t)
}

func TestRunDaemonKeepsEveryMountWhenTheMountTableIsUnreadable(t *testing.T) {
	settings := testConfig()
	settings.Disk.Mounts = []config.DiskMountConfig{{Path: "/"}, {Path: sandboxMountAt(2), ThresholdPct: 85}}
	rig := newTestRig(t, settings)
	logs := captureLogs(t)
	rig.env.hiddenMounts = func([]string) ([]string, error) {
		return nil, errors.New("open mountinfo: permission denied")
	}
	rig.disk.alertOn = true
	stop := rig.runUntilCanceled(t)

	if message := rig.sender.await(t); message.Category != notify.CategoryDisk {
		t.Fatalf("expected the disk monitor to alert on the configured mount, got %+v", message)
	}
	if !slices.Equal(rig.load.diskPaths, []string{"/", sandboxMountAt(2)}) || !slices.Equal(rig.disk.mounts, settings.Disk.Mounts) {
		t.Fatalf("expected every configured mount to stay monitored, got %q and %+v", rig.load.diskPaths, rig.disk.mounts)
	}
	if !strings.Contains(logs.String(), "mount points cannot be checked for systemd placeholders") {
		t.Fatalf("expected the unreadable mount table to be logged, got %q", logs.String())
	}
	stop(t)
}

func TestRunDaemonKeepsRunningWhenTheHiddenMountsAlertCannotBeSent(t *testing.T) {
	settings := testConfig()
	settings.Disk.Mounts = []config.DiskMountConfig{{Path: "/"}, {Path: sandboxMountAt(2)}}
	rig := newTestRig(t, settings)
	logs := captureLogs(t)
	rig.env.hiddenMounts = func([]string) ([]string, error) {
		return []string{sandboxMountAt(2)}, nil
	}
	rig.sender.failures.Store(1)
	stop := rig.runUntilCanceled(t)

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), "hidden mounts alert cannot be delivered") {
		if time.Now().After(deadline) {
			t.Fatalf("expected the failed alert to be logged, got %q", logs.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	assertSystemdHandshake(t, rig, stop)
	if !slices.Equal(rig.load.diskPaths, []string{"/"}) {
		t.Fatalf("expected the hidden mount to stay out of the load report, got %q", rig.load.diskPaths)
	}
}

func TestRunDaemonStartsUnitMonitorOnlyWhenConfigured(t *testing.T) {
	noUnitsRig := newTestRig(t, testConfig())
	stop := noUnitsRig.runUntilCanceled(t)
	noUnitsRig.notify.await(t, "READY=1")
	noUnitsRig.sender.expectSilence(t)
	if noUnitsRig.units.checks.Load() != 0 {
		t.Fatalf("expected unit monitor not to run when watch is empty, got %d checks", noUnitsRig.units.checks.Load())
	}
	stop(t)

	unitsCfg := testConfig()
	unitsCfg.Units.Watch = []string{"backup-daemon.service", "queue-runner.service"}
	unitsCfg.Units.CheckInterval = 5 * time.Millisecond
	unitsCfg.Routing.Units = &config.RouteRule{Channels: []string{"recording"}}
	unitsRig := newTestRig(t, unitsCfg)
	unitsRig.units.alertOn = true
	stopUnits := unitsRig.runUntilCanceled(t)
	msg := unitsRig.sender.await(t)
	if msg.Category != notify.CategoryUnits || !slices.Equal(unitsRig.units.watch, []string{"backup-daemon.service", "queue-runner.service"}) {
		t.Fatalf("expected units alert and watched list, got msg=%+v watch=%v", msg, unitsRig.units.watch)
	}
	if unitsRig.units.statePath != unitsRig.env.statePath {
		t.Fatalf("expected state path %q, got %q", unitsRig.env.statePath, unitsRig.units.statePath)
	}
	stopUnits(t)
}

func TestRunDaemonToleratesBrokenSystemdIntegration(t *testing.T) {
	tests := []struct {
		notifyErr error
		name      string
		watchdog  string
	}{
		{name: "malformed watchdog timeout", watchdog: "soon"},
		{name: "unreachable notify socket", notifyErr: errSocketClosed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WATCHDOG_USEC", tc.watchdog)

			rig := newTestRig(t, testConfig())
			rig.env.watchdogInterval = watchdogInterval
			rig.notify.err = tc.notifyErr
			stop := rig.runUntilCanceled(t)

			rig.notify.await(t, "READY=1")
			assertSystemdHandshake(t, rig, stop)
		})
	}
}

func TestRunDaemonNotifiesStoppingBeforeMonitorsDrain(t *testing.T) {
	rig := newTestRig(t, testConfig())
	held := &heldAuditRun{release: make(chan struct{})}
	rig.env.newAudit = auditFactory(held)

	cancels := make(chan context.CancelFunc, 1)
	stop := startLoop(t, "daemon", func(parent context.Context) {
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		cancels <- cancel
		if err := runDaemon(ctx, rig.env); err != nil {
			t.Errorf("runDaemon returned %v", err)
		}
	})
	release := sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(release)
	cancel := <-cancels

	rig.notify.await(t, "READY=1")
	cancel()
	rig.notify.await(t, "STOPPING=1")
	release()
	assertSystemdHandshake(t, rig, stop)
}

func TestHostEnvironmentValidatesWatchedUnitsThroughTheRunner(t *testing.T) {
	t.Parallel()

	env := hostEnvironment(loadedUnitsRunner{})
	for _, units := range [][]string{nil, {"backup.service", "queue.service"}} {
		if err := env.validateUnits(t.Context(), units); err != nil {
			t.Fatalf("expected units %v to validate through the runner, got %v", units, err)
		}
	}
}

func TestWatchProbeChecksImmediatelyAndOnEveryTick(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		interval time.Duration
		want     int32
	}{
		{name: "before the first tick", interval: time.Hour, want: 1},
		{name: "on every tick", interval: 5 * time.Millisecond, want: 3},
	}

	probes := []struct {
		create func(time.Duration) (periodicProbe, *atomic.Int32)
		name   string
	}{
		{name: "disk space", create: func(interval time.Duration) (periodicProbe, *atomic.Int32) {
			probe := &fakeDiskProbe{interval: interval}
			return probe, &probe.checks
		}},
		{name: "watched units", create: func(interval time.Duration) (periodicProbe, *atomic.Int32) {
			probe := &fakeUnitProbe{interval: interval}
			return probe, &probe.checks
		}},
		{name: "read-only filesystems", create: func(interval time.Duration) (periodicProbe, *atomic.Int32) {
			probe := &fakeModeProbe{interval: interval}
			return probe, &probe.checks
		}},
		{name: "clock synchronization", create: func(interval time.Duration) (periodicProbe, *atomic.Int32) {
			probe := &fakeNTPProbe{interval: interval}
			return probe, &probe.checks
		}},
		{name: "reboot required", create: func(interval time.Duration) (periodicProbe, *atomic.Int32) {
			probe := &fakePendingRebootProbe{interval: interval}
			return probe, &probe.checks
		}},
	}

	for _, probe := range probes {
		for _, tc := range tests {
			t.Run(probe.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				periodic, checks := probe.create(tc.interval)
				stop := startLoop(t, probe.name+" loop", func(ctx context.Context) {
					watchProbe(ctx, periodic, newRecordingSender(), time.Now)
				})

				awaitChecks(t, checks, tc.want)
				stop(t)
			})
		}
	}
}

func TestWatchProbeExitsWithoutCheckingWhenCanceledOrNonPositiveInterval(t *testing.T) {
	t.Parallel()

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	canceledProbe := &fakeDiskProbe{interval: time.Second}
	watchProbe(canceled, canceledProbe, newRecordingSender(), time.Now)
	if canceledProbe.checks.Load() != 0 {
		t.Fatalf("expected canceled watchProbe not to run check, got %d", canceledProbe.checks.Load())
	}

	for _, interval := range []time.Duration{0, -time.Second} {
		probe := &fakeDiskProbe{interval: interval}
		watchProbe(t.Context(), probe, newRecordingSender(), time.Now)
		if probe.checks.Load() != 0 {
			t.Fatalf("expected non-positive interval %s not to run check, got %d", interval, probe.checks.Load())
		}
	}
}
