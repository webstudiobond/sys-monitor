package oom

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func sampleKills(count int, start time.Time) []*kill {
	events := make([]*kill, 0, count)
	for index := range count {
		events = append(events, &kill{
			at:       start.Add(time.Duration(index) * time.Minute),
			name:     fmt.Sprintf("proc-%d", index),
			pid:      uint32(600 + index),
			oomMemcg: scopeA,
		})
	}
	return events
}

func TestBatchKeepsTheLatestKills(t *testing.T) {
	t.Parallel()

	var current batch
	for _, event := range sampleKills(digestListSize+2, alertBase) {
		current.add(event)
	}

	if current.total != digestListSize+2 || len(current.latest) != digestListSize || current.id == "" {
		t.Fatalf("expected %d kills with %d kept examples, got %+v", digestListSize+2, digestListSize, current)
	}
	if !current.firstAt.Equal(alertBase) || !current.lastAt.Equal(alertBase.Add(time.Duration(digestListSize+1)*time.Minute)) {
		t.Fatalf("expected the period to span every kill, got %s to %s", current.firstAt, current.lastAt)
	}
	for index, event := range current.latest {
		if event.pid != uint32(602+index) {
			t.Fatalf("expected the latest kills to be kept in order, got pid %d at %d", event.pid, index)
		}
	}
}

func TestBatchAbsorbsAnotherBatch(t *testing.T) {
	t.Parallel()

	later := alertBase.Add(time.Hour)
	older := &batch{downtime: time.Minute}
	older.add(&kill{at: alertBase, pid: 1})
	newer := &batch{downtime: 10 * time.Minute}
	for _, event := range sampleKills(digestListSize, later) {
		newer.add(event)
	}

	newer.absorb(older)

	if newer.total != digestListSize+1 || newer.downtime != 10*time.Minute || !newer.firstAt.Equal(alertBase) || !newer.lastAt.Equal(later.Add(time.Duration(digestListSize-1)*time.Minute)) {
		t.Fatalf("expected the union of both batches, got %+v", newer)
	}
	if len(newer.latest) != digestListSize || newer.latest[len(newer.latest)-1].pid != 1 {
		t.Fatalf("expected the absorbed kill to become the latest example, got %+v", newer.latest)
	}
}

func TestMissedKillsKeepTheFirstKillApart(t *testing.T) {
	t.Parallel()

	var replay missedKills
	for _, event := range sampleKills(3, alertBase) {
		replay.add(event)
	}

	if replay.first == nil || replay.first.pid != 600 || replay.rest.total != 2 || len(replay.rest.latest) != 2 {
		t.Fatalf("expected the first kill apart from the two later ones, got %+v", replay)
	}
}

func TestOutboxOrdersAndBoundsQueuedReports(t *testing.T) {
	t.Parallel()

	events := sampleKills(3, alertBase)
	var out outbox
	if !out.empty() {
		t.Fatal("expected an empty outbox")
	}

	for _, event := range events {
		out.offer(killMessage("srv", event, alertBase), event)
	}

	if out.head == nil || out.head.Title != "💀 OOM Kill: srv" || out.digest == nil || out.digest.total != 2 {
		t.Fatalf("expected one detailed alert and a digest of the later kills, got %+v", out)
	}

	out.pop()
	got := out.next("srv", alertBase)
	if out.head != nil || got.Title != "💀 OOM Kills: srv" || got.ID != out.digest.id+"_2" || !strings.Contains(got.Body, "OOM kills: 2\n") {
		t.Fatalf("expected the digest second with its stable ID, got %+v", got)
	}

	out.pop()
	if !out.empty() {
		t.Fatalf("expected the outbox to drain, got %+v", out)
	}
}

func TestOutboxMergesBatches(t *testing.T) {
	t.Parallel()

	var out outbox
	first := &batch{}
	first.add(&kill{at: alertBase, pid: 1})
	out.merge(first)
	if out.digest != first {
		t.Fatalf("expected the first batch to become the digest, got %+v", out.digest)
	}

	second := &batch{}
	second.add(&kill{at: alertBase.Add(time.Minute), pid: 2})
	out.merge(second)
	if out.digest.total != 2 || len(out.digest.latest) != 2 {
		t.Fatalf("expected the second batch to fold into the digest, got %+v", out.digest)
	}
}
