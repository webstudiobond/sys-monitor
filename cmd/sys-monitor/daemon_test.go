package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/audit"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/load"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/oom"
	"github.com/webstudiobond/sys-monitor/internal/reboot"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func senderNames(senders []notify.Sender) []string {
	names := make([]string, 0, len(senders))
	for _, sender := range senders {
		names = append(names, sender.Name())
	}
	return names
}

func TestBuildSendersFollowsConfiguredChannels(t *testing.T) {
	t.Parallel()

	all := &config.Config{
		Channels: []config.ChannelConfig{
			{Name: "mx-ops-1", Type: config.ChannelTypeMatrix, Matrix: config.MatrixConfig{URL: "https://matrix-1.example.com", RoomID: "!room:example.com", AccessToken: "syt_x"}},
			{Name: "ntfy-load-1", Type: config.ChannelTypeNtfy, Ntfy: config.NtfyConfig{URL: "https://ntfy-1.example.org", Topic: "load_alerts"}},
			{Name: "ntfy-ssh-1", Type: config.ChannelTypeNtfy, Ntfy: config.NtfyConfig{URL: "https://ntfy-2.example.org", Topic: "ssh_alerts"}},
			{Name: "tg-fb-1", Type: config.ChannelTypeTelegram, Telegram: config.TelegramConfig{BotToken: lowEntropyToken, ChatID: "-1001"}},
		},
	}
	if got := senderNames(buildSenders(all)); !slices.Equal(got, []string{"mx-ops-1", "ntfy-load-1", "ntfy-ssh-1", "tg-fb-1"}) {
		t.Fatalf("expected every configured channel in order, got %q", got)
	}
	if got := buildSenders(&config.Config{}); len(got) != 0 {
		t.Fatalf("expected no sender without channels, got %q", senderNames(got))
	}
}

func TestBuildRoutingConvertsRules(t *testing.T) {
	t.Parallel()

	cfg := config.RoutingConfig{
		Default: &config.RouteRule{
			Channels: []string{"ntfy-load"},
			Escalate: &config.EscalationRule{After: 2, Window: 15 * time.Minute, Channels: []string{"mx-ops"}},
			Fallback: []string{"tg-fallback"},
		},
		Audit:       &config.RouteRule{Channels: []string{"ntfy-ssh"}},
		Disk:        &config.RouteRule{Channels: []string{"ntfy-disk"}},
		OOM:         &config.RouteRule{Channels: []string{"ntfy-oom"}},
		Reboot:      &config.RouteRule{Channels: []string{"ntfy-reboot"}},
		Healthcheck: &config.RouteRule{Channels: []string{"tg-backup"}},
	}
	got := buildRouting(cfg)
	if got.Default == nil || got.Default.Escalate == nil || got.Default.Escalate.After != 2 || !slices.Equal(got.Default.Fallback, []string{"tg-fallback"}) {
		t.Fatalf("unexpected default route: %+v", got.Default)
	}
	if got.ByCategory[notify.CategoryAudit] == nil || got.ByCategory[notify.CategoryDisk] == nil || got.ByCategory[notify.CategoryHealthcheck] == nil ||
		got.ByCategory[notify.CategoryLoad] != nil || got.ByCategory[notify.CategoryOOM] == nil || got.ByCategory[notify.CategoryReboot] == nil {
		t.Fatalf("unexpected category routes: %+v", got.ByCategory)
	}
}

func TestDefaultMonitorsReadTheHost(t *testing.T) {
	t.Parallel()

	loadMonitor := defaultLoadMonitor(nil, config.LoadConfig{}, []string{"/"}, "")
	diskMonitor := defaultDiskMonitor(config.DiskConfig{CheckInterval: 5 * time.Minute}, "")
	auditMonitor := defaultAuditMonitor(nil, nil, audit.Settings{})
	kernelMonitor := defaultKernelMonitor(nil, nil, kernel.Settings{}, oom.Settings{})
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
	if hostEnvironment(nil).statePath != audit.DefaultStatePath {
		t.Fatalf("expected the state of the systemd state directory, got %q", audit.DefaultStatePath)
	}
}

