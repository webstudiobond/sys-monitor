package kernel

import (
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func failingEpisodes(failures int, cause error, recovery episode) []episode {
	episodes := make([]episode, 0, failures+1)
	for range failures {
		episodes = append(episodes, episode{fail: cause})
	}
	return append(episodes, recovery)
}

func TestRunAlertsOnceWhenTheStreamKeepsFailing(t *testing.T) {
	t.Parallel()

	episodes := failingEpisodes(journal.FailureThreshold+2, errors.New("journal is sealed"),
		episode{lines: []string{liveLine(t, 2, "recovered")}})

	h := newHarness(t, newFakeSender(0))
	h.start(t, episodes...)

	alert := h.await(t)
	if alert.Category != notify.CategoryHealthcheck || alert.Title != kernelAlert ||
		!strings.Contains(alert.Body, "failed 5 times in a row") || !strings.Contains(alert.Body, "Last error: journal is sealed") {
		t.Fatalf("unexpected stream alert %+v", alert)
	}
	h.sink.awaitRecords(t, 1)
	h.awaitSessions(t, journal.FailureThreshold+3)
	h.expectSilence(t, 1)
}

func TestRunRecoversWhenStreamAlertCannotBeSent(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	episodes := failingEpisodes(journal.FailureThreshold, errors.New("journal is sealed"),
		episode{lines: []string{liveLine(t, 2, "recovered")}})

	h := newHarness(t, newFakeSender(1))
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, episodes...)

	awaitLogged(t, &logs, "kernel journal stream alert cannot be delivered")
	h.sink.awaitRecords(t, 1)
	h.awaitCursor(t, cursorAt(2))
	h.expectSilence(t, 0)
}

func TestRunClearsACorruptCursorAfterRepeatedFailures(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	savedAt := time.Now().Add(-2 * time.Minute)
	episodes := failingEpisodes(journal.FailureThreshold, errors.New("cursor is not accepted"),
		episode{lines: []string{
			kernelLine(t, cursorAt(10), savedAt.Add(time.Minute), "missed while down"),
			liveLine(t, 11, "recovered"),
		}})

	h := newHarness(t, newFakeSender(0))
	h.monitor.logger = capturingLogger(&logs)
	h.seed(t, "corrupt-cursor", savedAt)
	h.start(t, episodes...)

	h.await(t)
	h.awaitSessions(t, journal.FailureThreshold+1)
	for index := range journal.FailureThreshold {
		h.assertInvocation(t, index, afterCursor+"corrupt-cursor")
	}
	h.assertInvocation(t, journal.FailureThreshold, sinceFlag(savedAt))
	if invocations := h.journal.invocations()[journal.FailureThreshold]; strings.Contains(invocations, afterCursor) {
		t.Fatalf("expected the corrupt cursor to be cleared on fallback, got %q", invocations)
	}
	awaitLogged(t, &logs, "clearing failing kernel journal cursor")
	records := h.sink.awaitRecords(t, 2)
	settles := h.sink.awaitSettle(t)
	if !records[0].Missed || records[1].Missed {
		t.Fatalf("expected the downtime to be replayed as missed before the live record, got %+v", records)
	}
	if len(settles) != 1 || settles[0] < 2*time.Minute-10*time.Second || settles[0] > 2*time.Minute+10*time.Second {
		t.Fatalf("expected one settle with the downtime, got %+v", settles)
	}
	h.awaitCursor(t, cursorAt(11))
}

func TestRunKeepsTheSavedCursorWhenAResetSinkSettles(t *testing.T) {
	t.Parallel()

	var released atomic.Bool
	var logs syncedBuffer
	cause := errors.New("stream dropped")
	held := &scriptedSink{
		observe: func(Record) bool { return true },
		tick:    func(time.Time) bool { return !released.Load() },
	}
	h := newHarness(t, newFakeSender(0), held)
	h.monitor.logger = capturingLogger(&logs)
	h.seed(t, savedCursor, time.Now().Add(-time.Minute))
	before := stateInode(t, h.path)
	h.start(t, append([]episode{{lines: []string{liveLine(t, 8, "held")}, fail: cause}},
		failingEpisodes(journal.FailureThreshold-1, cause, episode{})...)...)

	held.awaitRecords(t, 1)
	awaitLogged(t, &logs, "clearing failing kernel journal cursor")
	held.awaitTicks(t, 1)
	released.Store(true)
	held.awaitTicks(t, 4)

	if after := stateInode(t, h.path); !os.SameFile(before, after) {
		t.Fatal("expected a sink that settles after the cursor was cleared not to save the cleared position")
	}
	if current := h.loadState(t); current.KernelCursor != savedCursor {
		t.Fatalf("expected the saved cursor to stay, got %q", current.KernelCursor)
	}
}

func TestRunStartsANewOutageCountAfterAStableSession(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	var ticks atomic.Int64
	h := newHarness(t, newFakeSender(0))
	h.monitor.clock = func() time.Time {
		return base.Add(time.Duration(ticks.Add(1)) * journal.StableSession)
	}
	h.monitor.logger = capturingLogger(&logs)
	h.start(t,
		episode{fail: errors.New("stream ended after a stable run")},
		episode{lines: []string{liveLine(t, 1, "stable")}},
	)

	h.sink.awaitRecords(t, 1)
	awaitLogged(t, &logs, "attempt=1")
	h.awaitSessions(t, 2)
	h.expectSilence(t, 0)
}

func TestRunStopsWhileWaitingToRestart(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	h := newHarness(t, newFakeSender(0))
	h.monitor.streamBase = time.Hour
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, episode{fail: errors.New("journal is sealed")})
	awaitLogged(t, &logs, "kernel journal stream ended, restarting")

	h.stop(t)

	if got := len(h.journal.invocations()); got != 1 {
		t.Fatalf("expected the monitor to wait before it restarts the stream, got %d sessions", got)
	}
}
