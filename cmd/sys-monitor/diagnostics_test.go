package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/ntp"
)

func TestRunConfigCmdSummarizesConfiguration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		wantOut    string
		wantErrOut string
		warnings   []string
		mounts     []config.DiskMountConfig
	}{
		{
			name:   "display only mount",
			mounts: []config.DiskMountConfig{{Path: "/"}},
			wantOut: `configuration is valid
  server name:    srv
  channels:       recording
  load threshold: 4.50
  check interval: 25s
  load cooldown:  1m0s
  disk mounts:    / (display only)
  read-only fs:   on, every 30s
  watched units:  none
  unit restarts:  off
  repeat window:  10m0s
  whitelist:      1 rule(s)
  oom monitoring: on, window 15m0s
  reboot alerts:  on
  reboot needed:  off
  storage errors: on, burst 30s, cooldown 1h0m0s
  clock sync:     off
`,
		},
		{
			name:       "inode threshold on a mount without inode count",
			mounts:     []config.DiskMountConfig{{Path: "/", ThresholdPct: 85}, {Path: "/boot/efi", InodeThresholdPct: 95}},
			warnings:   []string{"/boot/efi"},
			wantErrOut: "warning: /boot/efi does not report inode counts; inode_threshold_pct is ignored\n",
			wantOut: `configuration is valid
  server name:    srv
  channels:       recording
  load threshold: 4.50
  check interval: 25s
  load cooldown:  1m0s
  disk mounts:    / (>=85%), /boot/efi (inodes >=95%)
  read-only fs:   on, every 30s
  watched units:  none
  unit restarts:  off
  repeat window:  10m0s
  whitelist:      1 rule(s)
  oom monitoring: on, window 15m0s
  reboot alerts:  on
  reboot needed:  off
  storage errors: on, burst 30s, cooldown 1h0m0s
  clock sync:     off
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.Disk.Mounts = tc.mounts
			rig := newTestRig(t, settings)
			var checked []config.DiskMountConfig
			rig.env.inodeWarnings = func(mounts []config.DiskMountConfig) []string {
				checked = mounts
				return tc.warnings
			}

			var out, errOut strings.Builder
			if err := runConfigCmd(t.Context(), []string{"validate"}, &out, &errOut, rig.env); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if out.String() != tc.wantOut || errOut.String() != tc.wantErrOut {
				t.Fatalf("unexpected summary:\n%s\nstderr:\n%s", out.String(), errOut.String())
			}
			if !slices.Equal(checked, tc.mounts) {
				t.Fatalf("expected every configured mount to be checked, got %+v", checked)
			}
		})
	}
}

func TestRunConfigCmdReportsDisabledWindows(t *testing.T) {
	t.Parallel()

	settings := testConfig()
	settings.Load.Cooldown = 0
	settings.Audit.RepeatWindow = 0
	settings.Disk.Mounts = []config.DiskMountConfig{{Path: "/", ThresholdPct: 85}, {Path: "/home"}}
	settings.Units.Watch = []string{"snapshot.service", "metrics.service"}
	settings.OOM = config.OOMConfig{Enabled: true}
	rig := newTestRig(t, settings)

	got := captureOutput(t, func(out io.Writer) error {
		return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
	})
	if !strings.Contains(got, "  load cooldown:  off\n") || !strings.Contains(got, "  repeat window:  off\n") ||
		!strings.Contains(got, "  oom monitoring: on, every kill on its own\n") ||
		!strings.Contains(got, "  disk mounts:    / (>=85%), /home (display only)\n") ||
		!strings.Contains(got, "  watched units:  snapshot.service, metrics.service\n") {
		t.Fatalf("expected disabled windows, disk mounts, and watched units summary, got %q", got)
	}
}

func TestRunConfigCmdReportsDisabledOOMMonitoring(t *testing.T) {
	t.Parallel()

	settings := testConfig()
	settings.OOM = config.OOMConfig{}
	rig := newTestRig(t, settings)

	got := captureOutput(t, func(out io.Writer) error {
		return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
	})
	if !strings.Contains(got, "  oom monitoring: off\n") {
		t.Fatalf("expected OOM monitoring to be reported as off, got %q", got)
	}
}

func TestRunConfigCmdReportsDisabledRebootReports(t *testing.T) {
	t.Parallel()

	settings := testConfig()
	settings.Reboot = config.RebootConfig{}
	rig := newTestRig(t, settings)

	got := captureOutput(t, func(out io.Writer) error {
		return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
	})
	if !strings.Contains(got, "  reboot alerts:  off\n") {
		t.Fatalf("expected reboot reports to be reported as off, got %q", got)
	}
}

func TestRunConfigCmdSummarisesUnitRestarts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		want  string
		units config.UnitsConfig
	}{
		{name: "no watched units", want: "  unit restarts:  off\n"},
		{
			name:  "restarts disabled",
			want:  "  unit restarts:  off\n",
			units: config.UnitsConfig{Watch: []string{"app.service"}, Restarts: config.UnitRestartsConfig{Threshold: 3, Window: 15 * time.Minute, Cooldown: time.Hour}},
		},
		{
			name:  "restarts enabled",
			want:  "  unit restarts:  on, >=3 in 15m0s, cooldown 1h0m0s\n",
			units: config.UnitsConfig{Watch: []string{"app.service"}, Restarts: config.UnitRestartsConfig{Enabled: true, Threshold: 3, Window: 15 * time.Minute, Cooldown: time.Hour}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.Units = tc.units
			rig := newTestRig(t, settings)

			got := captureOutput(t, func(out io.Writer) error {
				return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
			})
			if !strings.Contains(got, tc.want) {
				t.Fatalf("expected the summary to contain %q, got %q", tc.want, got)
			}
		})
	}
}

func TestRunConfigCmdSummarisesRebootRequired(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		want     string
		required config.RebootRequiredConfig
	}{
		{name: "reboot required off", want: "  reboot needed:  off\n"},
		{
			name:     "with reminder cooldown",
			want:     "  reboot needed:  on, every 15m0s, grace 1h0m0s, remind every 24h0m0s\n",
			required: config.RebootRequiredConfig{Enabled: true, CheckInterval: 15 * time.Minute, Grace: time.Hour, Cooldown: 24 * time.Hour},
		},
		{
			name:     "once per boot",
			want:     "  reboot needed:  on, every 30m0s, grace 0s, once per boot\n",
			required: config.RebootRequiredConfig{Enabled: true, CheckInterval: 30 * time.Minute},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.Reboot.Required = tc.required
			rig := newTestRig(t, settings)

			got := captureOutput(t, func(out io.Writer) error {
				return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
			})
			if !strings.Contains(got, tc.want) {
				t.Fatalf("expected the summary to contain %q, got %q", tc.want, got)
			}
		})
	}
}

func TestRunConfigCmdSummarisesStorageErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		want    string
		storage config.StorageConfig
	}{
		{
			name:    "custom timings",
			want:    "  storage errors: on, burst 5m0s, cooldown 24h0m0s\n",
			storage: config.StorageConfig{Enabled: true, Burst: 5 * time.Minute, Cooldown: 24 * time.Hour},
		},
		{
			name:    "first error at once",
			want:    "  storage errors: on, first error at once, cooldown 30m0s\n",
			storage: config.StorageConfig{Enabled: true, Cooldown: 30 * time.Minute},
		},
		{
			name:    "switched off",
			want:    "  storage errors: off\n",
			storage: config.StorageConfig{Burst: 30 * time.Second, Cooldown: time.Hour},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.Storage = tc.storage
			rig := newTestRig(t, settings)

			got := captureOutput(t, func(out io.Writer) error {
				return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
			})
			if !strings.Contains(got, tc.want) {
				t.Fatalf("expected the summary to contain %q, got %q", tc.want, got)
			}
		})
	}
}

func TestRunConfigCmdSummarisesClockSync(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want string
		ntp  config.NTPConfig
	}{
		{
			name: "clock sync off",
			want: "  clock sync:     off\n",
		},
		{
			name: "with cooldown",
			want: "  clock sync:     on, every 5m0s, grace 10m0s, cooldown 1h0m0s\n",
			ntp:  config.NTPConfig{Enabled: true, CheckInterval: 5 * time.Minute, Grace: 10 * time.Minute, Cooldown: time.Hour},
		},
		{
			name: "once per episode",
			want: "  clock sync:     on, every 2m0s, grace 0s, once per episode\n",
			ntp:  config.NTPConfig{Enabled: true, CheckInterval: 2 * time.Minute},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.NTP = tc.ntp
			rig := newTestRig(t, settings)

			got := captureOutput(t, func(out io.Writer) error {
				return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
			})
			if !strings.Contains(got, tc.want) {
				t.Fatalf("expected the summary to contain %q, got %q", tc.want, got)
			}
		})
	}
}

func TestRunConfigCmdChecksClockSynchronization(t *testing.T) {
	t.Parallel()

	tests := []struct {
		queryErr   error
		name       string
		wantErrOut string
		status     ntp.Status
		enabled    bool
		wantQuery  bool
	}{
		{name: "disabled skips the bus query"},
		{name: "synchronized clock stays quiet", enabled: true, wantQuery: true, status: ntp.Status{Synchronized: true}},
		{
			name:       "unsynchronized with NTP enabled warns",
			enabled:    true,
			wantQuery:  true,
			status:     ntp.Status{NTPEnabled: true},
			wantErrOut: "warning: system clock is currently not synchronized\n",
		},
		{
			name:       "unsynchronized without NTP warns",
			enabled:    true,
			wantQuery:  true,
			wantErrOut: "warning: system clock is not synchronized and no NTP client is enabled on this host\n",
		},
		{
			name:       "query error warns without failing",
			enabled:    true,
			wantQuery:  true,
			queryErr:   errors.New("bus unavailable"),
			wantErrOut: "warning: clock synchronization cannot be queried: bus unavailable\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.NTP = config.NTPConfig{Enabled: tc.enabled, CheckInterval: 5 * time.Minute, Grace: 10 * time.Minute, Cooldown: time.Hour}
			rig := newTestRig(t, settings)
			queried := false
			rig.env.queryClock = func(context.Context) (ntp.Status, error) {
				queried = true
				return tc.status, tc.queryErr
			}

			var errOut strings.Builder
			if err := runConfigValidateCmd(t.Context(), nil, io.Discard, &errOut, rig.env); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if queried != tc.wantQuery {
				t.Fatalf("expected queried=%v, got %v", tc.wantQuery, queried)
			}
			if errOut.String() != tc.wantErrOut {
				t.Fatalf("expected stderr %q, got %q", tc.wantErrOut, errOut.String())
			}
		})
	}
}

func TestRunConfigCmdSummarisesReadOnlyMonitoring(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		want     string
		readOnly config.ReadOnlyConfig
	}{
		{
			name:     "default interval",
			want:     "  read-only fs:   on, every 30s\n",
			readOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: 30 * time.Second},
		},
		{
			name:     "custom interval",
			want:     "  read-only fs:   on, every 1h0m0s\n",
			readOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: time.Hour},
		},
		{
			name:     "switched off",
			want:     "  read-only fs:   off\n",
			readOnly: config.ReadOnlyConfig{CheckInterval: 30 * time.Second},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.Disk.ReadOnly = tc.readOnly
			rig := newTestRig(t, settings)

			got := captureOutput(t, func(out io.Writer) error {
				return runConfigValidateCmd(t.Context(), nil, out, io.Discard, rig.env)
			})
			if !strings.Contains(got, tc.want) {
				t.Fatalf("expected the summary to contain %q, got %q", tc.want, got)
			}
		})
	}
}

func TestRunConfigCmdWarnsAboutMountsUnderMaskedPaths(t *testing.T) {
	t.Parallel()

	settings := testConfig()
	settings.Disk.Mounts = []config.DiskMountConfig{{Path: "/"}, {Path: sandboxMountAt(2), ReadOnly: true}, {Path: sandboxMountAt(3)}}
	rig := newTestRig(t, settings)
	rig.env.maskedMounts = func(paths []string) []string {
		return paths[1:]
	}
	var checked []config.DiskMountConfig
	rig.env.inodeWarnings = func(mounts []config.DiskMountConfig) []string {
		checked = mounts
		return []string{sandboxMountAt(3)}
	}

	var out, errOut strings.Builder
	if err := runConfigValidateCmd(t.Context(), nil, &out, &errOut, rig.env); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantErr := "warning: " + sandboxMountAt(2) + " is under a path hidden by the systemd sandbox unless a drop-in exposes it\n" +
		"warning: " + sandboxMountAt(3) + " is under a path hidden by the systemd sandbox unless a drop-in exposes it\n" +
		"warning: " + sandboxMountAt(3) + " does not report inode counts; inode_threshold_pct is ignored\n"
	if errOut.String() != wantErr {
		t.Fatalf("unexpected warnings:\n%s", errOut.String())
	}
	if !strings.Contains(out.String(), "  disk mounts:    / (display only), "+sandboxMountAt(2)+" (read-only), "+sandboxMountAt(3)+" (display only)\n") {
		t.Fatalf("expected the declared read-only mount to be marked, got %q", out.String())
	}
	if !slices.Equal(checked, settings.Disk.Mounts) {
		t.Fatalf("expected every configured mount to reach the inode warnings, got %+v", checked)
	}
}

func TestRunConfigCmdRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.env.loadConfig = failedConfigLoad

	err := runConfigValidateCmd(t.Context(), nil, io.Discard, io.Discard, rig.env)
	if err == nil || !strings.Contains(err.Error(), "configuration is invalid: configuration is missing") {
		t.Fatalf("expected the configuration failure to surface, got %v", err)
	}

	rig = newTestRig(t, testConfig())
	rig.env.validateMounts = func([]string) error {
		return errors.New(`disk mount "/hom" is not an active mountpoint`)
	}
	err = runConfigValidateCmd(t.Context(), nil, io.Discard, io.Discard, rig.env)
	if err == nil || !strings.Contains(err.Error(), `configuration is invalid: disk mount "/hom"`) {
		t.Fatalf("expected mountpoint validation error to surface, got %v", err)
	}

	rig = newTestRig(t, testConfig())
	rig.env.validateUnits = func(context.Context, []string) error {
		return errors.New(`watched unit "typo.service" is not found`)
	}
	err = runConfigValidateCmd(t.Context(), nil, io.Discard, io.Discard, rig.env)
	if err == nil || !strings.Contains(err.Error(), `configuration is invalid: watched unit "typo.service"`) {
		t.Fatalf("expected watched unit validation error to surface, got %v", err)
	}
}

func TestFormatDiskMounts(t *testing.T) {
	t.Parallel()

	mounts := []config.DiskMountConfig{
		{Path: "/", ThresholdPct: 85, InodeThresholdPct: 90},
		{Path: "/home", ThresholdPct: 85},
		{Path: "/mnt/usb", InodeThresholdPct: 95},
		{Path: "/var"},
		{Path: "/mnt/snapshot", ReadOnly: true},
		{Path: "/mnt/archive", ThresholdPct: 95, ReadOnly: true},
	}
	want := "/ (>=85%, inodes >=90%), /home (>=85%), /mnt/usb (inodes >=95%), /var (display only), /mnt/snapshot (read-only), " +
		"/mnt/archive (>=95%, read-only)"
	if got := formatDiskMounts(config.DiskConfig{Mounts: mounts}); got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

func TestDiagnosticCommandsHelpAndArguments(t *testing.T) {
	t.Parallel()

	commands := []struct {
		run  func(context.Context, []string, io.Writer, *environment) error
		name string
	}{
		{name: "config validate", run: func(ctx context.Context, args []string, out io.Writer, env *environment) error {
			return runConfigValidateCmd(ctx, args, out, io.Discard, env)
		}},
		{name: "test-notify", run: runTestNotifyCmd},
		{name: "healthcheck", run: runHealthcheckCmd},
	}

	for _, tc := range commands {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rig := newTestRig(t, testConfig())
			for _, flag := range []string{"-h", "--help"} {
				got := captureOutput(t, func(out io.Writer) error {
					return tc.run(t.Context(), []string{flag}, out, rig.env)
				})
				if !hasUsageOutput(got) {
					t.Fatalf("expected the usage for %s, got %q", flag, got)
				}
			}

			err := tc.run(t.Context(), []string{"extra"}, io.Discard, rig.env)
			if err == nil || !strings.Contains(err.Error(), tc.name+" does not accept arguments") {
				t.Fatalf("expected the unexpected argument to surface, got %v", err)
			}
			if rig.load.reports.Load() != 0 || len(rig.sender.sent) != 0 {
				t.Fatalf("expected nothing to be sent, got %d reports and %d notifications", rig.load.reports.Load(), len(rig.sender.sent))
			}
		})
	}
}

func TestRunTestNotifyDeliversTheReport(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())

	got := captureOutput(t, func(out io.Writer) error {
		return runTestNotifyCmd(t.Context(), nil, out, rig.env)
	})
	if message := rig.sender.await(t); message.Title != "🧪 Test High Load: srv" {
		t.Fatalf("expected the report to be marked as a test, got %q", message.Title)
	}
	if rig.load.reports.Load() != 1 || rig.load.checks.Load() != 0 {
		t.Fatalf("expected the report to bypass the alert rule, got %+v", rig.load)
	}
	if want := "test notification delivered to recording\n"; got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

func TestRunTestNotifyFailsWithoutReport(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.load.reportErr = errors.New("proc is unreadable")

	err := runTestNotifyCmd(t.Context(), nil, io.Discard, rig.env)
	if err == nil || !strings.Contains(err.Error(), "build high load report: proc is unreadable") {
		t.Fatalf("expected the report failure to surface, got %v", err)
	}
	rig.sender.expectSilence(t)
}

func TestRunTestNotifyFailsWithoutConfiguration(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.env.loadConfig = failedConfigLoad

	err := runTestNotifyCmd(t.Context(), nil, io.Discard, rig.env)
	if err == nil || !strings.Contains(err.Error(), "load configuration: configuration is missing") {
		t.Fatalf("expected the configuration failure to surface, got %v", err)
	}
	rig.sender.expectSilence(t)
}

func TestRunTestNotifyFailsWhenDeliveryFails(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.sender.failures.Store(1)

	err := runTestNotifyCmd(t.Context(), nil, io.Discard, rig.env)
	if !errors.Is(err, errChannelDown) || !strings.Contains(err.Error(), "send test notification") {
		t.Fatalf("expected the delivery failure to surface, got %v", err)
	}
}

func TestRunTestNotifyChecksEveryChannelDespiteRouting(t *testing.T) {
	t.Parallel()

	primary := newRecordingSender()
	backup := newRecordingSender()
	settings := testConfig()
	settings.Routing = config.RoutingConfig{
		Default: &config.RouteRule{Channels: []string{"primary"}},
	}
	rig := newTestRig(t, settings)
	rig.env.senders = func(*config.Config) []notify.Sender {
		return []notify.Sender{
			namedRecordingSender{name: "primary", inner: primary},
			namedRecordingSender{name: "backup", inner: backup},
		}
	}

	if err := runTestNotifyCmd(t.Context(), nil, io.Discard, rig.env); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	primary.await(t)
	backup.await(t)
}

type namedRecordingSender struct {
	inner *recordingSender
	name  string
}

func (s namedRecordingSender) Name() string {
	return s.name
}

func (s namedRecordingSender) Send(ctx context.Context, msg notify.Message) error {
	return s.inner.Send(ctx, msg)
}

func TestRunHealthcheckAcceptsFreshHeartbeat(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.seedState(t, time.Now().Add(-time.Minute))

	got := captureOutput(t, func(out io.Writer) error {
		return runHealthcheckCmd(t.Context(), nil, out, rig.env)
	})
	if !strings.HasPrefix(got, "daemon heartbeat is fresh, saved at ") {
		t.Fatalf("expected the fresh heartbeat to be reported, got %q", got)
	}
	rig.sender.expectSilence(t)
}

func TestRunHealthcheckAcceptsFutureHeartbeat(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.seedState(t, time.Now().Add(time.Hour))

	if err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env); err != nil {
		t.Fatalf("a clock that moved backwards must not raise an alert: %v", err)
	}
	rig.sender.expectSilence(t)
}

func TestRunHealthcheckAlertsOnStaleHeartbeat(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	stale := time.Now().Add(-10 * time.Minute)
	rig.seedState(t, stale)
	rig.env.now = func() time.Time { return stale.Add(10 * time.Minute) }

	got := captureOutput(t, func(out io.Writer) error {
		return runHealthcheckCmd(t.Context(), nil, out, rig.env)
	})
	if want := "daemon heartbeat is stale, alert delivered\n"; got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
	if message := rig.sender.await(t); message.Title != "⚠ sys-monitor: srv" || !strings.Contains(message.Body, "has not reported for 10m0s") {
		t.Fatalf("unexpected alert %q:\n%s", message.Title, message.Body)
	}
}

func TestRunHealthcheckAlertsWhenDaemonNeverReported(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())

	if err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if message := rig.sender.await(t); !strings.Contains(message.Body, "has never reported a heartbeat.") {
		t.Fatalf("expected the missing heartbeat to be reported, got %q", message.Body)
	}
}

func TestRunHealthcheckAlertsWhenStateDirectoryMissing(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.env.statePath = filepath.Join(t.TempDir(), "absent", "state.json")

	if err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if message := rig.sender.await(t); !strings.Contains(message.Body, "has never reported a heartbeat.") {
		t.Fatalf("expected the missing heartbeat alert, got %q", message.Body)
	}
}

func TestRunHealthcheckFailsWithoutConfiguration(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.env.loadConfig = failedConfigLoad

	err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env)
	if err == nil || !strings.Contains(err.Error(), "load configuration: configuration is missing") {
		t.Fatalf("expected the configuration failure to surface, got %v", err)
	}
	rig.sender.expectSilence(t)
}

func TestRunHealthcheckFailsOnBrokenState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		wantOut      string
		failures     int32
		wantAlert    bool
		wantChanDown bool
	}{
		{name: "delivers alert and still fails", wantOut: "daemon state is unreadable, alert delivered\n", wantAlert: true},
		{name: "reports joined send failure", failures: 1, wantChanDown: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := testConfig()
			settings.ServerName = "health.example.net"
			rig := newTestRig(t, settings)
			rig.sender.failures.Store(tc.failures)
			if err := os.WriteFile(rig.env.statePath, []byte("{broken"), 0o600); err != nil {
				t.Fatalf("write broken state: %v", err)
			}

			var err error
			got := captureOutput(t, func(out io.Writer) error {
				err = runHealthcheckCmd(t.Context(), nil, out, rig.env)
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "read daemon state") {
				t.Fatalf("expected the broken state to surface, got %v", err)
			}
			if tc.wantOut != "" && got != tc.wantOut {
				t.Fatalf("expected output %q, got %q", tc.wantOut, got)
			}
			if tc.wantChanDown && !errors.Is(err, errChannelDown) {
				t.Fatalf("expected channel failure to be joined, got %v", err)
			}
			if tc.wantAlert {
				message := rig.sender.await(t)
				if message.Title != "⚠ sys-monitor: health.example.net" || !strings.Contains(message.Body, "cannot be read:") {
					t.Fatalf("unexpected unreadable state alert %q:\n%s", message.Title, message.Body)
				}
			} else {
				rig.sender.expectSilence(t)
			}
		})
	}
}

func TestRunHealthcheckFailsWhenAlertCannotBeSent(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.seedState(t, time.Now().Add(-time.Hour))
	rig.sender.failures.Store(1)

	err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env)
	if !errors.Is(err, errChannelDown) || !strings.Contains(err.Error(), "send daemon heartbeat alert") {
		t.Fatalf("expected the delivery failure to surface, got %v", err)
	}
}

func TestSilentDaemonMessage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)

	never := silentDaemonMessage("srv", time.Time{}, now, testConfig())
	if never.Category != notify.CategoryHealthcheck || never.Title != "⚠ sys-monitor: srv" ||
		never.Body != "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon has never reported a heartbeat.\nSSH logins, OOM kills, storage errors, and the load average are not monitored until it is back." {
		t.Fatalf("unexpected message %q:\n%s", never.Title, never.Body)
	}

	stale := silentDaemonMessage("srv", now.Add(-2*time.Hour), now, &config.Config{})
	want := "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon has not reported for 2h0m0s, the last heartbeat was at 2026-03-04 03:06:07.\nSSH logins and the load average are not monitored until it is back."
	if stale.Body != want {
		t.Fatalf("expected %q, got %q", want, stale.Body)
	}
}

func TestUnreadableStateMessage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	msg := unreadableStateMessage("health.example.com", errors.New("corrupt json"), now, testConfig())
	want := "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon state cannot be read: corrupt json.\nSSH logins, OOM kills, storage errors, and the load average may not be monitored properly until it is checked."
	if msg.Category != notify.CategoryHealthcheck || msg.Title != "⚠ sys-monitor: health.example.com" || msg.Body != want {
		t.Fatalf("unexpected unreadable state message %q:\n%s", msg.Title, msg.Body)
	}

	plain := unreadableStateMessage("health.example.com", nil, now, &config.Config{})
	if want := "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon state cannot be read: <nil>.\nSSH logins and the load average may not be monitored properly until it is checked."; plain.Body != want {
		t.Fatalf("expected %q, got %q", want, plain.Body)
	}
}

func TestUnmonitoredListsTheEnabledMonitors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		want    string
		oom     bool
		storage bool
		ntp     bool
	}{
		{name: "all optional monitors", oom: true, storage: true, ntp: true, want: "SSH logins, OOM kills, storage errors, clock synchronization, and the load average"},
		{name: "kernel monitors", oom: true, storage: true, want: "SSH logins, OOM kills, storage errors, and the load average"},
		{name: "OOM kills alone", oom: true, want: "SSH logins, OOM kills, and the load average"},
		{name: "storage errors alone", storage: true, want: "SSH logins, storage errors, and the load average"},
		{name: "clock sync alone", ntp: true, want: "SSH logins, clock synchronization, and the load average"},
		{name: "none", want: "SSH logins and the load average"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := &config.Config{
				OOM:     config.OOMConfig{Enabled: tc.oom},
				Storage: config.StorageConfig{Enabled: tc.storage},
				NTP:     config.NTPConfig{Enabled: tc.ntp},
			}
			if got := unmonitored(settings); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}
