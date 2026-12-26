package load

import (
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestUnitFailedMessage(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.July, 10, 9, 6, 0, 0, time.UTC)
	tests := []struct {
		name     string
		unit     string
		subState string
		result   string
		exit     string
		failedAt string
		logs     string
		want     string
	}{
		{
			name: "missing result without logs",
			unit: "silent.service",
			want: "Time: 2026-07-10 09:06:00\nUnit: silent.service\nState: failed\nResult: unknown",
		},
		{
			name:     "full status with logs",
			unit:     "job.service",
			subState: "failed",
			result:   "exit-code",
			exit:     "3",
			failedAt: "Fri 2026-07-10 09:05:00 UTC",
			logs:     "first line\nsecond line",
			want:     "Time: 2026-07-10 09:06:00\nUnit: job.service\nState: failed (failed)\nResult: exit-code, exit code 3\nFailed At: Fri 2026-07-10 09:05:00 UTC\n\nRecent Logs:\nfirst line\nsecond line",
		},
		{
			name:   "zero exit code is omitted",
			unit:   "clean.service",
			result: "success",
			exit:   "0",
			want:   "Time: 2026-07-10 09:06:00\nUnit: clean.service\nState: failed\nResult: success",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			status := unitStatus{
				unit:                 tc.unit,
				activeState:          "failed",
				subState:             tc.subState,
				result:               tc.result,
				execMainStatus:       tc.exit,
				stateChangeTimestamp: tc.failedAt,
			}
			got := unitFailedMessage("srv.example.org", &status, tc.logs, at)
			if got.Category != notify.CategoryUnits || got.Title != "🚨 Unit Failed: srv.example.org" || got.Body != tc.want {
				t.Fatalf("unexpected message %q:\n%s\nwant:\n%s", got.Title, got.Body, tc.want)
			}
		})
	}
}

func TestSanitizeUnitLogs(t *testing.T) {
	t.Parallel()

	raw := "\r\n   \nline\x1b[31m one\r\nline\u202e two\n"
	want := "line\\x1b[31m one\nline\\u202e two"
	if got := sanitizeUnitLogs([]byte(raw)); got != want {
		t.Fatalf("sanitizeUnitLogs() = %q, want %q", got, want)
	}

	var oversized strings.Builder
	chunk := strings.Repeat("z", maxUnitLineBytes)
	for range 10 {
		oversized.WriteString(chunk)
		oversized.WriteByte('\n')
	}
	if got := sanitizeUnitLogs([]byte(oversized.String())); len(got) > maxUnitLogBytes {
		t.Fatalf("expected sanitized output length <= %d, got %d", maxUnitLogBytes, len(got))
	}
}
