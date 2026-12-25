package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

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

func TestCheckLoadBoundsTheSendWithASlice(t *testing.T) {
	t.Parallel()

	probe := &fakeLoadProbe{interval: time.Hour, overloaded: true, server: testServerName}
	var reports atomic.Int32
	var left []time.Duration
	var reported []int32
	sender := &contextSender{onSend: func(ctx context.Context, _ notify.Message) error {
		deadline, _ := ctx.Deadline()
		left = append(left, time.Until(deadline))
		reported = append(reported, reports.Load())
		return nil
	}}
	gate := loadAlertGate{base: time.Hour}

	checkLoad(t.Context(), probe, notify.NewDispatcher(notify.Routing{}, sender), &gate, time.Now, func() { reports.Add(1) })

	if len(left) != 1 || left[0] > notify.SendSlice || left[0] < notify.SendSlice-time.Second {
		t.Fatalf("expected the high load alert to be bounded by %v, got %v left", notify.SendSlice, left)
	}
	if len(reported) != 1 || reported[0] != 1 || probe.reports.Load() != 1 || gate.streak != 1 {
		t.Fatalf("expected progress to be reported once between the report and the alert, got %v", reported)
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
