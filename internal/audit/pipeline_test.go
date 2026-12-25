package audit

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestPipelineStartsAtTheConfirmedPosition(t *testing.T) {
	t.Parallel()

	p := newPipeline(serverName, "c0", time.Time{}, 0)
	if p.seen != "c0" || p.acked != "c0" || p.persisted != "c0" || len(p.queue) != 0 {
		t.Fatalf("unexpected fresh pipeline: %+v", p)
	}
}

func TestPipelineStartsFromTheSavedBoundary(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	p := newPipeline(serverName, "", since, 0)
	if !p.since.Equal(since) || p.seen != "" || p.acked != "" {
		t.Fatalf("expected the pipeline to read from the saved boundary, got %+v", p)
	}
}

func TestPipelineResetCursorForgetsEveryStoredCursor(t *testing.T) {
	t.Parallel()

	p, base := resetPipeline()
	if p.seen != "" || p.acked != "" || p.persisted != "" || !p.since.Equal(base.Add(time.Minute)) {
		t.Fatalf("expected the cursor to be cleared in favour of the timestamp resume, got %+v", p)
	}
	if len(p.queue) != 2 || p.queue[0].cursor != "" || p.queue[1].cursor != "" || p.queue[1].backlog.latest[0].cursor != "" {
		t.Fatalf("expected no queued report to carry the cleared cursor, got %+v", p.queue)
	}

	p.settle(time.Minute, base.Add(time.Hour))
	for index, item := range p.queue {
		if item.cursor != "" {
			t.Fatalf("expected expanded report %d to stay without the cleared cursor, got %q", index, item.cursor)
		}
	}
}

func TestPipelineDeliveryAfterAResetConfirmsNoOldCursor(t *testing.T) {
	t.Parallel()

	p, base := resetPipeline()
	p.settle(time.Minute, base.Add(time.Hour))
	if _, err := p.deliver(t.Context(), newFakeSender(0), base.Add(time.Hour)); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if p.acked != "" || p.queue != nil {
		t.Fatalf("expected the delivery to confirm no cursor, got %q, %+v", p.acked, p.queue)
	}

	p.observe("c9", base.Add(2*time.Hour))
	takeKeyLogin(p, "gamma", strangerAddress, base.Add(2*time.Hour), base.Add(2*time.Hour))
	if _, err := p.deliver(t.Context(), newFakeSender(0), base.Add(2*time.Hour)); err != nil {
		t.Fatalf("deliver the later login: %v", err)
	}
	if p.acked != "c9" {
		t.Fatalf("expected a login read after the reset to confirm its own cursor, got %q", p.acked)
	}
}

func TestPipelineDeliverKeepsTheCursorWhenTheHeadHasNone(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	takeKeyLogin(p, "kappa", officeAddress, now, now)
	p.queue[0].cursor = ""

	if _, err := p.deliver(t.Context(), newFakeSender(0), now); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if p.acked != "c0" || p.queue != nil {
		t.Fatalf("expected the confirmed cursor to stay, got %q, %+v", p.acked, p.queue)
	}
}

