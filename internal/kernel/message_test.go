package kernel

import (
	"errors"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

var alertFixture = time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)

func TestStreamMessage(t *testing.T) {
	t.Parallel()

	message := streamMessage(notify.CategoryOOM, monitorLabel, serverName, 5, errors.New("journal is sealed"), alertFixture)
	want := "Alert Time: 2026-03-04 05:06:07\n\nThe kernel journal stream failed 5 times in a row and keeps retrying with a growing delay.\nLast error: journal is sealed\nKernel events are not reported until the stream recovers."
	if message.Category != notify.CategoryOOM || message.Title != "⚠ OOM Monitor: srv" || message.Body != want {
		t.Fatalf("unexpected message %+v", message)
	}
}

func TestOversizedMessage(t *testing.T) {
	t.Parallel()

	message := oversizedMessage(notify.CategoryOOM, monitorLabel, "app.example.com", 300000, journal.LineLimit, alertFixture)
	want := "Alert Time: 2026-03-04 05:06:07\n\nSkipped an oversized kernel journal record (300000 bytes, limit 262144 bytes).\nMonitoring continues for subsequent kernel records."
	if message.Category != notify.CategoryOOM || message.Title != "⚠ OOM Monitor: app.example.com" || message.Body != want {
		t.Fatalf("unexpected message %+v", message)
	}
}
