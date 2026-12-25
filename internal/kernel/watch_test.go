package kernel

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestWatchDeliversRecordsInOrderAndPersistsTheLastCursor(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.start(t, episode{lines: []string{liveLine(t, 1, "one"), "broken", liveLine(t, 2, "two")}})
	records := h.sink.awaitRecords(t, 2)

	if len(records) != 2 || records[0].Cursor != cursorAt(1) || records[0].Message != "one" || records[1].Cursor != cursorAt(2) || records[1].Message != "two" {
		t.Fatalf("expected the usable records in journal order, got %+v", records)
	}
	if records[0].Missed || records[0].At.IsZero() {
		t.Fatalf("expected live records with their timestamps, got %+v", records)
	}
	h.awaitCursor(t, cursorAt(2))
	if h.progress.Load() == 0 {
		t.Fatal("expected the monitor to report progress")
	}
}

func TestWatchHoldsTheCursorWhileASinkIsPending(t *testing.T) {
	t.Parallel()

	var released atomic.Bool
	sink := &scriptedSink{
		observe: func(Record) bool { return true },
		tick:    func(time.Time) bool { return !released.Load() },
	}
	h := newHarness(t, newFakeSender(0), sink)
	h.seed(t, savedCursor, time.Now())
	h.start(t, episode{lines: []string{liveLine(t, 8, "one"), liveLine(t, 9, "two"), liveLine(t, 10, "three")}})
	sink.awaitRecords(t, 3)
	sink.awaitTicks(t, 3)

	if current := h.loadState(t); current.KernelCursor != savedCursor {
		t.Fatalf("expected the cursor to wait for the sink, got %q", current.KernelCursor)
	}

	released.Store(true)
	h.awaitCursor(t, cursorAt(10))
}

func TestWatchWaitsForEverySink(t *testing.T) {
	t.Parallel()

	var released atomic.Bool
	held := &scriptedSink{
		observe: func(Record) bool { return true },
		tick:    func(time.Time) bool { return !released.Load() },
		settle:  func(time.Duration) bool { return true },
	}
	eager := newSink()
	h := newHarness(t, newFakeSender(0), eager, held)
	h.seed(t, savedCursor, time.Now())
	h.start(t, episode{lines: []string{liveLine(t, 8, "one")}})
	held.awaitRecords(t, 1)
	held.awaitTicks(t, 2)

	if current := h.loadState(t); current.KernelCursor != savedCursor {
		t.Fatalf("expected the slowest sink to hold the cursor, got %q", current.KernelCursor)
	}

	released.Store(true)
	h.awaitCursor(t, cursorAt(8))
}

func TestWatchReplaysOlderRecordsAsMissedAndSettlesAfterTheGrace(t *testing.T) {
	t.Parallel()

	started := time.Now()
	h := newHarness(t, newFakeSender(0))
	h.seed(t, savedCursor, started.Add(-2*time.Minute))
	old := started.Add(-time.Hour)
	h.start(t, episode{lines: []string{kernelLine(t, cursorAt(1), old, "old one"), kernelLine(t, cursorAt(2), old, "old two")}})
	records := h.sink.awaitRecords(t, 2)

	if !records[0].Missed || !records[1].Missed {
		t.Fatalf("expected replayed records to be marked as missed, got %+v", records)
	}
	settles := h.sink.awaitSettle(t)
	if len(settles) != 1 || settles[0] < 2*time.Minute-10*time.Second || settles[0] > 2*time.Minute+10*time.Second {
		t.Fatalf("expected one settle with the downtime, got %+v", settles)
	}
	h.awaitCursor(t, cursorAt(2))
	if got := h.sink.settleCount(); got != 1 {
		t.Fatalf("expected a single settle, got %d", got)
	}
}

func TestWatchSettlesWhenALiveRecordArrivesDuringTheReplay(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.seed(t, savedCursor, time.Now().Add(-time.Minute))
	old := time.Now().Add(-time.Hour)
	h.start(t, episode{lines: []string{kernelLine(t, cursorAt(1), old, "old"), liveLine(t, 2, "live")}})
	records := h.sink.awaitRecords(t, 2)
	h.sink.awaitSettle(t)

	if !records[0].Missed || records[1].Missed {
		t.Fatalf("expected only the replayed record to be missed, got %+v", records)
	}
	if order := h.sink.eventOrder(); !slices.Equal(order, []string{"observe " + cursorAt(1), "settle", "observe " + cursorAt(2)}) {
		t.Fatalf("expected the replay to settle before the live record, got %v", order)
	}

	time.Sleep(h.monitor.grace + 100*time.Millisecond)
	if got := h.sink.settleCount(); got != 1 {
		t.Fatalf("expected the closed replay not to settle again, got %d", got)
	}
}

