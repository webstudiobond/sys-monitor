package load

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

type unitCaptureNotifier struct {
	err  error
	sent []notify.Message
}

func (n *unitCaptureNotifier) Send(_ context.Context, msg notify.Message) error {
	if n.err != nil {
		return n.err
	}
	n.sent = append(n.sent, msg)
	return nil
}

func testRestartConfig(unit string, enabled bool) config.UnitsConfig {
	return config.UnitsConfig{
		Watch:         []string{unit},
		CheckInterval: time.Minute,
		Restarts: config.UnitRestartsConfig{
			Enabled:   enabled,
			Threshold: 3,
			Window:    15 * time.Minute,
			Cooldown:  time.Hour,
		},
	}
}

func serviceShow(active, sub, result, exitCode, restarts string) string {
	return fmt.Sprintf("LoadState=loaded\nActiveState=%s\nSubState=%s\nResult=%s\nExecMainStatus=%s\nNRestarts=%s\n",
		active, sub, result, exitCode, restarts)
}

func TestUnitMonitorDetectsRestartLoopWithLogs(t *testing.T) {
	t.Parallel()

	runner := &unitRunnerStub{
		showOut: map[string]string{
			"loop-app.service": serviceShow("active", "running", "success", "0", "10"),
		},
		logsOut: map[string]string{
			"--unit=loop-app.service": "starting\ncrash \x1b[31mboom\n",
		},
	}
	monitor := NewUnitMonitor(runner, testRestartConfig("loop-app.service", true), "node.example.com", "")
	notifier := &unitCaptureNotifier{}
	start := time.Date(2026, time.December, 23, 2, 0, 0, 0, time.UTC)

	monitor.Check(t.Context(), notifier, start)
	if len(notifier.sent) != 0 {
		t.Fatalf("expected initial high NRestarts to set baseline only, got %+v", notifier.sent)
	}

	runner.showOut["loop-app.service"] = serviceShow("activating", "auto-restart", "exit-code", "1", "12")
	monitor.Check(t.Context(), notifier, start.Add(time.Minute))
	if len(notifier.sent) != 0 {
		t.Fatalf("expected +2 restarts below threshold to stay silent, got %+v", notifier.sent)
	}

	runner.showOut["loop-app.service"] = serviceShow("activating", "auto-restart", "exit-code", "1", "13")
	monitor.Check(t.Context(), notifier, start.Add(2*time.Minute))
	if len(notifier.sent) != 1 {
		t.Fatalf("expected crash-loop alert on +3 restarts, got %d", len(notifier.sent))
	}
	msg := notifier.sent[0]
	if msg.Category != notify.CategoryUnits || msg.Title != "🔁 Unit Restarting: node.example.com" || msg.ID == "" {
		t.Fatalf("unexpected alert header: %+v", msg)
	}
	for _, want := range []string{
		"Unit: loop-app.service",
		"State: activating (auto-restart)",
		"Restarts: +3 in 15m0s (total 13)",
		"Result: exit-code, exit code 1",
		`crash \x1b[31mboom`,
	} {
		if !strings.Contains(msg.Body, want) {
			t.Fatalf("expected body to contain %q, got:\n%s", want, msg.Body)
		}
	}
	lastSpec := runner.specs[len(runner.specs)-1]
	if lastSpec.Name != cmdexec.BinJournalctl || !slices.Equal(lastSpec.Args, []string{"--unit=loop-app.service", "-n", "10", "--no-pager", "--output=cat"}) {
		t.Fatalf("unexpected journalctl spec: %+v", lastSpec)
	}
}