func TestPipelineResumeAtStaysBehindWhatIsStillOwed(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	earlier := base.Add(-time.Hour)
	later := base.Add(time.Hour)
	tests := []struct {
		since time.Time
		want  time.Time
		name  string
		acked string
		owed  []time.Time
	}{
		{name: "nothing owed behind a confirmed cursor", acked: "c0"},
		{name: "first run owes nothing"},
		{name: "first run owes a login", owed: []time.Time{base}, want: base},
		{name: "owed login behind a confirmed cursor", acked: "c0", owed: []time.Time{base}, want: base},
		{name: "timestamp resume without a confirmed cursor", since: earlier, want: earlier},
		{name: "owed login older than the timestamp resume", since: later, owed: []time.Time{base}, want: base},
		{name: "timestamp resume older than the owed login", since: earlier, owed: []time.Time{base}, want: earlier},
		{name: "earliest owed login decides whatever the queue order", since: later, owed: []time.Time{later, base}, want: base},
		{name: "owed login behind a login without a usable time", acked: "c0", owed: []time.Time{{}, base}, want: base},
		{name: "owed login behind a login stamped before the epoch", acked: "c0", owed: []time.Time{time.Unix(-1, 0), base}, want: base},
		{name: "only logins without a usable time owed behind a confirmed cursor", acked: "c0", owed: []time.Time{{}}},
		{name: "timestamp resume behind a login without a usable time", since: earlier, owed: []time.Time{{}}, want: earlier},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newPipeline(serverName, tc.acked, tc.since, 0)
			for index, at := range tc.owed {
				p.observe(cursorAt(index+1), at)
				takeKeyLogin(p, "sigma", officeAddress, at, at)
			}
			got := p.resumeAt()
			if tc.want.IsZero() {
				if got != nil {
					t.Fatalf("expected no resume time, got %v", got)
				}
				return
			}
			if got == nil || !got.Equal(tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestPipelineSettleEndsTheTimestampResume(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	since := base.Add(-time.Hour)
	quiet := newPipeline(serverName, "", since, 0)
	owed := newPipeline(serverName, "", since, 0)
	owed.observe("c1", base)
	deferKeyLogin(owed, "root", strangerAddress, base)
	if got := owed.resumeAt(); got == nil || !got.Equal(since) {
		t.Fatalf("expected the replay to hold its boundary until it ends, got %v", got)
	}

	quiet.settle(time.Minute, base.Add(time.Minute))
	owed.settle(time.Minute, base.Add(time.Minute))

	if !quiet.since.IsZero() || quiet.resumeAt() != nil {
		t.Fatalf("expected an empty replay to leave no resume time behind, got since %v and %v", quiet.since, quiet.resumeAt())
	}
	if got := owed.resumeAt(); !owed.since.IsZero() || got == nil || !got.Equal(base) {
		t.Fatalf("expected the replayed login to hold the resume time at its own time, got since %v and %v", owed.since, got)
	}
}

func TestPipelineSkip(t *testing.T) {
	t.Parallel()

	now := time.Now()
	free := newPipeline(serverName, "c0", time.Time{}, 0)
	free.observe("c1", time.Time{})
	free.skip()
	if free.acked != "c1" {
		t.Fatalf("expected a free pipeline to confirm at once, got %q", free.acked)
	}

	busy := newPipeline(serverName, "c0", time.Time{}, 0)
	busy.observe("c1", time.Time{})
	takeKeyLogin(busy, "alpha", officeAddress, now, now)
	busy.observe("c2", time.Time{})
	busy.skip()
	if busy.acked != "c0" || len(busy.queue) != 1 || busy.queue[0].cursor != "c2" {
		t.Fatalf("expected the skip to coalesce into the pending notification cursor: %+v", busy)
	}

	delivered, err := busy.deliver(t.Context(), newFakeSender(0), now)
	if err != nil || !delivered || busy.acked != "c2" || busy.queue != nil || cap(busy.queue) != 0 {
		t.Fatalf("expected the skipped position to be confirmed and queue released, got %v, %v, %+v", delivered, err, busy)
	}
}

func TestPipelineCoalescesSkipsUnderBurst(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	takeKeyLogin(p, "burst", officeAddress, now, now)
	for index := 2; index <= 1001; index++ {
		p.observe(cursorAt(index), time.Time{})
		p.skip()
	}
	if len(p.queue) != 1 || p.queue[0].cursor != cursorAt(1001) {
		t.Fatalf("expected 1000 skips to coalesce into 1 entry with cursor %s, got len=%d cursor=%s",
			cursorAt(1001), len(p.queue), p.queue[0].cursor)
	}

	delivered, err := p.deliver(t.Context(), newFakeSender(0), now)
	if err != nil || !delivered || p.acked != cursorAt(1001) || p.queue != nil {
		t.Fatalf("expected queue drain to confirm last skipped cursor, got delivered=%v err=%v acked=%q", delivered, err, p.acked)
	}
}

func TestPipelineDeliversInOrderAndStopsOnFailure(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	takeKeyLogin(p, "alice", strangerAddress, now, now)
	p.observe("c2", time.Time{})
	p.skip()
	p.observe("c3", time.Time{})
	takeKeyLogin(p, "bob", officeAddress, now, now)

	sender := newFakeSender(1)
	delivered, err := p.deliver(t.Context(), sender, now)
	if !errors.Is(err, errChannelDown) || delivered || p.acked != "c0" || p.attempts != 1 || len(p.queue) != 2 {
		t.Fatalf("expected the failure to hold the position back, got %v, %v, %+v", delivered, err, p)
	}
	if got := sentMessages(sender); got != nil {
		t.Fatalf("expected nothing to be delivered, got %+v", got)
	}

	delivered, err = p.deliver(t.Context(), sender, now)
	if err != nil || !delivered || p.acked != "c3" || p.attempts != 0 || p.queue != nil {
		t.Fatalf("expected the retry to drain the queue, got %v, %v, %+v", delivered, err, p)
	}
	got := sentMessages(sender)
	if len(got) != 2 || !strings.Contains(got[0].Body, "User: alice") || !strings.Contains(got[1].Body, "User: bob") {
		t.Fatalf("expected staged order alice then bob, got %+v", got)
	}
}

func TestPipelineDeliverTellsASpentSliceFromAFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		acked     string
		cutAt     int
		queued    int
		attempts  int
		wantErr   bool
		delivered bool
	}{
		{name: "slice spent after a delivery", acked: "c1", cutAt: 2, queued: 1, delivered: true},
		{name: "slice spent on the first delivery", acked: "c0", cutAt: 1, queued: 2, attempts: 1, wantErr: true},
		{name: "slice already spent", acked: "c0", queued: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := time.Now()
			p := newPipeline(serverName, "c0", time.Time{}, 0)
			p.observe("c1", time.Time{})
			takeKeyLogin(p, "alice", strangerAddress, now, now)
			p.observe("c2", time.Time{})
			takeKeyLogin(p, "bob", officeAddress, now.Add(time.Second), now)

			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			sender := &contextSender{}
			sender.onSend = func(turn context.Context, _ notify.Message) error {
				if int(sender.calls.Load()) == tc.cutAt {
					cancel()
					return turn.Err()
				}
				return nil
			}
			if tc.cutAt == 0 {
				cancel()
			}

			delivered, err := p.deliver(ctx, sender, now)

			if delivered != tc.delivered || (err != nil) != tc.wantErr {
				t.Fatalf("expected delivered=%t and failed=%t, got %t and %v", tc.delivered, tc.wantErr, delivered, err)
			}
			if tc.wantErr && !errors.Is(err, context.Canceled) {
				t.Fatalf("expected the cut send to report the ended context, got %v", err)
			}
			if got := sender.calls.Load(); int(got) != tc.cutAt {
				t.Fatalf("expected %d sends, got %d", tc.cutAt, got)
			}
			if p.attempts != tc.attempts || len(p.queue) != tc.queued || p.acked != tc.acked {
				t.Fatalf("expected %d attempts, %d queued logins, and cursor %q, got %+v", tc.attempts, tc.queued, tc.acked, p)
			}
		})
	}
}