func TestWatchAlertsOnceOnOversizedJournalRecordsAndContinues(t *testing.T) {
	t.Parallel()

	huge := strings.Repeat("a", journal.LineLimit+512)
	h := newHarness(t, newFakeSender(0))
	h.start(t, episode{lines: []string{
		liveLine(t, 2, huge),
		liveLine(t, 3, huge),
		liveLine(t, 5, "after"),
	}})
	records := h.sink.awaitRecords(t, 1)

	alert := h.await(t)
	if alert.Category != notify.CategoryHealthcheck || alert.Title != kernelAlert ||
		!strings.Contains(alert.Body, "Skipped an oversized kernel journal record") || !strings.Contains(alert.Body, "limit 262144 bytes") {
		t.Fatalf("unexpected oversized alert %+v", alert)
	}
	if len(records) != 1 || records[0].Cursor != cursorAt(5) {
		t.Fatalf("expected the stream to continue after the oversized records, got %+v", records)
	}
	h.awaitCursor(t, cursorAt(5))
	h.expectSilence(t, 1)
	if got := len(h.journal.invocations()); got != 1 {
		t.Fatalf("expected the journal stream to continue without restarting, got %d sessions", got)
	}
}

func TestWatchContinuesWhenOversizedAlertCannotBeSent(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	huge := strings.Repeat("a", journal.LineLimit+512)
	h := newHarness(t, newFakeSender(1))
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, episode{lines: []string{liveLine(t, 2, huge), liveLine(t, 3, "after")}})

	awaitLogged(t, &logs, "oversized kernel journal alert cannot be delivered")
	h.awaitCursor(t, cursorAt(3))
	h.expectSilence(t, 0)
}

func TestWatchRetriesPersistAfterTemporaryStateFailure(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	h := newHarness(t, newFakeSender(0))
	stateDir := filepath.Join(filepath.Dir(h.path), "delayed")
	h.path = filepath.Join(stateDir, "state.json")
	h.monitor.path = h.path
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, episode{lines: []string{liveLine(t, 2, "live")}})

	h.sink.awaitRecords(t, 1)
	awaitLogged(t, &logs, persistError)

	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create delayed state dir: %v", err)
	}
	h.awaitCursor(t, cursorAt(2))
}

func TestWatchStopsWithContext(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.start(t, episode{lines: []string{liveLine(t, 1, "live")}})
	h.sink.awaitRecords(t, 1)

	h.stop(t)
}

func TestWatchKeepsReportingProgressWhileASinkStalls(t *testing.T) {
	t.Parallel()

	stalled := &contextSink{onCall: func(ctx context.Context, _ string) {
		<-ctx.Done()
	}}
	h := newHarness(t, newFakeSender(0), stalled)
	h.monitor.sendSlice = 20 * time.Millisecond
	h.start(t, episode{lines: []string{liveLine(t, 3, "stalled")}})

	awaitProgress(t, &h.progress, 8)
}