func TestKernelMonitorReportsOOMKillsThroughTheRealPipeline(t *testing.T) {
	t.Parallel()

	at := time.Now().Add(time.Hour)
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
		Monitor:    oomMonitor,
		Category:   notify.CategoryOOM,
	}, oom.Settings{ServerName: testServerName, Window: 15 * time.Minute})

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

func TestWatchLoadReportsOverloadedHost(t *testing.T) {
	t.Parallel()

	probe := &fakeLoadProbe{interval: 5 * time.Millisecond, overloaded: true, server: testServerName}
	sender := newRecordingSender()
	startLoadLoop(t, probe, sender, time.Hour, func() {})

	if message := sender.await(t); message.Title != "💥 High Load: "+testServerName || probe.reports.Load() != 1 {
		t.Fatalf("expected one high load report, got %q and %d reports", message.Title, probe.reports.Load())
	}
}

func TestWatchLoadSuppressesRepeatedAlertsDuringCooldown(t *testing.T) {
	t.Parallel()

	probe := &fakeLoadProbe{interval: 5 * time.Millisecond, overloaded: true, server: testServerName}
	sender := newRecordingSender()
	startLoadLoop(t, probe, sender, time.Hour, func() {})

	sender.await(t)
	sender.expectSilence(t)
	if probe.checks.Load() < 3 || probe.reports.Load() != 1 {
		t.Fatalf("expected repeated checks without repeated reports during cooldown, got %d checks and %d reports", probe.checks.Load(), probe.reports.Load())
	}
}

func TestLoadAlertGateBackoffAndFlapping(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 0, 0, 0, time.UTC)
	gate := loadAlertGate{base: time.Minute}
	if !gate.allow(now) {
		t.Fatal("expected the first overload alert to be allowed immediately")
	}

	wantDelays := []time.Duration{
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		maxLoadCooldown,
		maxLoadCooldown,
	}
	for index, want := range wantDelays {
		gate.recordSent(now)
		if got := gate.delay(); got != want {
			t.Fatalf("step %d: expected delay %s, got %s", index, want, got)
		}
		if gate.allow(now.Add(want - time.Second)) {
			t.Fatalf("step %d: expected alert before %s to be suppressed", index, want)
		}
		if !gate.allow(now.Add(want)) {
			t.Fatalf("step %d: expected alert at %s to be allowed", index, want)
		}
		now = now.Add(want)
	}

	if !gate.allow(gate.lastAlert.Add(-time.Second)) {
		t.Fatal("expected backward clock jump to avoid suppressing alerts")
	}

	gate.recordSent(now)
	gate.recordHealthy()
	if got := gate.delay(); got != time.Minute {
		t.Fatalf("expected healthy check to reset backoff to base cooldown %s, got %s", time.Minute, got)
	}
	if gate.allow(now.Add(30 * time.Second)) {
		t.Fatal("expected anti-flapping base cooldown to still apply right after recovery")
	}
	if !gate.allow(now.Add(time.Minute)) {
		t.Fatal("expected alert after base cooldown following recovery")
	}

	custom := loadAlertGate{base: 30 * time.Minute}
	for range 3 {
		custom.recordSent(now)
	}
	if got := custom.delay(); got != 30*time.Minute {
		t.Fatalf("expected base cooldown above ceiling to be preserved, got %s", got)
	}

	disabled := loadAlertGate{}
	disabled.recordSent(now)
	if !disabled.allow(now) || disabled.delay() != 0 {
		t.Fatalf("expected zero cooldown to disable suppression, got delay=%s", disabled.delay())
	}
}

