package oom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	memcgScope      = "Memory cgroup out of memory"
	systemScope     = "Out of memory"
	memcg           = "CONSTRAINT_MEMCG"
	systemWide      = "CONSTRAINT_NONE"
	scopeA          = "/system.slice/app-aaaa.scope"
	scopeB          = "/system.slice/app-bbbb.scope"
	invokerSuffix   = " invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL), order=0, oom_score_adj=0"
	forgedAudit     = `audit: type=1400 audit(1766655600.123:456): apparmor="DENIED" operation="open" profile="snap.app.app" name="/tmp/x`
	forgedAuditTail = `" pid=4242 comm="cat" requested_mask="r" denied_mask="r" fsuid=1000 ouid=0`
)

var (
	alertBase      = time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	errChannelDown = errors.New("notification channel is down")
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

type fakeSender struct {
	sent     []notify.Message
	mu       sync.Mutex
	failures int
	calls    int
}

func (s *fakeSender) Send(_ context.Context, message notify.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls++
	if s.failures > 0 {
		s.failures--
		return errChannelDown
	}
	s.sent = append(s.sent, message)
	return nil
}

func (s *fakeSender) messages() []notify.Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]notify.Message(nil), s.sent...)
}

func (s *fakeSender) fail() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failures++
}

type contextSender struct {
	onSend func(context.Context, notify.Message) error
}

func (s *contextSender) Send(ctx context.Context, message notify.Message) error {
	return s.onSend(ctx, message)
}

func replayMissedKills(t *testing.T, sink *Sink) {
	t.Helper()

	for _, record := range memcgEvent(alertBase.Add(-time.Hour)) {
		record.Missed = true
		sink.Observe(t.Context(), record)
	}
	second := killRecord("k5", alertBase.Add(-30*time.Minute), "cache-node", 502)
	second.Missed = true
	sink.Observe(t.Context(), second)
}

type rig struct {
	sink   *Sink
	sender *fakeSender
	now    time.Time
}

func newRig(window time.Duration, failures int) *rig {
	current := &rig{sender: &fakeSender{failures: failures}, now: alertBase}
	current.sink = NewSink(current.sender, Settings{ServerName: "srv", Window: window})
	current.sink.clock = func() time.Time { return current.now }
	return current
}

func (r *rig) observe(t *testing.T, records ...kernel.Record) {
	t.Helper()

	for _, record := range records {
		r.sink.Observe(t.Context(), record)
	}
}

func recordAt(cursor string, at time.Time, message string) kernel.Record {
	return kernel.Record{Cursor: cursor, At: at, Message: message}
}

func killText(scope, name string, pid, uid, score int) string {
	return fmt.Sprintf("%s: Killed process %d (%s) total-vm:2202009kB, anon-rss:492032kB, file-rss:4884kB, shmem-rss:0kB, UID:%d pgtables:192kB oom_score_adj:%d",
		scope, pid, name, uid, score)
}

func summaryText(constraint, oomMemcg, taskMemcg, task string, pid, uid int) string {
	return fmt.Sprintf("oom-kill:constraint=%s,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=%s,task_memcg=%s,task=%s,pid=%d,uid=%d",
		constraint, oomMemcg, taskMemcg, task, pid, uid)
}

func killRecord(cursor string, at time.Time, name string, pid int) kernel.Record {
	return recordAt(cursor, at, killText(memcgScope, name, pid, 1000, 200))
}

func memcgEvent(at time.Time) []kernel.Record {
	return []kernel.Record{
		recordAt("k1", at, "cache-node"+invokerSuffix),
		recordAt("k2", at, cgroupStatsPrefix+scopeA+":"),
		recordAt("k3", at, summaryText(memcg, scopeA, scopeA+"/init.scope", "worker", 501, 1000)),
		recordAt("k4", at, killText(memcgScope, "worker", 501, 1000, 200)),
	}
}

func observeAll(tracker *killContext, records []kernel.Record) []kill {
	var events []kill
	for _, record := range records {
		if event, killed := tracker.observe(record); killed {
			events = append(events, event)
		}
	}
	return events
}