func TestUnitMonitorRestartCooldownDoublesAndResets(t *testing.T) {
	t.Parallel()

	tracker := newRestartTracker(testRestartConfig("api.service", true).Restarts, 1)
	now := time.Date(2026, time.December, 23, 3, 0, 0, 0, time.UTC)

	if _, alert := tracker.observe("api.service", 0, true, now); alert {
		t.Fatal("expected baseline observation not to alert")
	}
	if recent, alert := tracker.observe("api.service", 4, true, now.Add(time.Minute)); !alert || recent != 4 {
		t.Fatalf("expected alert for +4 restarts, got recent=%d alert=%v", recent, alert)
	}
	tracker.recordReported("api.service", now.Add(time.Minute))

	if _, alert := tracker.observe("api.service", 7, true, now.Add(30*time.Minute)); alert {
		t.Fatal("expected cooldown to suppress reminder")
	}
	if _, alert := tracker.observe("api.service", 10, true, now.Add(61*time.Minute)); !alert {
		t.Fatal("expected first reminder after 1h cooldown")
	}
	tracker.recordReported("api.service", now.Add(61*time.Minute))

	if _, alert := tracker.observe("api.service", 13, true, now.Add(150*time.Minute)); alert {
		t.Fatal("expected doubled 2h cooldown to suppress early reminder")
	}
	if _, alert := tracker.observe("api.service", 16, true, now.Add(181*time.Minute)); !alert {
		t.Fatal("expected second reminder after 2h cooldown")
	}
	tracker.recordReported("api.service", now.Add(181*time.Minute))

	if recent, alert := tracker.observe("api.service", 16, true, now.Add(200*time.Minute)); alert || recent != 0 {
		t.Fatalf("expected quiet window to reset loop state, got recent=%d alert=%v", recent, alert)
	}
	if recent, alert := tracker.observe("api.service", 19, true, now.Add(201*time.Minute)); !alert || recent != 3 {
		t.Fatalf("expected new loop after reset to alert, got recent=%d alert=%v", recent, alert)
	}
}

func TestUnitMonitorHandlesWindowExpiryResetAndNonServices(t *testing.T) {
	t.Parallel()

	tracker := newRestartTracker(testRestartConfig("worker.service", true).Restarts, 2)
	now := time.Date(2026, time.December, 23, 4, 0, 0, 0, time.UTC)

	tracker.observe("timer.timer", 0, false, now)
	tracker.observe("timer.timer", 10, false, now.Add(time.Minute))

	tracker.observe("worker.service", 5, true, now)
	tracker.observe("worker.service", 7, true, now.Add(time.Minute))
	if recent, alert := tracker.observe("worker.service", 0, true, now.Add(2*time.Minute)); alert || recent != 2 {
		t.Fatalf("expected clean reset to keep prior count without alert, got recent=%d alert=%v", recent, alert)
	}
	if recent, alert := tracker.observe("worker.service", 2, true, now.Add(20*time.Minute)); alert || recent != 2 {
		t.Fatalf("expected expired restarts to drop out of window, got recent=%d alert=%v", recent, alert)
	}

	tracker.observe("crash.service", 5, true, now)
	tracker.observe("crash.service", 7, true, now.Add(time.Minute))
	if recent, alert := tracker.observe("crash.service", 1, true, now.Add(2*time.Minute)); !alert || recent != 3 {
		t.Fatalf("expected post-reset restart to count toward threshold, got recent=%d alert=%v", recent, alert)
	}

	disabled := newRestartTracker(testRestartConfig("off.service", false).Restarts, 1)
	if _, alert := disabled.observe("off.service", 0, true, now); alert {
		t.Fatal("expected disabled tracker to stay silent")
	}
	if _, alert := disabled.observe("off.service", 10, true, now.Add(time.Minute)); alert {
		t.Fatal("expected disabled tracker to stay silent on spike")
	}
}

func TestUnitMonitorSuppressesDuplicateOnFailedAndRetriesSend(t *testing.T) {
	t.Parallel()

	runner := &unitRunnerStub{
		showOut: map[string]string{
			"retry-app.service": serviceShow("active", "running", "success", "0", "0"),
		},
		logsErr: map[string]error{
			"--unit=retry-app.service": errors.New("journal busy"),
		},
	}
	monitor := NewUnitMonitor(runner, testRestartConfig("retry-app.service", true), "retry.example.org", "")
	notifier := &unitCaptureNotifier{err: errors.New("channel down")}
	now := time.Date(2026, time.December, 23, 5, 0, 0, 0, time.UTC)

	monitor.Check(t.Context(), notifier, now)
	runner.showOut["retry-app.service"] = serviceShow("activating", "auto-restart", "exit-code", "2", "3")
	monitor.Check(t.Context(), notifier, now.Add(time.Minute))

	notifier.err = nil
	monitor.Check(t.Context(), notifier, now.Add(2*time.Minute))
	if len(notifier.sent) != 1 || notifier.sent[0].Title != "🔁 Unit Restarting: retry.example.org" {
		t.Fatalf("expected retry delivery after send failure, got %+v", notifier.sent)
	}

	runner.showOut["retry-app.service"] = "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=2\nInvocationID=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\nNRestarts=9\n"
	monitor.Check(t.Context(), notifier, now.Add(3*time.Minute))
	if len(notifier.sent) != 2 || notifier.sent[1].Title != "🚨 Unit Failed: retry.example.org" {
		t.Fatalf("expected only Unit Failed on failed transition, got %+v", notifier.sent)
	}
}

