package kernel

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestNewMonitorUsesSettingsAndIntervals(t *testing.T) {
	t.Parallel()

	monitor := NewMonitor(nil, nil, Settings{ServerName: serverName, StatePath: "state.json"}, newSink())
	if monitor.server != serverName || monitor.path != "state.json" || len(monitor.sinks) != 1 {
		t.Fatalf("unexpected monitor settings: %+v", monitor)
	}
	if monitor.heartbeat != heartbeatInterval || monitor.tick != progressInterval || monitor.grace != journal.BacklogGrace ||
		monitor.collectLimit != journal.BacklogLimit || monitor.streamBase != journal.RetryBase ||
		monitor.oversizedWindow != oversizedAlertWindow || monitor.stopTimeout != stopTimeout ||
		monitor.sendSlice != notify.SendSlice {
		t.Fatalf("unexpected monitor intervals: %+v", monitor)
	}
}

func TestElapsed(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		savedAt time.Time
		name    string
		want    time.Duration
	}{
		{name: "no heartbeat yet", want: 0},
		{name: "heartbeat before the epoch", savedAt: time.Unix(-1, 0), want: 0},
		{name: "daemon was down for two minutes", savedAt: started.Add(-2 * time.Minute), want: 2 * time.Minute},
		{name: "heartbeat from the future", savedAt: started.Add(time.Minute), want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := elapsed(tc.savedAt, started); got != tc.want {
				t.Fatalf("expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestLastHeartbeat(t *testing.T) {
	t.Parallel()

	beat := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		savedAt time.Time
		want    time.Time
		name    string
	}{
		{name: "no heartbeat yet"},
		{name: "heartbeat before the epoch", savedAt: time.Unix(-1, 0)},
		{name: "heartbeat", savedAt: beat, want: beat},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := lastHeartbeat(tc.savedAt); !got.Equal(tc.want) {
				t.Fatalf("expected %v as the point to resume from, got %v", tc.want, got)
			}
		})
	}
}

func TestPositionTracksSeenRecordsAndResets(t *testing.T) {
	t.Parallel()

	var current position
	stamped := time.UnixMicro(1)
	current.observe("c1", stamped)
	current.acked = "c1"
	current.persisted = "c1"
	current.observe("c2", time.Time{})
	if current.seen != "c2" || !current.seenAt.Equal(stamped) {
		t.Fatalf("expected the cursor to move and the stamp to stay, got %+v", current)
	}

	current.observe("c3", time.Unix(-1, 0))
	if current.seen != "c3" || !current.seenAt.Equal(stamped) {
		t.Fatalf("expected a stamp before the epoch to be ignored, got %+v", current)
	}

	current.reset()
	if current.seen != "" || current.acked != "" || current.persisted != "" {
		t.Fatalf("expected the position to reset, got %+v", current)
	}
}

func TestRunFirstRunFollowsTheLiveTail(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.start(t, episode{lines: []string{liveLine(t, 1, "net: link is up")}})
	h.sink.awaitRecords(t, 1)

	invocations := h.journal.invocations()
	if !strings.Contains(invocations[0], linesFlag) || !strings.Contains(invocations[0], kernelMatch) {
		t.Fatalf("expected the first run to follow the live kernel tail, got %q", invocations[0])
	}
	if strings.Contains(invocations[0], afterCursor) || strings.Contains(invocations[0], sincePrefix) {
		t.Fatalf("expected no resume arguments on the first run, got %q", invocations[0])
	}
	h.awaitCursor(t, cursorAt(1))
	h.expectSilence(t, 0)
}

func TestRunFirstRunReplaysNothingAsMissed(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.start(t, episode{lines: []string{kernelLine(t, cursorAt(1), time.Now().Add(-time.Hour), "old"), liveLine(t, 2, "new")}})
	records := h.sink.awaitRecords(t, 2)

	if records[0].Missed || records[1].Missed || h.sink.settleCount() != 0 {
		t.Fatalf("expected a first run to treat every record as live, got %+v", records)
	}
}