func TestWatchLoadStaysSilentOnHealthyHost(t *testing.T) {
	t.Parallel()

	probe := &fakeLoadProbe{interval: 5 * time.Millisecond}
	sender := newRecordingSender()
	startLoadLoop(t, probe, sender, time.Minute, func() {})

	sender.expectSilence(t)
	if probe.checks.Load() == 0 || probe.reports.Load() != 0 {
		t.Fatalf("expected checks without reports, got %d checks and %d reports", probe.checks.Load(), probe.reports.Load())
	}
}

func TestWatchLoadSurvivesFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		probe        *fakeLoadProbe
		name         string
		wantAttempts int32
	}{
		{name: "unreadable load", probe: &fakeLoadProbe{overloadErr: errors.New("proc is gone")}},
		{name: "failing report", probe: &fakeLoadProbe{overloaded: true, reportErr: errors.New("proc is gone")}, wantAttempts: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.probe.interval = 5 * time.Millisecond
			sender := newRecordingSender()
			startLoadLoop(t, tc.probe, sender, time.Hour, func() {})

			sender.expectSilence(t)
			if tc.probe.reports.Load() < tc.wantAttempts || tc.probe.checks.Load() < 2 {
				t.Fatalf("expected the loop to keep checking, got %d checks and %d reports", tc.probe.checks.Load(), tc.probe.reports.Load())
			}
		})
	}
}

func TestWatchLoadSurvivesDeliveryFailure(t *testing.T) {
	t.Parallel()

	probe := &fakeLoadProbe{interval: 5 * time.Millisecond, overloaded: true}
	sender := newRecordingSender()
	sender.failures.Store(1)
	startLoadLoop(t, probe, sender, time.Hour, func() {})

	sender.await(t)
	if probe.reports.Load() < 2 {
		t.Fatalf("expected the failed delivery not to trigger cooldown, got %d reports", probe.reports.Load())
	}
}

func TestWatchLoadReportsProgressWhileIdle(t *testing.T) {
	t.Parallel()

	probe := &fakeLoadProbe{interval: time.Hour}
	sender := newRecordingSender()
	ticks := make(chan struct{}, 8)
	startLoadLoop(t, probe, sender, time.Minute, func() {
		select {
		case ticks <- struct{}{}:
		default:
		}
	})

	for range 3 {
		select {
		case <-ticks:
		case <-time.After(5 * time.Second):
			t.Fatal("expected the idle loop to keep reporting progress")
		}
	}
}

func TestRunDaemonStartsBothMonitorsAndNotifiesSystemd(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "")

	rig := newTestRig(t, testConfig())
	stop := rig.runUntilCanceled(t)

	rig.notify.await(t, "READY=1")
	select {
	case <-rig.audit.started:
	case <-time.After(5 * time.Second):
		t.Fatal("expected the audit monitor to start")
	}

	if rig.audit.settings.ServerName != testServerName || rig.audit.notifier == nil {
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
	t.Setenv("WATCHDOG_USEC", "20000")

	rig := newTestRig(t, testConfig())
	rig.runUntilCanceled(t)

	rig.notify.await(t, "WATCHDOG=1")
}

func TestRunDaemonWithholdsWatchdogPingsFromSilentMonitor(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "20000")

	rig := newTestRig(t, testConfig())
	rig.audit.progress = false
	rig.runUntilCanceled(t)

	rig.notify.await(t, "READY=1")
	time.Sleep(80 * time.Millisecond)
	if slices.Contains(rig.notify.recorded(), "WATCHDOG=1") {
		t.Fatalf("expected a silent monitor to withhold the watchdog pings, got %v", rig.notify.recorded())
	}
}

