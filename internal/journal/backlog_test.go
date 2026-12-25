package journal

import (
	"testing"
	"time"
)

func TestBacklogStaysInactiveWithoutSavedPosition(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, false, time.Minute)
	if current.Collecting() || current.Deadline() != nil {
		t.Fatalf("expected no collection without a saved position: %+v", current)
	}

	current.Arm(time.Hour)
	current.Close()
	if current.Extend(time.Hour) || current.Collecting() || current.Deadline() != nil {
		t.Fatalf("expected the backlog to stay idle: %+v", current)
	}
}

func TestBacklogDeadlineEndsCollection(t *testing.T) {
	t.Parallel()

	current := NewBacklog(2*time.Minute, true, time.Minute)
	if !current.Collecting() || current.Downtime() != 2*time.Minute || current.Deadline() != nil {
		t.Fatalf("expected a resumed run to collect missed logins: %+v", current)
	}

	current.Arm(5 * time.Millisecond)
	select {
	case <-current.Deadline():
	case <-time.After(5 * time.Second):
		t.Fatal("expected the grace window to end")
	}

	current.Close()
	if current.Collecting() || current.timer != nil || current.Deadline() != nil {
		t.Fatalf("expected the collection to be over: %+v", current)
	}
	if current.Extend(time.Hour) {
		t.Fatal("expected a closed backlog to refuse replayed records")
	}
}

func TestBacklogArmReloadsDeadline(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, true, 0)
	current.Arm(time.Hour)
	first := current.Deadline()

	current.Arm(5 * time.Millisecond)
	if reloaded := current.Deadline(); reloaded == first {
		t.Fatal("expected a new journal session to restart the grace window")
	}

	select {
	case <-first:
		t.Fatal("expected the replaced deadline to be stopped")
	default:
	}
	select {
	case <-current.Deadline():
	case <-time.After(5 * time.Second):
		t.Fatal("expected the reloaded grace window to end")
	}
}

func TestBacklogExtendEndsTheCollectionOnceItsLimitPassed(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, true, 100*time.Millisecond)
	current.Arm(time.Hour)
	for range 2 {
		if !current.Extend(time.Hour) {
			t.Fatal("expected replayed records inside the limit to keep the collection running")
		}
	}
	select {
	case <-current.Deadline():
	case <-time.After(5 * time.Second):
		t.Fatal("expected the limit to end the collection although records keep arriving")
	}
	if current.Extend(time.Hour) {
		t.Fatal("expected no record after the limit to extend the collection")
	}
}

func TestBacklogExtendKeepsTheLimitWhileRecordsKeepArriving(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, true, 100*time.Millisecond)
	current.Arm(time.Hour)
	deadline := time.Now().Add(5 * time.Second)
	for current.Extend(50*time.Millisecond) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if time.Now().After(deadline) {
		t.Fatal("expected the collection to end at its limit although records keep arriving")
	}
}

func TestBacklogArmKeepsTheLimitOfARunningReplay(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, true, 40*time.Millisecond)
	current.Extend(time.Hour)
	current.Arm(time.Hour)
	select {
	case <-current.Deadline():
	case <-time.After(5 * time.Second):
		t.Fatal("expected a reopened stream not to extend the collection past its limit")
	}

	current.Arm(time.Hour)
	select {
	case <-current.Deadline():
	case <-time.After(5 * time.Second):
		t.Fatal("expected the deadline at once once the limit has passed")
	}
}

func TestBacklogExtendWithoutALimitLastsAsLongAsRecordsArrive(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, true, 0)
	current.Arm(time.Hour)
	for range 3 {
		time.Sleep(10 * time.Millisecond)
		if !current.Extend(10 * time.Millisecond) {
			t.Fatal("expected an unlimited backlog to keep collecting")
		}
	}
	current.Close()
}