func TestRestartSampleCapAndSaturatingAdd(t *testing.T) {
	t.Parallel()

	st := &unitRestartState{}
	base := time.Date(2026, time.December, 23, 6, 0, 0, 0, time.UTC)
	for i := range maxRestartSamples + 10 {
		st.recordSample(base.Add(time.Duration(i)*time.Second), 1, 0)
	}
	if len(st.samples) != maxRestartSamples {
		t.Fatalf("expected sample cap %d, got %d", maxRestartSamples, len(st.samples))
	}
	if !st.samples[0].at.Equal(base) {
		t.Fatalf("expected cap merge to keep oldest timestamp %s, got %s", base, st.samples[0].at)
	}
	if got := st.sumSamples(); got != maxRestartSamples+10 {
		t.Fatalf("expected preserved total %d, got %d", maxRestartSamples+10, got)
	}
	if got := saturatingAdd(math.MaxUint64-2, 10); got != math.MaxUint64 {
		t.Fatalf("expected saturation at MaxUint64, got %d", got)
	}
	if count, ok := parseRestartCount("not-a-number"); ok || count != 0 {
		t.Fatalf("expected malformed NRestarts rejected, got %d %v", count, ok)
	}
	if count, ok := parseRestartCount(""); ok || count != 0 {
		t.Fatalf("expected empty NRestarts ignored, got %d %v", count, ok)
	}
}

func TestRestartTrackerPrunesBucketsAndHandlesClockJump(t *testing.T) {
	t.Parallel()

	cfg := config.UnitRestartsConfig{
		Enabled:   true,
		Threshold: 3,
		Window:    24 * time.Hour,
		Cooldown:  time.Hour,
	}
	tracker := newRestartTracker(cfg, 2)
	base := time.Date(2026, time.December, 23, 7, 0, 0, 0, time.UTC)

	tracker.observe("long.service", 0, true, base)
	var recent uint64
	for minute := 1; minute <= 30*60; minute++ {
		recent, _ = tracker.observe("long.service", uint64(minute), true, base.Add(time.Duration(minute)*time.Minute))
	}
	st := tracker.units["long.service"]
	if len(st.samples) > maxRestartSamples {
		t.Fatalf("expected bucketed samples <= %d, got %d", maxRestartSamples, len(st.samples))
	}
	if recent < 1430 || recent > 1460 {
		t.Fatalf("expected ~1440 restarts retained for 24h window, got %d", recent)
	}

	jump := &unitRestartState{}
	jump.recordSample(base, 2, time.Hour)
	jump.recordSample(base.Add(-5*time.Minute), 3, time.Hour)
	if len(jump.samples) != 1 || jump.samples[0].count != 5 || !jump.samples[0].at.Equal(base) {
		t.Fatalf("expected backward clock jump to coalesce into last sample, got %+v", jump.samples)
	}

	pruned := newRestartTracker(testRestartConfig("prune.service", true).Restarts, 1)
	pruned.observe("prune.service", 0, true, base)
	pruned.observe("prune.service", 2, true, base.Add(time.Minute))
	got, alert := pruned.observe("prune.service", 3, true, base.Add(20*time.Minute))
	if alert || got != 1 {
		t.Fatalf("expected expired restarts pruned before recording new sample, got recent=%d alert=%v", got, alert)
	}
}
