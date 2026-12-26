package reboot

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func TestNewMonitorKeepsItsSettings(t *testing.T) {
	t.Parallel()

	monitor := NewMonitor(nil, Settings{ServerName: serverName, StatePath: "state.json"})
	if monitor.server != serverName || monitor.path != "state.json" || monitor.read == nil || monitor.clock == nil ||
		monitor.retryBase != sendRetryBase || monitor.stateWait != stateRetryWait || monitor.pending || monitor.recorded {
		t.Fatalf("unexpected monitor: %+v", monitor)
	}
}

func TestObserveRecordsTheFirstBootSilently(t *testing.T) {
	t.Parallel()

	r := newRig(t)

	r.monitor.Observe()

	if saved := r.load(t); saved.BootID != runningBoot || saved.StoppedAt != nil {
		t.Fatalf("expected the running boot to be recorded without a stop, got %+v", saved)
	}
	stop := r.start(t)
	r.sender.expectSilence(t)
	stop(t)
	if saved := r.load(t); saved.StoppedAt == nil || !saved.StoppedAt.Equal(startedAt) {
		t.Fatalf("expected the daemon stop to be marked as clean, got %+v", saved)
	}
}

func TestObserveRecordsTheBootWithoutReportingOnAFreshState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		seed func(t *testing.T, path string)
		name string
	}{
		{name: "missing state"},
		{name: "corrupt state", seed: func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
				t.Fatalf("write corrupt state: %v", err)
			}
		}},
		{name: "invalid boot record", seed: func(t *testing.T, path string) {
			if err := state.Save(path, &state.State{BootID: "not-a-boot-id"}); err != nil {
				t.Fatalf("seed state: %v", err)
			}
		}},
		{name: "state without a boot record", seed: func(t *testing.T, path string) {
			if err := state.Save(path, &state.State{Cursor: "s=9;i=1", SavedAt: startedAt.Add(-time.Hour)}); err != nil {
				t.Fatalf("seed state: %v", err)
			}
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			if tc.seed != nil {
				tc.seed(t, r.path)
			}
			r.monitor.Observe()
			stop := r.start(t)
			r.sender.expectSilence(t)
			stop(t)

			if saved := r.load(t); saved.BootID != runningBoot || saved.StoppedAt == nil {
				t.Fatalf("expected the running boot to be recorded and the stop marked, got %+v", saved)
			}
		})
	}
}

func TestObserveLogsARunningBootThatCannotBeRecorded(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	var logs syncedBuffer
	r.monitor.logger = capturingLogger(&logs)
	r.monitor.path = unwritableStatePath(t)

	r.monitor.Observe()
	assertLogged(t, &logs, "the running boot cannot be recorded, a reboot that follows is not reported")
	stop := r.start(t)
	r.sender.expectSilence(t)
	stop(t)
	assertNothingWritten(t, r.monitor.path)
}

func TestObserveClearsTheStopMarkerOnTheSameBoot(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	stoppedAt := startedAt.Add(-time.Minute)
	r.seed(t, &state.State{BootID: runningBoot, SavedAt: stoppedAt, StoppedAt: &stoppedAt})

	r.monitor.Observe()

	if saved := r.load(t); saved.BootID != runningBoot || saved.StoppedAt != nil || !saved.SavedAt.Equal(stoppedAt) {
		t.Fatalf("expected the consumed stop marker to be cleared on the same boot, got %+v", saved)
	}
	r.sender.expectSilence(t)
}

func TestRunReportsANewBootOnce(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	heartbeat := startedAt.Add(-10 * time.Minute)
	stoppedAt := heartbeat.Add(12 * time.Second)
	r.seed(t, &state.State{BootID: previousBoot, SavedAt: heartbeat, StoppedAt: &stoppedAt})

	r.monitor.Observe()
	stop := r.start(t)

	message := r.sender.await(t)
	want := "Time: 2026-12-19 12:00:00\nBoot ID: " + runningBoot + "\nBoot Time: 2026-12-19 11:58:37\nUptime: 1m23s\n" +
		"Downtime: 10m0s\nLast Heartbeat: 2026-12-19 11:50:00\nShutdown: daemon stopped cleanly at 2026-12-19 11:50:12"
	if message.Category != notify.CategoryReboot || message.ID != runningBoot || message.Body != want {
		t.Fatalf("unexpected reboot report %+v, want body:\n%s", message, want)
	}
	r.awaitBoot(t)
	r.sender.expectNoMore(t)
	if saved := r.load(t); saved.StoppedAt != nil {
		t.Fatalf("expected the consumed stop marker to be cleared, got %+v", saved)
	}

	r.setClock(startedAt.Add(time.Hour))
	stop(t)
	if saved := r.load(t); saved.StoppedAt == nil || !saved.StoppedAt.Equal(startedAt.Add(time.Hour)) {
		t.Fatalf("expected the daemon stop to be marked as clean, got %+v", saved)
	}
}

