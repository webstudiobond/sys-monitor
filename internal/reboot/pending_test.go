package reboot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

type fakeNotifier struct {
	err  error
	sent []notify.Message
}

func (n *fakeNotifier) Send(_ context.Context, msg notify.Message) error {
	if n.err != nil {
		return n.err
	}
	n.sent = append(n.sent, msg)
	return nil
}

func newTestPendingMonitor(t *testing.T, grace, cooldown time.Duration, inspect func() (pendingStatus, error)) (monitor *PendingMonitor, statePath string) {
	t.Helper()

	statePath = filepath.Join(t.TempDir(), "state.json")
	monitor = NewPendingMonitor(PendingSettings{
		ServerName:    "srv.example.com",
		StatePath:     statePath,
		CheckInterval: 15 * time.Minute,
		Grace:         grace,
		Cooldown:      cooldown,
	})
	monitor.inspect = inspect
	return monitor, statePath
}

func TestPendingMonitorWaitsGraceAndRemindsOnCooldown(t *testing.T) {
	t.Parallel()

	current := pendingStatus{
		bootID:          "11111111-2222-4333-8444-555555555555",
		runningKernel:   "7.2.0-14-generic",
		installedKernel: "7.2.0-21-generic",
		packages:        []string{"linux-image-7.2.0-21-generic"},
		marker:          true,
	}
	monitor, path := newTestPendingMonitor(t, time.Hour, 24*time.Hour, func() (pendingStatus, error) {
		return current, nil
	})
	if monitor.Interval() != 15*time.Minute {
		t.Fatalf("expected 15m interval, got %s", monitor.Interval())
	}

	notifier := &fakeNotifier{}
	start := time.Date(2026, time.December, 22, 10, 0, 0, 0, time.UTC)
	monitor.Check(t.Context(), notifier, start)
	monitor.Check(t.Context(), notifier, start.Add(59*time.Minute))
	if len(notifier.sent) != 0 {
		t.Fatalf("expected grace period to suppress early alert, got %+v", notifier.sent)
	}

	monitor.Check(t.Context(), notifier, start.Add(time.Hour))
	if len(notifier.sent) != 1 {
		t.Fatalf("expected alert after grace, got %d", len(notifier.sent))
	}
	msg := notifier.sent[0]
	if msg.Category != notify.CategoryReboot || msg.Title != "🔁 Reboot Required: srv.example.com" || msg.ID == "" ||
		!strings.Contains(msg.Body, "Running Kernel: 7.2.0-14-generic\nInstalled Kernel: 7.2.0-21-generic\nPackages: linux-image-7.2.0-21-generic") {
		t.Fatalf("unexpected alert: %+v", msg)
	}

	saved, err := state.Load(path)
	if err != nil || saved.RebootRequired == nil || saved.RebootRequired.BootID != current.bootID || saved.RebootRequired.Kernel != current.installedKernel {
		t.Fatalf("expected pending reboot state persisted, got %+v, %v", saved.RebootRequired, err)
	}

	monitor.Check(t.Context(), notifier, start.Add(24*time.Hour))
	if len(notifier.sent) != 1 {
		t.Fatalf("expected cooldown to hold reminder, got %d", len(notifier.sent))
	}
	monitor.Check(t.Context(), notifier, start.Add(25*time.Hour))
	if len(notifier.sent) != 2 {
		t.Fatalf("expected reminder after cooldown, got %d", len(notifier.sent))
	}
}

