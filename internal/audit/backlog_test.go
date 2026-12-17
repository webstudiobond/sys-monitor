package audit

import (
	"testing"
	"time"
)

func TestBacklogStaysInactiveWithoutSavedPosition(t *testing.T) {
	t.Parallel()

	current := newBacklog(0, false)
	if current.collecting || current.deadline() != nil {
		t.Fatalf("expected no collection without a saved position: %+v", current)
	}

	current.arm(time.Hour)
	current.close()
	if current.collecting || current.deadline() != nil {
		t.Fatalf("expected the backlog to stay idle: %+v", current)
	}
}

func TestBacklogDeadlineEndsCollection(t *testing.T) {
	t.Parallel()

	current := newBacklog(2*time.Minute, true)
	if !current.collecting || current.downtime != 2*time.Minute || current.deadline() != nil {
		t.Fatalf("expected a resumed run to collect missed logins: %+v", current)
	}

	current.arm(5 * time.Millisecond)
	select {
	case <-current.deadline():
	case <-time.After(5 * time.Second):
		t.Fatal("expected the grace window to end")
	}

	current.close()
	if current.collecting || current.timer != nil || current.deadline() != nil {
		t.Fatalf("expected the collection to be over: %+v", current)
	}
}

func TestBacklogArmReloadsDeadline(t *testing.T) {
	t.Parallel()

	current := newBacklog(0, true)
	current.arm(time.Hour)
	first := current.deadline()

	current.arm(5 * time.Millisecond)
	if reloaded := current.deadline(); reloaded == first {
		t.Fatal("expected a new journal session to restart the grace window")
	}

	select {
	case <-first:
		t.Fatal("expected the replaced deadline to be stopped")
	default:
	}
	select {
	case <-current.deadline():
	case <-time.After(5 * time.Second):
		t.Fatal("expected the reloaded grace window to end")
	}
}