func TestRunTellsACleanStopFromAnAbruptEnd(t *testing.T) {
	t.Parallel()

	stoppedAt := startedAt.Add(-9 * time.Minute)
	tests := []struct {
		name      string
		stoppedAt *time.Time
		wantLast  string
	}{
		{name: "no stop recorded", wantLast: "Shutdown: no clean daemon stop was recorded"},
		{name: "clean stop recorded", stoppedAt: &stoppedAt, wantLast: "Shutdown: daemon stopped cleanly at 2026-12-19 11:51:00"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.seed(t, &state.State{BootID: previousBoot, StoppedAt: tc.stoppedAt})
			r.monitor.Observe()
			stop := r.start(t)

			message := r.sender.await(t)
			if lines := strings.Split(message.Body, "\n"); lines[len(lines)-1] != tc.wantLast {
				t.Fatalf("unexpected reboot report %+v, want last line %q", message, tc.wantLast)
			}
			r.awaitBoot(t)
			stop(t)
		})
	}
}

func TestRunQuotesOnlyTheHeartbeatOfThePreviousBoot(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		heartbeat time.Time
		want      string
		uptime    time.Duration
	}{
		{
			name:      "heartbeat before the boot",
			heartbeat: startedAt.Add(-10 * time.Minute),
			want:      "Boot Time: 2026-12-19 11:58:37\nUptime: 1m23s\nDowntime: 10m0s\nLast Heartbeat: 2026-12-19 11:50:00\n",
			uptime:    bootUptime,
		},
		{
			name:      "heartbeat already written in the new boot",
			heartbeat: startedAt.Add(-time.Minute),
			want:      "Boot Time: 2026-12-19 11:58:37\nUptime: 1m23s\n",
			uptime:    bootUptime,
		},
		{
			name:      "unknown boot time keeps the heartbeat",
			heartbeat: startedAt.Add(-10 * time.Minute),
			want:      "Downtime: 10m0s\nLast Heartbeat: 2026-12-19 11:50:00\n",
		},
		{name: "no heartbeat", uptime: bootUptime, want: "Boot Time: 2026-12-19 11:58:37\nUptime: 1m23s\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.running = boot{id: runningBoot, uptime: tc.uptime, hasUptime: tc.uptime > 0}
			r.seed(t, &state.State{BootID: previousBoot, SavedAt: tc.heartbeat})
			r.monitor.Observe()
			stop := r.start(t)

			message := r.sender.await(t)
			want := "Time: 2026-12-19 12:00:00\nBoot ID: " + runningBoot + "\n" + tc.want + "Shutdown: no clean daemon stop was recorded"
			if message.Body != want {
				t.Fatalf("unexpected reboot report %+v, want body:\n%s", message, want)
			}
			r.awaitBoot(t)
			stop(t)
		})
	}
}

func TestRunRetriesTheReportUntilDelivered(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sender.fail(2)
	r.seed(t, &state.State{BootID: previousBoot})
	r.monitor.Observe()
	stop := r.start(t)

	r.sender.await(t)
	r.awaitBoot(t)
	r.sender.expectNoMore(t)
	if got := r.sender.attempts(); got != 3 {
		t.Fatalf("expected three delivery attempts, got %d", got)
	}
	if got := r.sender.messages(); len(got) != 1 {
		t.Fatalf("expected one delivered report, got %+v", got)
	}
	stop(t)
}