func TestPipelineDeliverWaitsForBacklogDecision(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	deferKeyLogin(p, "root", strangerAddress, now)
	p.observe("c2", time.Time{})
	takeKeyLogin(p, "liveuser", officeAddress, now, now)

	delivered, err := p.deliver(t.Context(), newFakeSender(0), now)
	if err != nil || delivered || p.acked != "c0" || len(p.queue) != 2 {
		t.Fatalf("expected the missed login to hold the queue, got %v, %v, %+v", delivered, err, p)
	}
}

func TestPipelineSettleReportsShortOutageOneByOne(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	deferKeyLogin(p, "deploy", officeAddress, at)
	p.observe("c2", time.Time{})
	p.skip()
	p.observe("c3", time.Time{})
	deferKeyLogin(p, "root", strangerAddress, at)
	p.observe("c4", time.Time{})
	p.skip()

	p.settle(2*time.Minute, at.Add(time.Hour))

	sender := newFakeSender(0)
	delivered, err := p.deliver(t.Context(), sender, at.Add(time.Hour))
	if err != nil || !delivered || p.acked != "c4" || p.queue != nil {
		t.Fatalf("expected the outage to be reported, got %v, %v, %+v", delivered, err, p)
	}
	first := <-sender.sent
	second := <-sender.sent
	if want := "Login Time: 2026-03-04 05:06:07"; !containsAll(first.Body, "User: deploy", want) || !containsAll(second.Body, "User: root", want) {
		t.Fatalf("expected individual notifications with the real login time, got %q and %q", first.Body, second.Body)
	}
}