func TestRunDaemonStartsKernelMonitorOnlyWhenOOMIsEnabled(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "")

	enabled := newTestRig(t, testConfig())
	stop := enabled.runUntilCanceled(t)
	select {
	case <-enabled.kernel.started:
	case <-time.After(5 * time.Second):
		t.Fatal("expected the kernel journal monitor to start")
	}
	if enabled.kernel.settings.ServerName != testServerName || enabled.kernel.settings.StatePath != enabled.env.statePath ||
		enabled.kernel.settings.Monitor != oomMonitor || enabled.kernel.settings.Category != notify.CategoryOOM || enabled.kernel.notifier == nil {
		t.Fatalf("unexpected kernel journal monitor wiring: %+v", enabled.kernel)
	}
	if enabled.kernel.sink.ServerName != testServerName || enabled.kernel.sink.Window != 15*time.Minute {
		t.Fatalf("expected the OOM window to reach the sink: %+v", enabled.kernel.sink)
	}
	stop(t)

	settings := testConfig()
	settings.OOM = config.OOMConfig{}
	disabled := newTestRig(t, settings)
	stopDisabled := disabled.runUntilCanceled(t)
	disabled.notify.await(t, "READY=1")
	select {
	case <-disabled.kernel.started:
		t.Fatal("expected no kernel journal monitor while OOM monitoring is disabled")
	case <-time.After(80 * time.Millisecond):
	}
	stopDisabled(t)
}

func TestRunDaemonStartsRebootMonitorOnlyWhenEnabled(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "")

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
	t.Setenv("WATCHDOG_USEC", "")

	rig := newTestRig(t, testConfig())
	rig.env.newReboot = defaultRebootMonitor

	stop := rig.runUntilCanceled(t)
	rig.notify.await(t, "READY=1")
	assertSystemdHandshake(t, rig, stop)
}

func TestRunDaemonWithholdsWatchdogPingsFromSilentKernelMonitor(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "20000")

	rig := newTestRig(t, testConfig())
	rig.kernel.progress = false
	rig.runUntilCanceled(t)

	rig.notify.await(t, "READY=1")
	time.Sleep(80 * time.Millisecond)
	if slices.Contains(rig.notify.recorded(), "WATCHDOG=1") {
		t.Fatalf("expected a silent kernel stream to withhold the watchdog pings, got %v", rig.notify.recorded())
	}
}

func TestRunDaemonPingsTheWatchdogWithoutOOMMonitor(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "20000")

	settings := testConfig()
	settings.OOM = config.OOMConfig{}
	rig := newTestRig(t, settings)
	rig.runUntilCanceled(t)

	rig.notify.await(t, "WATCHDOG=1")
}

func TestRunWithDaemonFlagsStartsTheDaemon(t *testing.T) {
	for _, flag := range []string{"-d", "--daemon"} {
		t.Run(flag, func(t *testing.T) {
			t.Setenv("WATCHDOG_USEC", "")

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
	t.Setenv("WATCHDOG_USEC", "")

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

func TestRunDaemonStartsUnitMonitorOnlyWhenConfigured(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "")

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
			rig.notify.err = tc.notifyErr
			stop := rig.runUntilCanceled(t)

			rig.notify.await(t, "READY=1")
			assertSystemdHandshake(t, rig, stop)
		})
	}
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

func TestWatchDiskChecksImmediatelyAndOnEveryTick(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		interval time.Duration
		want     int32
	}{
		{name: "before the first tick", interval: time.Hour, want: 1},
		{name: "on every tick", interval: 5 * time.Millisecond, want: 3},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			probe := &fakeDiskProbe{interval: tc.interval}
			stop := startLoop(t, "disk loop", func(ctx context.Context) {
				watchDisk(ctx, probe, newRecordingSender(), time.Now)
			})

			awaitChecks(t, &probe.checks, tc.want)
			stop(t)
		})
	}
}

func TestWatchUnitsChecksImmediatelyAndOnEveryTick(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		interval time.Duration
		want     int32
	}{
		{name: "before the first tick", interval: time.Hour, want: 1},
		{name: "on every tick", interval: 5 * time.Millisecond, want: 3},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			probe := &fakeUnitProbe{interval: tc.interval}
			stop := startLoop(t, "unit loop", func(ctx context.Context) {
				watchUnits(ctx, probe, newRecordingSender(), time.Now)
			})

			awaitChecks(t, &probe.checks, tc.want)
			stop(t)
		})
	}
}