func TestRunKeepsTheBootUnreportedWhileDeliveryIsDown(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	stoppedAt := startedAt.Add(-time.Hour)
	r.seed(t, &state.State{BootID: previousBoot, SavedAt: stoppedAt, StoppedAt: &stoppedAt})
	r.sender.fail(math.MaxInt32)
	r.monitor.Observe()
	stop := r.start(t)

	r.awaitAttempts(t, 2)
	stop(t)
	if saved := r.load(t); saved.BootID != previousBoot || saved.StoppedAt == nil {
		t.Fatalf("expected the unreported boot to keep its record and stop marker, got %+v", saved)
	}

	if err := state.Update(r.path, func(current *state.State) {
		current.SavedAt = startedAt.Add(time.Minute)
	}); err != nil {
		t.Fatalf("write the heartbeat of the new boot: %v", err)
	}
	r.sender.recover()
	r.monitor = r.newMonitor()
	r.monitor.Observe()
	stop = r.start(t)

	message := r.sender.await(t)
	if !strings.HasSuffix(message.Body, "Shutdown: daemon stopped cleanly at 2026-12-19 11:00:00") {
		t.Fatalf("expected a restarted daemon to keep the clean stop of the previous boot, got %+v", message)
	}
	if strings.Contains(message.Body, "Downtime") || strings.Contains(message.Body, "Last Heartbeat") {
		t.Fatalf("expected no heartbeat of the previous boot after a restart in the new boot, got %+v", message)
	}
	r.awaitBoot(t)
	stop(t)
}

