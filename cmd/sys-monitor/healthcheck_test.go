package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestHeartbeatFinding(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		savedAt time.Time
		want    error
		name    string
	}{
		{savedAt: now.Add(-time.Minute), name: "fresh"},
		{savedAt: now.Add(-heartbeatStaleAfter), name: "stale boundary"},
		{savedAt: now.Add(-heartbeatStaleAfter - time.Nanosecond), want: errStaleHeartbeat, name: "just too old"},
		{savedAt: now.Add(heartbeatSkewTolerance), name: "clock stepped back within tolerance"},
		{savedAt: now.Add(heartbeatSkewTolerance + time.Nanosecond), want: errFutureHeartbeat, name: "just too far ahead"},
		{savedAt: now.Add(time.Hour), want: errFutureHeartbeat, name: "one hour ahead"},
		{name: "never reported", want: errNoHeartbeat},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := heartbeatFinding(tc.savedAt, now); !errors.Is(got, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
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

func TestRunHealthcheckAcceptsHeartbeatWithinSkewTolerance(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.seedState(t, time.Now().Add(heartbeatSkewTolerance-time.Minute))

	if err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env); err != nil {
		t.Fatalf("a clock that moved backwards a little must not raise an alert: %v", err)
	}
	rig.sender.expectSilence(t)
}

func TestRunHealthcheckAlertsOnFutureHeartbeat(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	ahead := time.Date(2026, time.March, 4, 6, 6, 7, 0, time.UTC)
	rig.seedState(t, ahead)
	rig.env.now = func() time.Time { return ahead.Add(-time.Hour) }

	var err error
	got := captureOutput(t, func(out io.Writer) error {
		err = runHealthcheckCmd(t.Context(), nil, out, rig.env)
		return nil
	})
	if !errors.Is(err, errFutureHeartbeat) {
		t.Fatalf("expected a heartbeat from the future to fail the check, got %v", err)
	}
	if want := "daemon heartbeat is dated in the future, alert delivered\n"; got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
	if message := rig.sender.await(t); !strings.Contains(message.Body, "The monitoring daemon heartbeat is dated 2026-03-04 06:06:07, which lies in the future") {
		t.Fatalf("expected the future heartbeat to be reported, got %q", message.Body)
	}
}

func TestRunHealthcheckAlertsOnStaleHeartbeat(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	stale := time.Now().Add(-10 * time.Minute)
	rig.seedState(t, stale)
	rig.env.now = func() time.Time { return stale.Add(10 * time.Minute) }

	var err error
	got := captureOutput(t, func(out io.Writer) error {
		err = runHealthcheckCmd(t.Context(), nil, out, rig.env)
		return nil
	})
	if !errors.Is(err, errStaleHeartbeat) {
		t.Fatalf("expected a stale heartbeat to fail the check, got %v", err)
	}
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

	if err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env); !errors.Is(err, errNoHeartbeat) {
		t.Fatalf("expected a missing heartbeat to fail the check, got %v", err)
	}
	if message := rig.sender.await(t); !strings.Contains(message.Body, "has never reported a heartbeat.") {
		t.Fatalf("expected the missing heartbeat to be reported, got %q", message.Body)
	}
}

func TestRunHealthcheckAlertsWhenStateDirectoryMissing(t *testing.T) {
	t.Parallel()

	rig := newTestRig(t, testConfig())
	rig.env.statePath = filepath.Join(t.TempDir(), "absent", "state.json")

	if err := runHealthcheckCmd(t.Context(), nil, io.Discard, rig.env); !errors.Is(err, errNoHeartbeat) {
		t.Fatalf("expected a missing state directory to fail the check, got %v", err)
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
	if !errors.Is(err, errChannelDown) || !errors.Is(err, errStaleHeartbeat) || !strings.Contains(err.Error(), "send daemon heartbeat alert") {
		t.Fatalf("expected the stale heartbeat and the delivery failure to surface, got %v", err)
	}
}

func TestSilentDaemonMessage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)

	never := silentDaemonMessage("srv", heartbeatStatus(errNoHeartbeat, time.Time{}, now), now, testConfig())
	if never.Category != notify.CategoryHealthcheck || never.Title != "⚠ sys-monitor: srv" ||
		never.Body != "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon has never reported a heartbeat.\nSSH logins, disk health, OOM kills, storage errors, and the load average are not monitored until it is back." {
		t.Fatalf("unexpected message %q:\n%s", never.Title, never.Body)
	}

	stale := silentDaemonMessage("srv", heartbeatStatus(errStaleHeartbeat, now.Add(-2*time.Hour), now), now, &config.Config{})
	want := "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon has not reported for 2h0m0s, the last heartbeat was at 2026-03-04 03:06:07.\nSSH logins and the load average are not monitored until it is back."
	if stale.Body != want {
		t.Fatalf("expected %q, got %q", want, stale.Body)
	}

	ahead := now.Add(time.Hour)
	future := silentDaemonMessage("srv", heartbeatStatus(errFutureHeartbeat, ahead, now), now, &config.Config{})
	want = "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon heartbeat is dated 2026-03-04 06:06:07, which lies in the future: the system clock has probably moved backwards, so the daemon cannot be confirmed alive.\nSSH logins and the load average are not monitored until it is back."
	if future.Body != want {
		t.Fatalf("expected %q, got %q", want, future.Body)
	}
}