func TestRunResumesFromTheSavedKernelCursor(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.seed(t, savedCursor, time.Now().Add(-time.Minute))
	h.start(t, episode{lines: []string{liveLine(t, 8, "live")}})
	h.sink.awaitRecords(t, 1)

	h.assertInvocation(t, 0, afterCursor+savedCursor, kernelMatch)
	if invocations := h.journal.invocations()[0]; strings.Contains(invocations, linesFlag) {
		t.Fatalf("expected a resumed run not to start from the live tail, got %q", invocations)
	}
	h.awaitCursor(t, cursorAt(8))
	if current := h.loadState(t); current.Cursor != sshCursor {
		t.Fatalf("expected the SSH cursor to stay untouched, got %+v", current)
	}
}

func TestRunResumesFromItsOwnStartWhenTheFirstSessionEnds(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	started := h.trackStart()
	h.start(t,
		episode{fail: errors.New("journal is unavailable")},
		episode{lines: []string{liveLine(t, 3, "live")}},
	)
	h.sink.awaitRecords(t, 1)

	h.assertInvocation(t, 0, linesFlag)
	h.assertInvocation(t, 1, sinceFlag(started()))
	h.awaitCursor(t, cursorAt(3))
}

func TestRunReplaysTheHeartbeatWhenNoKernelCursorWasSaved(t *testing.T) {
	t.Parallel()

	savedAt := time.Now().Add(-2 * time.Minute)
	h := newHarness(t, newFakeSender(0))
	h.seed(t, "", savedAt)
	h.start(t, episode{lines: []string{
		kernelLine(t, cursorAt(1), savedAt.Add(time.Minute), "missed while down"),
		liveLine(t, 2, "live"),
	}})
	records := h.sink.awaitRecords(t, 2)
	settles := h.sink.awaitSettle(t)

	h.assertInvocation(t, 0, sinceFlag(savedAt), kernelMatch)
	if invocations := h.journal.invocations()[0]; strings.Contains(invocations, linesFlag) || strings.Contains(invocations, afterCursor) {
		t.Fatalf("expected the heartbeat to decide where the journal is read from, got %q", invocations)
	}
	if !records[0].Missed || records[1].Missed {
		t.Fatalf("expected the heartbeat interval to be replayed as missed before the live record, got %+v", records)
	}
	if len(settles) != 1 || settles[0] < 2*time.Minute-10*time.Second || settles[0] > 2*time.Minute+10*time.Second {
		t.Fatalf("expected one settle with the downtime, got %+v", settles)
	}
	h.awaitCursor(t, cursorAt(2))
}

func TestRunEndsAReplayThatNeverRunsDry(t *testing.T) {
	t.Parallel()

	missedAt := time.Now().Add(-time.Minute)
	lines := make([]string, 0, 60)
	for index := range 60 {
		lines = append(lines, kernelLine(t, cursorAt(index+2), missedAt, "old"))
	}
	h := newHarness(t, newFakeSender(0))
	h.monitor.grace = 5 * time.Second
	h.monitor.collectLimit = 300 * time.Millisecond
	h.seed(t, savedCursor, time.Now().Add(-2*time.Minute))
	h.start(t, episode{lines: lines, lineDelay: 50 * time.Millisecond})

	records := h.sink.awaitRecords(t, 20)
	if !records[0].Missed || records[len(records)-1].Missed {
		t.Fatalf("expected the replay to end at its limit and the remaining records to be live, got %+v", records)
	}
	if got := h.sink.settleCount(); got != 1 {
		t.Fatalf("expected a single settle once the limit passed, got %d", got)
	}
}

func TestRunStartsFromTheLiveTailWhenStateIsUnreadable(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	h := newHarness(t, newFakeSender(0))
	h.monitor.logger = capturingLogger(&logs)
	if err := os.WriteFile(h.path, []byte("{broken"), 0o600); err != nil {
		t.Fatalf("write broken state: %v", err)
	}
	h.start(t, episode{lines: []string{liveLine(t, 1, "live")}})
	h.sink.awaitRecords(t, 1)

	h.assertInvocation(t, 0, linesFlag)
	awaitLogged(t, &logs, unreadableLog)
}