func TestMonitorBoundsEverySendWithASlice(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		call func(context.Context, *Monitor)
		name string
	}{
		{name: "observed record", call: func(ctx context.Context, m *Monitor) {
			m.handle(ctx, journal.Entry{Cursor: "k=quiet;i=1", At: now, Message: "quiet"}, &position{}, &journal.Backlog{}, now, nil)
		}},
		{name: "sink tick", call: func(ctx context.Context, m *Monitor) {
			m.tickSinks(ctx, now)
		}},
		{name: "replay settle", call: func(ctx context.Context, m *Monitor) {
			m.settle(ctx, &journal.Backlog{})
		}},
		{name: "oversized alert", call: func(ctx context.Context, m *Monitor) {
			var last time.Time
			m.handleOversized(ctx, &last, journal.LineLimit+1)
		}},
		{name: "stream alert", call: func(ctx context.Context, m *Monitor) {
			m.selfAlert(ctx, 5, nil)
		}},
	}
	modes := []struct {
		name  string
		slice time.Duration
	}{
		{name: "with a slice", slice: notify.SendSlice},
		{name: "without a slice"},
	}

	for _, tc := range tests {
		for _, mode := range modes {
			t.Run(tc.name+" "+mode.name, func(t *testing.T) {
				t.Parallel()

				var left []time.Duration
				var bounded []bool
				record := func(ctx context.Context) {
					remaining, ok := deadlineIn(ctx)
					left = append(left, remaining)
					bounded = append(bounded, ok)
				}
				sink := &contextSink{onCall: func(ctx context.Context, _ string) {
					record(ctx)
				}}
				sender := &contextSender{onSend: func(ctx context.Context, _ notify.Message) error {
					record(ctx)
					return nil
				}}
				monitor := NewMonitor(nil, sender, Settings{ServerName: serverName}, sink)
				monitor.sendSlice = mode.slice

				tc.call(t.Context(), monitor)

				if len(left) != 1 || bounded[0] != (mode.slice > 0) {
					t.Fatalf("expected one call bounded=%t, got remaining %v with deadlines %v", mode.slice > 0, left, bounded)
				}
				if bounded[0] && (left[0] > notify.SendSlice || left[0] < notify.SendSlice-time.Second) {
					t.Fatalf("expected the call to be bounded by %v, got %v left", notify.SendSlice, left[0])
				}
			})
		}
	}
}

func TestMonitorHandleReportsProgressBetweenASettleAndTheSinks(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		name  string
		after time.Duration
		want  int32
	}{
		{name: "replay that keeps going", after: -time.Minute, want: 1},
		{name: "replay that ends on the record", after: time.Minute, want: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var reports atomic.Int32
			observed := int32(-1)
			sink := &contextSink{onCall: func(_ context.Context, call string) {
				if call == "observe" {
					observed = reports.Load()
				}
			}}
			monitor := NewMonitor(nil, nil, Settings{ServerName: serverName}, sink)

			monitor.handle(t.Context(), journal.Entry{Cursor: "k=fresh;i=1", At: started.Add(tc.after), Message: "fresh"},
				&position{}, journal.NewBacklog(time.Minute, true, time.Hour), started, func() { reports.Add(1) })

			if observed != tc.want {
				t.Fatalf("expected the sinks to see %d progress reports, got %d", tc.want, observed)
			}
		})
	}
}

func TestConfirmWaitsForEverySink(t *testing.T) {
	t.Parallel()

	held := &scriptedSink{pending: true}
	monitor := NewMonitor(nil, nil, Settings{}, held, newSink())
	current := &position{seen: "c2", acked: "c0", persisted: "c0"}
	if !monitor.confirm(current, false) || current.acked != "c0" {
		t.Fatalf("expected the position to wait for the pending sink, got %+v", current)
	}

	held.mu.Lock()
	held.pending = false
	held.mu.Unlock()
	if monitor.confirm(current, true) || current.acked != "c2" {
		t.Fatalf("expected the position to be acknowledged once no sink is pending, got %+v", current)
	}
}

func TestPersistSavesNeitherAnEmptyNorAnUnchangedCursor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		acked     string
		persisted string
		want      string
		rewritten bool
	}{
		{name: "cleared cursor leaves the saved one", persisted: savedCursor, want: savedCursor},
		{name: "unchanged cursor is not saved twice", acked: savedCursor, persisted: savedCursor, want: savedCursor},
		{name: "new cursor", acked: cursorAt(9), persisted: savedCursor, want: cursorAt(9), rewritten: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, newFakeSender(0))
			h.seed(t, savedCursor, time.Now().Add(-time.Minute))
			before := stateInode(t, h.path)
			current := &position{acked: tc.acked, persisted: tc.persisted}

			h.monitor.persist(current)

			if got := h.loadState(t).KernelCursor; got != tc.want || current.persisted != tc.want {
				t.Fatalf("expected the cursor %q on disk and in memory, got %q and %q", tc.want, got, current.persisted)
			}
			if rewritten := !os.SameFile(before, stateInode(t, h.path)); rewritten != tc.rewritten {
				t.Fatalf("expected the state to be rewritten %v, got %v", tc.rewritten, rewritten)
			}
		})
	}
}