func TestUnreadableStateMessage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		name     string
		cause    error
		settings *config.Config
		want     string
	}{
		{
			name:     "plain cause",
			cause:    errors.New("corrupt json"),
			settings: testConfig(),
			want:     "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon state cannot be read: corrupt json.\nSSH logins, disk health, OOM kills, storage errors, and the load average may not be monitored properly until it is checked.",
		},
		{
			name:     "nil cause",
			settings: &config.Config{},
			want:     "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon state cannot be read: <nil>.\nSSH logins and the load average may not be monitored properly until it is checked.",
		},
		{
			name:     "control characters",
			cause:    errors.New("open state: \x1b[31mevil\x1b[0m\tfrom\nsomeone"),
			settings: &config.Config{},
			want:     "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon state cannot be read: open state: \\x1b[31mevil\\x1b[0m\\x09from\\x0asomeone.\nSSH logins and the load average may not be monitored properly until it is checked.",
		},
		{
			name:     "long cause",
			cause:    errors.New(strings.Repeat("e", maxStateErrorBytes+1)),
			settings: &config.Config{},
			want:     "Alert Time: 2026-03-04 05:06:07\n\nThe monitoring daemon state cannot be read: " + strings.Repeat("e", maxStateErrorBytes) + ".\nSSH logins and the load average may not be monitored properly until it is checked.",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			msg := unreadableStateMessage("health.example.com", tc.cause, now, tc.settings)
			if msg.Category != notify.CategoryHealthcheck || msg.Title != "⚠ sys-monitor: health.example.com" || msg.Body != tc.want {
				t.Fatalf("unexpected unreadable state message %q:\n%s", msg.Title, msg.Body)
			}
		})
	}
}

func TestUnmonitoredListsTheEnabledMonitors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		want    string
		units   []string
		disk    config.DiskConfig
		oom     bool
		storage bool
		ntp     bool
		pending bool
	}{
		{
			name:    "all optional monitors",
			disk:    config.DiskConfig{Mounts: []config.DiskMountConfig{{Path: "/", ThresholdPct: 85}}},
			units:   []string{"ssh.service"},
			oom:     true,
			storage: true,
			ntp:     true,
			pending: true,
			want:    "SSH logins, disk health, systemd units, OOM kills, storage errors, clock synchronization, pending reboots, and the load average",
		},
		{name: "disk via read-only monitor", disk: config.DiskConfig{Mounts: []config.DiskMountConfig{{Path: "/"}}, ReadOnly: config.ReadOnlyConfig{Enabled: true}}, want: "SSH logins, disk health, and the load average"},
		{name: "display-only read-only mount ignored", disk: config.DiskConfig{Mounts: []config.DiskMountConfig{{Path: "/mnt/ro", ReadOnly: true}}, ReadOnly: config.ReadOnlyConfig{Enabled: true}}, want: "SSH logins and the load average"},
		{name: "units alone", units: []string{"cron.service"}, want: "SSH logins, systemd units, and the load average"},
		{name: "pending reboots alone", pending: true, want: "SSH logins, pending reboots, and the load average"},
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
				Disk:    tc.disk,
				Units:   config.UnitsConfig{Watch: tc.units},
				OOM:     config.OOMConfig{Enabled: tc.oom},
				Storage: config.StorageConfig{Enabled: tc.storage},
				NTP:     config.NTPConfig{Enabled: tc.ntp},
				Reboot:  config.RebootConfig{Required: config.RebootRequiredConfig{Enabled: tc.pending}},
			}
			if got := unmonitored(settings); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}
