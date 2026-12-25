package kernel

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

var alertFixture = time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)

func TestStreamMessageIsAHealthcheckAboutTheStream(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cause  error
		reason string
	}{
		{name: "plain cause", cause: errors.New("journal is sealed"), reason: "journal is sealed"},
		{name: "no cause", reason: "<nil>"},
		{name: "control characters in the cause", cause: errors.New("journal \x1b[31msealed\u202e"), reason: `journal \x1b[31msealed\u202e`},
		{name: "oversized cause", cause: errors.New(strings.Repeat("e", 4096)), reason: strings.Repeat("e", maxCauseBytes)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			message := streamMessage(serverName, 5, tc.cause, alertFixture)
			want := "Alert Time: 2026-03-04 05:06:07\n\nThe kernel journal stream failed 5 times in a row and keeps retrying with a growing delay.\nLast error: " +
				tc.reason + "\nKernel events are not reported until the stream recovers."
			if message.Category != notify.CategoryHealthcheck || message.Title != kernelAlert || message.Body != want {
				t.Fatalf("unexpected message %+v", message)
			}
		})
	}
}

func TestOversizedMessageNamesTheServer(t *testing.T) {
	t.Parallel()

	message := oversizedMessage("app.example.com", 300000, journal.LineLimit, alertFixture)
	want := "Alert Time: 2026-03-04 05:06:07\n\nSkipped an oversized kernel journal record (300000 bytes, limit 262144 bytes).\nMonitoring continues for subsequent kernel records."
	if message.Category != notify.CategoryHealthcheck || message.Title != "⚠ Kernel Monitor: app.example.com" || message.Body != want {
		t.Fatalf("unexpected message %+v", message)
	}
}