func TestRunWithoutStatePathNeverPersists(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.monitor.path = ""
	h.start(t, episode{lines: []string{liveLine(t, 1, "live")}})
	h.sink.awaitRecords(t, 1)
	h.sink.awaitTicks(t, 3)

	if _, err := os.Stat(h.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no state file without a state path, got %v", err)
	}
}

func TestRunStopsTheSinksAndSavesTheCursor(t *testing.T) {
	t.Parallel()

	held := &scriptedSink{
		observe: func(Record) bool { return true },
		stop:    func(time.Time) bool { return false },
	}
	h := newHarness(t, newFakeSender(0), held)
	h.seed(t, savedCursor, time.Now().Add(-time.Minute))
	h.start(t, episode{lines: []string{liveLine(t, 8, "one"), liveLine(t, 9, "two")}})
	held.awaitRecords(t, 2)
	held.awaitTicks(t, 2)
	if current := h.loadState(t); current.KernelCursor != savedCursor {
		t.Fatalf("expected the cursor to wait for the sink, got %q", current.KernelCursor)
	}

	h.stop(t)

	if current := h.loadState(t); current.KernelCursor != cursorAt(9) {
		t.Fatalf("expected the stopped monitor to save the cursor its sinks accepted, got %q", current.KernelCursor)
	}
	if order := held.eventOrder(); order[len(order)-1] != "stop" {
		t.Fatalf("expected the sinks to be stopped last, got %v", order)
	}
}

func TestRunKeepsTheCursorWhileASinkStillOwesAReport(t *testing.T) {
	t.Parallel()

	held := &scriptedSink{
		observe: func(Record) bool { return true },
		stop:    func(time.Time) bool { return true },
	}
	h := newHarness(t, newFakeSender(0), held)
	h.seed(t, savedCursor, time.Now().Add(-time.Minute))
	h.start(t, episode{lines: []string{liveLine(t, 8, "one")}})
	held.awaitRecords(t, 1)

	h.stop(t)

	if current := h.loadState(t); current.KernelCursor != savedCursor {
		t.Fatalf("expected an owed report to keep the saved cursor, got %q", current.KernelCursor)
	}
	if order := held.eventOrder(); order[len(order)-1] != "stop" {
		t.Fatalf("expected the sink to be stopped anyway, got %v", order)
	}
}

func TestRunLeavesAnUnfinishedReplayWhole(t *testing.T) {
	t.Parallel()

	held := &scriptedSink{
		observe: func(Record) bool { return true },
		stop:    func(time.Time) bool { return true },
	}
	h := newHarness(t, newFakeSender(0), held)
	h.monitor.grace = time.Hour
	h.seed(t, savedCursor, time.Now().Add(-2*time.Minute))
	h.start(t, episode{lines: []string{kernelLine(t, cursorAt(1), time.Now().Add(-time.Hour), "old")}})
	held.awaitRecords(t, 1)

	h.stop(t)

	if got := held.settleCount(); got != 0 {
		t.Fatalf("expected the stopped monitor not to settle the replay, got %d settles", got)
	}
	if current := h.loadState(t); current.KernelCursor != savedCursor {
		t.Fatalf("expected the next start to replay the whole downtime, got cursor %q", current.KernelCursor)
	}
}

func TestRunStopSavesNothingThatIsAlreadySaved(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.seed(t, savedCursor, time.Now().Add(-time.Minute))
	h.start(t, episode{})
	h.sink.awaitTicks(t, 2)
	before := stateInode(t, h.path)

	h.stop(t)

	if after := stateInode(t, h.path); !os.SameFile(before, after) {
		t.Fatal("expected a stop without new records to leave the state file alone")
	}
}

func TestRunStopSavesNoEmptyCursor(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newFakeSender(0))
	h.start(t, episode{})
	h.sink.awaitTicks(t, 2)

	h.stop(t)

	if _, err := os.Stat(h.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected a stop before the first record to save nothing, got %v", err)
	}
}
