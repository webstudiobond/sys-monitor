package audit

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

var alertFixture = time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)

func TestLoginMessage(t *testing.T) {
	t.Parallel()

	fingerprint := fakeFingerprint("laptop")
	tests := []struct {
		name string
		line string
		want string
	}{
		{
			name: "key based",
			line: "Accepted publickey for root from 203.0.113.9 port 60566 ssh2: ED25519 " + fingerprint,
			want: "Alert Time: 2026-03-04 05:07:07\n\nUser: root\nIP Address: 203.0.113.9\nLogin Time: 2026-03-04 05:06:07\nAuth: publickey ED25519 " + fingerprint,
		},
		{
			name: "static secret",
			line: passwordLogin("bob", backupAddress),
			want: "Alert Time: 2026-03-04 05:07:07\n\nUser: bob\nIP Address: 198.51.100.7\nLogin Time: 2026-03-04 05:06:07\nAuth: password",
		},
		{
			name: "certificate",
			line: certificateLogin("dana", "ED25519-CERT", "ED25519", "ops laptop", "1"),
			want: "Alert Time: 2026-03-04 05:07:07\n\nUser: dana\nIP Address: 203.0.113.9\nLogin Time: 2026-03-04 05:06:07\nAuth: publickey ED25519-CERT " +
				fakeFingerprint("dana") + " ID ops laptop (serial 1) CA ED25519 " + fakeFingerprint("authority"),
		},
		{
			name: "control characters in the login fields",
			line: "Accepted password for \x1b[31meve\u202e from 198.51.100.7 port 1 ssh2",
			want: "Alert Time: 2026-03-04 05:07:07\n\nUser: \\x1b[31meve\\u202e\nIP Address: 198.51.100.7\nLogin Time: 2026-03-04 05:06:07\nAuth: password",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			current, found := parseLogin(tc.line)
			if !found {
				t.Fatalf("expected %q to be an accepted login", tc.line)
			}
			message := loginMessage(serverName, &current, alertFixture, alertFixture.Add(time.Minute))
			if message.Category != notify.CategoryAudit || message.Title != "🔐 SSH Login: srv" || message.Body != tc.want {
				t.Fatalf("unexpected message %q:\n%s", message.Title, message.Body)
			}
		})
	}
}

func TestSummaryMessageListsLatestLogins(t *testing.T) {
	t.Parallel()

	batch := &loginBatch{}
	for index := range summaryListLimit + 5 {
		name := strconv.Itoa(index)
		current, _ := parseLogin(keyLogin("user"+name, strangerAddress, "key"+name))
		batch.add(&missedLogin{current: &current, at: alertFixture.Add(time.Duration(index) * time.Second)})
	}

	message := summaryMessage(serverName, 90*time.Minute, batch, alertFixture.Add(time.Hour))
	if message.Title != "🔐 Missed SSH Logins: srv" || !containsAll(message.Body,
		"Alert Time: 2026-03-04 06:06:07",
		"First Login: 2026-03-04 05:06:07",
		"Downtime: 1h30m0s",
		"Logins while the monitor was down: 25",
		"Showing the latest 20.",
		"05:06:12 user5 from 203.0.113.9 (publickey)",
		"05:06:31 user24 from 203.0.113.9 (publickey)",
	) {
		t.Fatalf("unexpected summary %q:\n%s", message.Title, message.Body)
	}
	if strings.Contains(message.Body, "user4 from") || strings.Count(message.Body, "from") != summaryListLimit || strings.HasSuffix(message.Body, "\n") {
		t.Fatalf("expected exactly the latest twenty logins, got %q", message.Body)
	}
}

func TestSummaryMessageListsEveryLoginOfAShortList(t *testing.T) {
	t.Parallel()

	current, _ := parseLogin(passwordLogin("root", strangerAddress))
	batch := &loginBatch{}
	batch.add(&missedLogin{current: &current, at: alertFixture})

	message := summaryMessage(serverName, time.Hour, batch, alertFixture)
	if !containsAll(message.Body, "First Login: 2026-03-04 05:06:07", "Logins while the monitor was down: 1", "05:06:07 root from 203.0.113.9 (password)") || strings.Contains(message.Body, "Showing") {
		t.Fatalf("unexpected summary %q", message.Body)
	}
}

func TestOverflowMessage(t *testing.T) {
	t.Parallel()

	batch := &loginBatch{}
	start := alertFixture.Add(2 * time.Minute)
	for index := range summaryListLimit + 3 {
		name := strconv.Itoa(index)
		current, _ := parseLogin(keyLogin("member"+name, officeAddress, "key"+name))
		batch.add(&missedLogin{current: &current, at: start.Add(time.Duration(index) * time.Second)})
	}

	message := overflowMessage("node.example.org", batch, alertFixture.Add(10*time.Minute))
	if message.Title != "🔐 Additional SSH Logins: node.example.org" || !containsAll(message.Body,
		"Alert Time: 2026-03-04 05:16:07",
		"First Login: 2026-03-04 05:08:07",
		"Additional logins while delivery was delayed: 23",
		"Showing the latest 20.",
		"05:08:10 member3 from 192.0.2.10 (publickey)",
		"05:08:29 member22 from 192.0.2.10 (publickey)",
	) {
		t.Fatalf("unexpected overflow message %q:\n%s", message.Title, message.Body)
	}
	if strings.Contains(message.Body, "member2 from") || strings.Count(message.Body, "from") != summaryListLimit {
		t.Fatalf("expected only latest twenty overflow logins, got %q", message.Body)
	}
}

func TestStreamMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cause  error
		reason string
	}{
		{name: "cause", cause: errors.New("journal is sealed"), reason: "journal is sealed"},
		{name: "no cause", reason: "<nil>"},
		{name: "control characters in the cause", cause: errors.New("journal \x1b[31msealed\u202e"), reason: `journal \x1b[31msealed\u202e`},
		{name: "oversized cause", cause: errors.New(strings.Repeat("e", 4096)), reason: strings.Repeat("e", maxCauseBytes)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			message := streamMessage(serverName, 5, tc.cause, alertFixture)
			want := "Alert Time: 2026-03-04 05:06:07\n\nThe SSH journal stream failed 5 times in a row and keeps retrying with a growing delay.\nLast error: " +
				tc.reason + "\nLogins are not reported until the stream recovers."
			if message.Title != "⚠ SSH Monitor: srv" || message.Body != want {
				t.Fatalf("unexpected message %q:\n%s", message.Title, message.Body)
			}
		})
	}
}

func TestOversizedMessage(t *testing.T) {
	t.Parallel()

	message := oversizedMessage("app.example.com", 300000, journal.LineLimit, alertFixture)
	want := "Alert Time: 2026-03-04 05:06:07\n\nSkipped an oversized SSH journal record (300000 bytes, limit 262144 bytes).\nMonitoring continues for subsequent journal records."
	if message.Title != "⚠ SSH Monitor: app.example.com" || message.Body != want {
		t.Fatalf("unexpected message %q:\n%s", message.Title, message.Body)
	}
}