func TestPipelineSettleSummarizesLongOutage(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	for index := range individualLimit + 1 {
		p.observe(cursorAt(index+2), time.Time{})
		deferKeyLogin(p, "user"+strconv.Itoa(index), strangerAddress, at.Add(time.Duration(index)*time.Second))
	}

	p.settle(3*time.Hour, at.Add(time.Hour))

	if len(p.queue) != 1 || p.queue[0].cursor != cursorAt(individualLimit+2) || p.queue[0].backlog != nil {
		t.Fatalf("expected one summary covering every missed login, got %+v", p.queue)
	}

	sender := newFakeSender(0)
	delivered, err := p.deliver(t.Context(), sender, at.Add(time.Hour))
	if err != nil || !delivered || p.acked != cursorAt(individualLimit+2) {
		t.Fatalf("expected the summary to be delivered, got %v, %v, %+v", delivered, err, p)
	}
	if summary := <-sender.sent; !containsAll(summary.Body, "First Login: 2026-03-04 05:06:07", "Downtime: 3h0m0s", "Logins while the monitor was down: 21") {
		t.Fatalf("unexpected summary %q", summary.Body)
	}
}

func TestPipelineBoundsBacklogMemory(t *testing.T) {
	t.Parallel()

	firstAt := time.Date(2026, time.March, 4, 1, 2, 3, 0, time.UTC)
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	total := individualLimit + 50
	for index := range total {
		p.observe(cursorAt(index+2), time.Time{})
		deferKeyLogin(p, "missed"+strconv.Itoa(index), officeAddress, firstAt.Add(time.Duration(index)*time.Second))
	}
	if len(p.queue) != 1 || p.queue[0].backlog == nil {
		t.Fatalf("expected single bounded backlog item, got len=%d", len(p.queue))
	}
	batch := p.queue[0].backlog
	if batch.total != total || len(batch.latest) != summaryListLimit || !batch.firstAt.Equal(firstAt) {
		t.Fatalf("unexpected batch state total=%d latest=%d firstAt=%v", batch.total, len(batch.latest), batch.firstAt)
	}

	p.settle(time.Minute, firstAt.Add(time.Hour))
	sender := newFakeSender(0)
	if _, err := p.deliver(t.Context(), sender, firstAt.Add(time.Hour)); err != nil {
		t.Fatalf("deliver summary: %v", err)
	}
	summary := <-sender.sent
	if !containsAll(summary.Body, "First Login: 2026-03-04 01:02:03", "Logins while the monitor was down: 70", "Showing the latest 20.", "missed69 from") {
		t.Fatalf("unexpected bounded summary:\n%s", summary.Body)
	}
	if strings.Contains(summary.Body, "missed49 from") {
		t.Fatalf("expected older entries beyond latest 20 to be omitted, got:\n%s", summary.Body)
	}
}