func TestPendingMonitorRestoresAcrossRestartAndClears(t *testing.T) {
	t.Parallel()

	current := pendingStatus{
		bootID:          "aaaaaaaa-2222-4333-8444-555555555555",
		runningKernel:   "6.10.2+deb13-amd64",
		installedKernel: "6.10.3+deb13-amd64",
	}
	reportedAt := time.Date(2026, time.December, 22, 8, 0, 0, 0, time.UTC)
	monitor, path := newTestPendingMonitor(t, time.Hour, 24*time.Hour, func() (pendingStatus, error) {
		return current, nil
	})
	if err := state.Save(path, &state.State{
		RebootRequired: &state.PendingRebootState{
			ReportedAt: reportedAt,
			BootID:     current.bootID,
			Kernel:     current.installedKernel,
		},
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	notifier := &fakeNotifier{}
	monitor.Check(t.Context(), notifier, reportedAt.Add(10*time.Hour))
	if len(notifier.sent) != 0 {
		t.Fatalf("expected restored cooldown to prevent duplicate, got %+v", notifier.sent)
	}
	monitor.Check(t.Context(), notifier, reportedAt.Add(24*time.Hour))
	if len(notifier.sent) != 1 {
		t.Fatalf("expected reminder once remaining cooldown elapsed, got %d", len(notifier.sent))
	}

	current = pendingStatus{bootID: current.bootID, runningKernel: "6.10.3+deb13-amd64"}
	monitor.Check(t.Context(), notifier, reportedAt.Add(25*time.Hour))
	saved, err := state.Load(path)
	if err != nil || saved.RebootRequired != nil {
		t.Fatalf("expected state cleared once condition disappears, got %+v, %v", saved.RebootRequired, err)
	}
}

func TestPendingMonitorOncePerBootAndNewerKernel(t *testing.T) {
	t.Parallel()

	current := pendingStatus{
		bootID:          "bbbbbbbb-2222-4333-8444-555555555555",
		runningKernel:   "7.2.0-30-generic",
		installedKernel: "7.2.0-31-generic",
	}
	monitor, _ := newTestPendingMonitor(t, 0, 0, func() (pendingStatus, error) {
		return current, nil
	})
	notifier := &fakeNotifier{}
	now := time.Date(2026, time.December, 22, 10, 0, 0, 0, time.UTC)

	monitor.Check(t.Context(), notifier, now)
	monitor.Check(t.Context(), notifier, now.Add(72*time.Hour))
	if len(notifier.sent) != 1 {
		t.Fatalf("expected single alert with cooldown=0, got %d", len(notifier.sent))
	}

	current.installedKernel = "7.2.0-35-generic"
	monitor.Check(t.Context(), notifier, now.Add(73*time.Hour))
	if len(notifier.sent) != 2 || !strings.Contains(notifier.sent[1].Body, "Installed Kernel: 7.2.0-35-generic") {
		t.Fatalf("expected fresh alert for newer kernel, got %+v", notifier.sent)
	}
}

func TestPendingMonitorRetriesDeliveryAndFreezesOnError(t *testing.T) {
	t.Parallel()

	current := pendingStatus{
		bootID: "cccccccc-2222-4333-8444-555555555555",
		marker: true,
	}
	var inspectErr error
	monitor, path := newTestPendingMonitor(t, 0, 24*time.Hour, func() (pendingStatus, error) {
		return current, inspectErr
	})

	notifier := &fakeNotifier{err: errors.New("channel down")}
	now := time.Date(2026, time.December, 22, 10, 0, 0, 0, time.UTC)
	monitor.Check(t.Context(), notifier, now)
	saved, err := state.Load(path)
	if err != nil || saved.RebootRequired != nil {
		t.Fatalf("expected state not persisted before delivery, got %+v, %v", saved.RebootRequired, err)
	}
	firstID := monitor.undelivered.ID

	inspectErr = errors.New("proc unreadable")
	monitor.Check(t.Context(), notifier, now.Add(time.Minute))
	inspectErr = nil
	notifier.err = nil
	monitor.Check(t.Context(), notifier, now.Add(2*time.Minute))
	if len(notifier.sent) != 1 || notifier.sent[0].ID != firstID || !strings.Contains(notifier.sent[0].Body, "Reason: /run/reboot-required is present") {
		t.Fatalf("expected retry with preserved ID, got %+v (want ID %q)", notifier.sent, firstID)
	}
}

func TestPendingMonitorFormatsExtraPackagesAndNewBoot(t *testing.T) {
	t.Parallel()

	msg := pendingRebootMessage("edge.example.org", &pendingStatus{
		packages:      []string{"libc6", "libssl3"},
		extraPackages: 3,
		marker:        true,
	}, time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC))
	if !strings.Contains(msg.Body, "Packages: libc6, libssl3, and 3 more") {
		t.Fatalf("expected overflow package count, got %q", msg.Body)
	}

	reportedAt := time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC)
	monitor, path := newTestPendingMonitor(t, 0, 24*time.Hour, func() (pendingStatus, error) {
		return pendingStatus{bootID: "dddddddd-2222-4333-8444-555555555555", marker: true}, nil
	})
	if err := state.Save(path, &state.State{
		RebootRequired: &state.PendingRebootState{
			ReportedAt: reportedAt,
			BootID:     "eeeeeeee-2222-4333-8444-555555555555",
			Marker:     true,
		},
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	notifier := &fakeNotifier{}
	monitor.Check(t.Context(), notifier, reportedAt.Add(time.Minute))
	if len(notifier.sent) != 1 {
		t.Fatalf("expected new boot to alert immediately, got %d", len(notifier.sent))
	}
}

func TestPendingMonitorRestoreEdgeCases(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 22, 14, 0, 0, 0, time.UTC)
	bootID := "ffffffff-2222-4333-8444-555555555555"

	corruptMonitor, corruptPath := newTestPendingMonitor(t, 0, 24*time.Hour, func() (pendingStatus, error) {
		return pendingStatus{bootID: bootID, marker: true}, nil
	})
	if err := os.WriteFile(corruptPath, []byte("{broken"), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	notifier := &fakeNotifier{}
	corruptMonitor.Check(t.Context(), notifier, now)
	if len(notifier.sent) != 1 {
		t.Fatalf("expected corrupt state to start fresh and alert, got %d", len(notifier.sent))
	}

	onceMonitor, oncePath := newTestPendingMonitor(t, 0, 0, func() (pendingStatus, error) {
		return pendingStatus{bootID: bootID, marker: true}, nil
	})
	if err := state.Save(oncePath, &state.State{
		RebootRequired: &state.PendingRebootState{ReportedAt: now.Add(-time.Hour), BootID: bootID, Marker: true},
	}); err != nil {
		t.Fatalf("seed once state: %v", err)
	}
	onceNotifier := &fakeNotifier{}
	onceMonitor.Check(t.Context(), onceNotifier, now)
	if len(onceNotifier.sent) != 0 {
		t.Fatalf("expected cooldown=0 restored state to stay silent, got %d", len(onceNotifier.sent))
	}

	elapsedMonitor, elapsedPath := newTestPendingMonitor(t, 0, 24*time.Hour, func() (pendingStatus, error) {
		return pendingStatus{bootID: bootID, marker: true}, nil
	})
	if err := state.Save(elapsedPath, &state.State{
		RebootRequired: &state.PendingRebootState{ReportedAt: now.Add(-25 * time.Hour), BootID: bootID, Marker: true},
	}); err != nil {
		t.Fatalf("seed elapsed state: %v", err)
	}
	elapsedNotifier := &fakeNotifier{}
	elapsedMonitor.Check(t.Context(), elapsedNotifier, now)
	if len(elapsedNotifier.sent) != 1 {
		t.Fatalf("expected elapsed restored cooldown to alert immediately, got %d", len(elapsedNotifier.sent))
	}

	futureMonitor, futurePath := newTestPendingMonitor(t, 0, 24*time.Hour, func() (pendingStatus, error) {
		return pendingStatus{bootID: bootID, marker: true}, nil
	})
	if err := state.Save(futurePath, &state.State{
		RebootRequired: &state.PendingRebootState{ReportedAt: now.Add(time.Hour), BootID: bootID, Marker: true},
	}); err != nil {
		t.Fatalf("seed future state: %v", err)
	}
	futureNotifier := &fakeNotifier{}
	futureMonitor.Check(t.Context(), futureNotifier, now)
	if len(futureNotifier.sent) != 0 {
		t.Fatalf("expected backwards clock jump to wait full cooldown, got %d", len(futureNotifier.sent))
	}
	futureMonitor.Check(t.Context(), futureNotifier, now.Add(24*time.Hour))
	if len(futureNotifier.sent) != 1 {
		t.Fatalf("expected reminder after full cooldown, got %d", len(futureNotifier.sent))
	}
}

func TestPendingMonitorClearPersistAndRepeatedErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 22, 16, 0, 0, 0, time.UTC)
	status := pendingStatus{bootID: "12345678-2222-4333-8444-555555555555", marker: true}
	var inspectErr error
	monitor, _ := newTestPendingMonitor(t, time.Hour, 24*time.Hour, func() (pendingStatus, error) {
		return status, inspectErr
	})

	inspectErr = errors.New("first failure")
	monitor.Check(t.Context(), &fakeNotifier{}, now)
	inspectErr = errors.New("second failure")
	monitor.Check(t.Context(), &fakeNotifier{}, now.Add(time.Minute))
	inspectErr = nil

	monitor.Check(t.Context(), &fakeNotifier{}, now.Add(2*time.Minute))
	status = pendingStatus{bootID: status.bootID}
	monitor.Check(t.Context(), &fakeNotifier{}, now.Add(5*time.Minute))
	if !monitor.firstSeen.IsZero() {
		t.Fatalf("expected firstSeen cleared after condition disappeared, got %v", monitor.firstSeen)
	}

	noBootMonitor, noBootPath := newTestPendingMonitor(t, 0, 24*time.Hour, func() (pendingStatus, error) {
		return pendingStatus{marker: true}, nil
	})
	noBootNotifier := &fakeNotifier{}
	noBootMonitor.Check(t.Context(), noBootNotifier, now)
	saved, err := state.Load(noBootPath)
	if err != nil || saved.RebootRequired != nil || len(noBootNotifier.sent) != 1 {
		t.Fatalf("expected alert without persisting when boot_id is empty, got sent=%d saved=%+v err=%v", len(noBootNotifier.sent), saved.RebootRequired, err)
	}

	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	if writeErr := os.WriteFile(notDir, []byte("x"), 0o600); writeErr != nil {
		t.Fatalf("write marker file: %v", writeErr)
	}
	badStateMonitor := NewPendingMonitor(PendingSettings{
		ServerName:    "fail.example.net",
		StatePath:     filepath.Join(notDir, "state.json"),
		CheckInterval: 15 * time.Minute,
		Cooldown:      24 * time.Hour,
	})
	badStateMonitor.inspect = func() (pendingStatus, error) {
		return status, nil
	}
	status = pendingStatus{bootID: "87654321-2222-4333-8444-555555555555", marker: true}
	badNotifier := &fakeNotifier{}
	badStateMonitor.Check(t.Context(), badNotifier, now)
	if len(badNotifier.sent) != 1 || badStateMonitor.savedPresent {
		t.Fatalf("expected delivery to succeed even when persist fails, got sent=%d saved=%v", len(badNotifier.sent), badStateMonitor.savedPresent)
	}
	badStateMonitor.savedPresent = true
	status = pendingStatus{bootID: status.bootID}
	badStateMonitor.Check(t.Context(), badNotifier, now.Add(time.Minute))
	if !badStateMonitor.savedPresent {
		t.Fatal("expected savedPresent to stay true when clearing state fails")
	}
}
