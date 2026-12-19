package journal

import (
	"testing"
	"time"
)

func TestBacklogStaysInactiveWithoutSavedPosition(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, false)
	if current.Collecting() || current.Deadline() != nil {
		t.Fatalf("expected no collection without a saved position: %+v", current)
	}

	current.Arm(time.Hour)
	current.Close()
	if current.Collecting() || current.Deadline() != nil {
		t.Fatalf("expected the backlog to stay idle: %+v", current)
	}
}

func TestBacklogDeadlineEndsCollection(t *testing.T) {
	t.Parallel()

	current := NewBacklog(2*time.Minute, true)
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
}

func TestBacklogArmReloadsDeadline(t *testing.T) {
	t.Parallel()

	current := NewBacklog(0, true)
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