func TestPipelineSettleSummarizesFewLoginsAfterLongOutage(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	p := newPipeline(serverName, "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	deferKeyLogin(p, "deploy", officeAddress, at)
	p.observe("c2", time.Time{})
	deferKeyLogin(p, "root", strangerAddress, at.Add(time.Minute))

	p.settle(individualDowntime+time.Second, at.Add(time.Hour))

	sender := newFakeSender(0)
	if _, err := p.deliver(t.Context(), sender, at.Add(time.Hour)); err != nil {
		t.Fatalf("deliver summary: %v", err)
	}
	if summary := <-sender.sent; !containsAll(summary.Body, "First Login: 2026-03-04 05:06:07", "Logins while the monitor was down: 2") {
		t.Fatalf("expected a summary once the downtime is too long, got %q", summary.Body)
	}
}

func TestPipelineSettleIgnoresAnEmptyBacklog(t *testing.T) {
	t.Parallel()

	p := newPipeline(serverName, "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	p.skip()

	p.settle(time.Hour, time.Now())

	if p.acked != "c1" || len(p.queue) != 0 {
		t.Fatalf("expected an untouched pipeline, got %+v", p)
	}
}

func TestPipelineFoldsOverflowBeyondQueueLimit(t *testing.T) {
	t.Parallel()

	baseAt := time.Date(2026, time.March, 4, 8, 0, 0, 0, time.UTC)
	p := newPipeline("edge.example.com", "c0", time.Time{}, 0)
	overflowCount := 25
	total := queueLimit + overflowCount
	for index := range total {
		p.observe(cursorAt(index+1), time.Time{})
		takeKeyLogin(p, "acct"+strconv.Itoa(index), backupAddress, baseAt.Add(time.Duration(index)*time.Second), baseAt)
	}
	p.observe(cursorAt(total+1), time.Time{})
	p.skip()

	if len(p.queue) != queueLimit+1 || p.queue[queueLimit].overflow == nil {
		t.Fatalf("expected %d queue items ending in overflow batch, got len=%d", queueLimit+1, len(p.queue))
	}
	batch := p.queue[queueLimit].overflow
	wantFirstOverflow := baseAt.Add(time.Duration(queueLimit) * time.Second)
	if batch.total != overflowCount || !batch.firstAt.Equal(wantFirstOverflow) || p.queue[queueLimit].cursor != cursorAt(total+1) {
		t.Fatalf("unexpected overflow state total=%d firstAt=%v cursor=%q", batch.total, batch.firstAt, p.queue[queueLimit].cursor)
	}

	sender := newFakeSender(0)
	delivered, err := p.deliver(t.Context(), sender, baseAt.Add(time.Hour))
	if err != nil || !delivered || p.acked != cursorAt(total+1) || p.queue != nil {
		t.Fatalf("expected overflow delivery to drain queue, got delivered=%v err=%v acked=%q", delivered, err, p.acked)
	}

	got := sentMessages(sender)
	if len(got) != queueLimit+1 {
		t.Fatalf("expected %d messages (%d individual + 1 overflow), got %d", queueLimit+1, queueLimit, len(got))
	}
	last := got[len(got)-1]
	if last.Title != "🔐 Additional SSH Logins: edge.example.com" || !containsAll(last.Body,
		"First Login: "+wantFirstOverflow.Format(time.DateTime),
		"Additional logins while delivery was delayed: 25",
		"Showing the latest 20.",
		"acct88 from 198.51.100.7 (publickey)",
	) {
		t.Fatalf("unexpected overflow alert %q:\n%s", last.Title, last.Body)
	}
}

func TestPipelineTakeHonoursRepeatWindow(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, time.Hour)
	p.observe("c1", time.Time{})
	takeKeyLogin(p, "deploy", officeAddress, now, now)
	if _, err := p.deliver(t.Context(), newFakeSender(0), now); err != nil {
		t.Fatalf("deliver first: %v", err)
	}

	p.observe("c2", time.Time{})
	takeKeyLogin(p, "deploy", officeAddress, now.Add(time.Minute), now.Add(time.Minute))
	if p.acked != "c2" {
		t.Fatalf("expected the repeated identity to be silenced, got %+v", p)
	}

	p.observe("c3", time.Time{})
	takeKeyLogin(p, "backup", officeAddress, now.Add(time.Minute), now.Add(time.Minute))
	p.observe("c4", time.Time{})
	takeKeyLogin(p, "deploy", officeAddress, now.Add(2*time.Hour), now.Add(2*time.Hour))

	sender := newFakeSender(0)
	if _, err := p.deliver(t.Context(), sender, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("deliver rest: %v", err)
	}
	got := sentMessages(sender)
	if len(got) != 2 || !strings.Contains(got[0].Body, "User: backup") || !strings.Contains(got[1].Body, "User: deploy") || p.acked != "c4" {
		t.Fatalf("expected only new and expired identities, got %+v, %+v", got, p)
	}
}

func TestPipelineDeferLoginHonoursRepeatWindow(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, time.Hour)
	p.observe("c1", time.Time{})
	takeKeyLogin(p, "deploy", officeAddress, now, now)
	if _, err := p.deliver(t.Context(), newFakeSender(0), now); err != nil {
		t.Fatalf("deliver first: %v", err)
	}

	p.observe("c2", time.Time{})
	deferKeyLogin(p, "deploy", officeAddress, now)
	if p.acked != "c2" || len(p.queue) != 0 {
		t.Fatalf("expected the repeated missed login to be silenced, got %+v", p)
	}

	p.observe("c3", time.Time{})
	deferKeyLogin(p, "root", strangerAddress, now)
	if len(p.queue) != 1 {
		t.Fatalf("expected a new missed login to be staged, got %+v", p)
	}
}