func TestRunRecordsTheBootOnceTheStateIsWritable(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed(t, &state.State{BootID: previousBoot})
	r.monitor.Observe()
	delayed := unwritableStatePath(t)
	r.monitor.path = delayed
	stop := r.start(t)

	r.sender.await(t)
	r.sender.expectNoMore(t)
	if saved := r.load(t); saved.BootID != previousBoot {
		t.Fatalf("expected the boot to stay unrecorded while the state cannot be written, got %+v", saved)
	}

	if err := os.Mkdir(filepath.Dir(delayed), 0o700); err != nil {
		t.Fatalf("create the state directory: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		saved, err := state.Load(delayed)
		if err == nil && saved.BootID == runningBoot {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected the delivered report to be recorded once the state is writable, got %+v, %v", saved, err)
		}
		time.Sleep(time.Millisecond)
	}
	stop(t)
	if saved, err := state.Load(delayed); err != nil || saved.StoppedAt == nil {
		t.Fatalf("expected the daemon stop to be marked as clean, got %+v, %v", saved, err)
	}
}

func TestRunAbandonsTheReportOnceTheDaemonStops(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	stoppedAt := startedAt.Add(-time.Hour)
	r.seed(t, &state.State{BootID: previousBoot, SavedAt: stoppedAt, StoppedAt: &stoppedAt})
	r.sender.held = make(chan struct{}, 1)
	r.monitor.Observe()
	stop := r.start(t)

	select {
	case <-r.sender.held:
	case <-time.After(5 * time.Second):
		t.Fatal("expected the report to wait inside the channel")
	}
	stop(t)
	if saved := r.load(t); saved.BootID != previousBoot || saved.StoppedAt == nil {
		t.Fatalf("expected a report cut short by the daemon stop to leave the boot unreported, got %+v", saved)
	}
}

func TestRunStopsRecordingTheBootOnceTheDaemonStops(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed(t, &state.State{BootID: previousBoot})
	r.monitor.stateWait = time.Hour
	var logs syncedBuffer
	r.monitor.logger = capturingLogger(&logs)
	r.monitor.Observe()
	r.monitor.path = unwritableStatePath(t)
	stop := r.start(t)

	r.sender.await(t)
	awaitLogged(t, &logs, "the reported boot cannot be recorded, retrying")
	stop(t)
	if saved := r.load(t); saved.BootID != previousBoot {
		t.Fatalf("expected the boot to stay unrecorded while the state cannot be written, got %+v", saved)
	}
	assertNothingWritten(t, r.monitor.path)
}

func TestRunLogsAStopThatCannotBeMarked(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed(t, &state.State{BootID: runningBoot})
	var logs syncedBuffer
	r.monitor.logger = capturingLogger(&logs)
	r.monitor.Observe()
	r.monitor.path = unwritableStatePath(t)
	stop := r.start(t)
	r.sender.expectSilence(t)
	stop(t)

	assertLogged(t, &logs, "the clean stop cannot be recorded, the next boot is reported as unexpected")
	assertNothingWritten(t, r.monitor.path)
}

func TestRunWithoutAPendingReportOnlyWaitsForTheStop(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed(t, &state.State{BootID: runningBoot})

	r.monitor.Observe()
	stop := r.start(t)
	r.sender.expectSilence(t)
	stop(t)

	if saved := r.load(t); saved.StoppedAt == nil {
		t.Fatalf("expected the daemon stop to be marked as clean, got %+v", saved)
	}
}

func TestObserveSkipsAnUnidentifiableBoot(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	stoppedAt := startedAt.Add(-time.Minute)
	r.seed(t, &state.State{BootID: previousBoot, StoppedAt: &stoppedAt})
	r.monitor.read = func() (boot, error) { return boot{}, errors.New("proc is gone") }

	r.monitor.Observe()
	stop := r.start(t)
	r.sender.expectSilence(t)
	stop(t)

	if saved := r.load(t); saved.BootID != previousBoot || saved.StoppedAt == nil {
		t.Fatalf("expected an unidentifiable boot to leave the state alone, got %+v", saved)
	}
}

func TestRunRetriesRecordingUnrecordedBoot(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	var logs syncedBuffer
	r.monitor.logger = capturingLogger(&logs)
	var failures atomic.Int32
	failures.Store(3)
	r.monitor.update = func(path string, mutate func(*state.State)) error {
		if failures.Add(-1) >= 0 {
			return errors.New("temporary write failure")
		}
		return state.Update(path, mutate)
	}

	r.monitor.Observe()
	if r.monitor.recorded || r.monitor.running.id != runningBoot {
		t.Fatalf("expected running boot captured as unrecorded, got recorded=%v running=%+v", r.monitor.recorded, r.monitor.running)
	}

	stop := r.start(t)
	awaitLogged(t, &logs, "boot state recorded after previous write failure")
	if got := strings.Count(logs.String(), "the reported boot cannot be recorded, retrying"); got != 1 {
		t.Fatalf("expected a single error log for repeated persist failures, got %d in %q", got, logs.String())
	}
	stop(t)
	if saved := r.load(t); saved.BootID != runningBoot || saved.StoppedAt == nil {
		t.Fatalf("expected boot and clean stop recorded after retry, got %+v", saved)
	}
}

func TestObserveDefersTransientLoadFailureWithoutLosingReboot(t *testing.T) {
	t.Parallel()

	t.Run("transient error resolves to reboot report", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.seed(t, &state.State{BootID: previousBoot})
		var mode atomic.Int32
		mode.Store(1)
		var logs syncedBuffer
		r.monitor.logger = capturingLogger(&logs)
		r.monitor.load = func(path string) (state.State, error) {
			if mode.Load() == 1 {
				return state.State{}, errors.New("temporary EIO")
			}
			return state.Load(path)
		}

		r.monitor.Observe()
		if !r.monitor.undecided || r.monitor.recorded || r.monitor.pending {
			t.Fatalf("expected undecided monitor on transient load error, got %+v", r.monitor)
		}
		stop := r.start(t)
		r.sender.expectSilence(t)

		r.setClock(startedAt.Add(5 * time.Minute))
		mode.Store(0)
		msg := r.sender.await(t)
		if msg.ID != runningBoot {
			t.Fatalf("expected deferred reboot report for %s, got %+v", runningBoot, msg)
		}
		if !strings.Contains(msg.Body, "Boot Time: 2026-12-19 11:58:37\nUptime: 6m23s") {
			t.Fatalf("expected Boot Time and Uptime anchored at Observe time, got:\n%s", msg.Body)
		}
		r.awaitBoot(t)
		stop(t)
	})

	t.Run("transient error resolving to corrupt state starts fresh", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		var mode atomic.Int32
		mode.Store(1)
		r.monitor.load = func(string) (state.State, error) {
			if mode.Load() == 1 {
				return state.State{}, errors.New("temporary EIO")
			}
			return state.State{}, state.ErrCorrupt
		}

		r.monitor.Observe()
		stop := r.start(t)
		mode.Store(2)
		r.awaitBoot(t)
		r.sender.expectSilence(t)
		stop(t)
	})

	t.Run("stop while undecided exits cleanly", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.monitor.stateWait = time.Hour
		r.monitor.load = func(string) (state.State, error) {
			return state.State{}, errors.New("persistent EIO")
		}

		r.monitor.Observe()
		stop := r.start(t)
		stop(t)
	})
}