func TestPipelineDeliverSuppressesQueuedRepeats(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, time.Hour)
	p.observe("c1", time.Time{})
	takeKeyLogin(p, "repeat-user", officeAddress, now, now)
	p.observe("c2", time.Time{})
	takeKeyLogin(p, "repeat-user", officeAddress, now.Add(time.Second), now.Add(time.Second))
	p.observe("c3", time.Time{})
	takeKeyLogin(p, "other-user", backupAddress, now.Add(2*time.Second), now.Add(2*time.Second))

	sender := newFakeSender(0)
	delivered, err := p.deliver(t.Context(), sender, now.Add(3*time.Second))
	if err != nil || !delivered || p.acked != "c3" || p.queue != nil {
		t.Fatalf("expected queued repeats to be suppressed on delivery, got %v, %v, acked=%q", delivered, err, p.acked)
	}
	got := sentMessages(sender)
	if len(got) != 2 || !strings.Contains(got[0].Body, "User: repeat-user") || !strings.Contains(got[1].Body, "User: other-user") {
		t.Fatalf("expected exactly one repeat-user and one other-user alert, got %+v", got)
	}

	backlogPipe := newPipeline(serverName, "c0", time.Time{}, time.Hour)
	backlogPipe.observe("c1", time.Time{})
	deferKeyLogin(backlogPipe, "burst-user", officeAddress, now)
	backlogPipe.observe("c2", time.Time{})
	deferKeyLogin(backlogPipe, "burst-user", officeAddress, now.Add(time.Second))
	backlogPipe.settle(time.Minute, now.Add(2*time.Second))

	backlogSender := newFakeSender(0)
	delivered, err = backlogPipe.deliver(t.Context(), backlogSender, now.Add(3*time.Second))
	if err != nil || !delivered || backlogPipe.acked != "c2" || backlogPipe.queue != nil {
		t.Fatalf("expected short backlog duplicates to be suppressed on delivery, got %v, %v, acked=%q", delivered, err, backlogPipe.acked)
	}
	if backlogGot := sentMessages(backlogSender); len(backlogGot) != 1 || !strings.Contains(backlogGot[0].Body, "User: burst-user") {
		t.Fatalf("expected one burst-user notification from short backlog, got %+v", backlogGot)
	}
}

func TestPipelineRecentCacheBoundsSizeAndEvictsOldest(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline(serverName, "c0", time.Time{}, time.Hour)
	for index := range recentLimit + 10 {
		p.recent.remember("id-"+strconv.Itoa(index), now.Add(time.Duration(index)*time.Millisecond))
	}
	if len(p.recent.entries) != recentLimit {
		t.Fatalf("expected recent cache bounded at %d, got %d", recentLimit, len(p.recent.entries))
	}

	checkAt := now.Add(2000 * time.Millisecond)
	if !p.repeatable("id-0", checkAt) || !p.repeatable("id-9", checkAt) {
		t.Fatal("expected the oldest 10 entries to be evicted when capacity exceeded")
	}
	if p.repeatable("id-10", checkAt) || p.repeatable("id-1033", checkAt) {
		t.Fatal("expected newest entries within limit to stay suppressed")
	}

	p.recent.remember("id-10", checkAt)
	p.recent.remember("id-extra", checkAt.Add(time.Millisecond))
	if p.repeatable("id-10", checkAt.Add(2*time.Millisecond)) || !p.repeatable("id-11", checkAt.Add(2*time.Millisecond)) {
		t.Fatal("expected refreshing id-10 to move it to front and evict id-11 instead")
	}

	afterWindow := checkAt.Add(2 * time.Hour)
	p.recent.remember("fresh", afterWindow)
	if len(p.recent.entries) != 1 || !p.repeatable("id-extra", afterWindow) {
		t.Fatalf("expected expired identities to be pruned, got len=%d", len(p.recent.entries))
	}
}

func TestSendRetryDelay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		attempts int
		want     time.Duration
	}{
		{attempts: 1, want: 5 * time.Second},
		{attempts: 2, want: 10 * time.Second},
		{attempts: 3, want: 20 * time.Second},
		{attempts: 4, want: 40 * time.Second},
		{attempts: 5, want: 80 * time.Second},
		{attempts: 6, want: 160 * time.Second},
		{attempts: 7, want: maxSendDelay},
		{attempts: 60, want: maxSendDelay},
	}

	for _, tc := range tests {
		if got := sendRetryDelay(sendRetryBase, tc.attempts); got != tc.want {
			t.Fatalf("attempt %d: expected %s, got %s", tc.attempts, tc.want, got)
		}
	}
	if got := sendRetryDelay(time.Hour, 1); got != maxSendDelay {
		t.Fatalf("expected the ceiling to hold, got %s", got)
	}
}

type recordedSendSender struct {
	seen         []notify.Message
	succeedFirst int
	failNext     int
}

func (s *recordedSendSender) Send(_ context.Context, msg notify.Message) error {
	s.seen = append(s.seen, msg)
	if s.succeedFirst > 0 {
		s.succeedFirst--
		return nil
	}
	if s.failNext > 0 {
		s.failNext--
		return errChannelDown
	}
	return nil
}

func TestPipelinePreservesMessageIDAcrossRetries(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline("pipe.example.org", "c0", time.Time{}, 0)
	p.observe("c1", time.Time{})
	takeKeyLogin(p, "deploy", officeAddress, now, now)
	p.observe("c2", time.Time{})
	takeKeyLogin(p, "backup", backupAddress, now.Add(time.Second), now.Add(time.Second))

	sender := &recordedSendSender{failNext: 1}
	if _, err := p.deliver(t.Context(), sender, now); err == nil {
		t.Fatal("expected initial delivery failure")
	}
	if _, err := p.deliver(t.Context(), sender, now.Add(2*time.Second)); err != nil {
		t.Fatalf("expected retry delivery to succeed, got %v", err)
	}
	if len(sender.seen) != 3 {
		t.Fatalf("expected 3 delivery calls (failed + retried + second login), got %d", len(sender.seen))
	}
	if sender.seen[0].ID == "" || sender.seen[0].ID != sender.seen[1].ID {
		t.Fatalf("expected retried login to preserve message ID, got %q then %q", sender.seen[0].ID, sender.seen[1].ID)
	}
	if sender.seen[2].ID == "" || sender.seen[2].ID == sender.seen[0].ID {
		t.Fatalf("expected second login to have a distinct ID, got %q", sender.seen[2].ID)
	}
}

func TestPipelineOverflowUpdatesIDOnlyWhenBatchChanges(t *testing.T) {
	t.Parallel()

	now := time.Now()
	p := newPipeline("overflow.example.net", "c0", time.Time{}, 0)
	for index := range queueLimit + 1 {
		p.observe(cursorAt(index+1), time.Time{})
		takeKeyLogin(p, "acct"+strconv.Itoa(index), officeAddress, now.Add(time.Duration(index)*time.Second), now)
	}
	overflowSender := &recordedSendSender{succeedFirst: queueLimit, failNext: 1}
	if _, err := p.deliver(t.Context(), overflowSender, now); err == nil {
		t.Fatal("expected queued individual sends to fail at tail overflow")
	}
	if len(p.queue) != 1 || p.queue[0].overflow == nil {
		t.Fatalf("expected overflow batch at head, got len=%d", len(p.queue))
	}

	unchangedSender := &recordedSendSender{failNext: 1}
	if _, err := p.deliver(t.Context(), unchangedSender, now); err == nil {
		t.Fatal("expected unchanged overflow retry to fail")
	}

	p.observe(cursorAt(queueLimit+2), time.Time{})
	takeKeyLogin(p, "acct-extra", backupAddress, now.Add(time.Minute), now.Add(time.Minute))
	if _, err := p.deliver(t.Context(), overflowSender, now.Add(time.Minute)); err != nil {
		t.Fatalf("expected updated overflow delivery to succeed, got %v", err)
	}

	if len(overflowSender.seen) != queueLimit+2 || len(unchangedSender.seen) != 1 {
		t.Fatalf("unexpected overflow attempts: %d, %d", len(overflowSender.seen), len(unchangedSender.seen))
	}
	firstOverflowID := overflowSender.seen[queueLimit].ID
	if firstOverflowID == "" || unchangedSender.seen[0].ID != firstOverflowID {
		t.Fatalf("expected unchanged overflow retry to keep ID %q, got %q", firstOverflowID, unchangedSender.seen[0].ID)
	}
	updatedOverflowID := overflowSender.seen[queueLimit+1].ID
	if updatedOverflowID == "" || firstOverflowID == updatedOverflowID {
		t.Fatalf("expected overflow ID to change after folding another login, got %q -> %q", firstOverflowID, updatedOverflowID)
	}
}
