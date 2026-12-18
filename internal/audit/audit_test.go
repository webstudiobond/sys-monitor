package audit

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
)

func liveLogin(t *testing.T, index int, user, host, seed string) string {
	t.Helper()

	return journalLine(t, cursorAt(index), time.Now().Add(time.Hour), keyLogin(user, host, seed))
}

func TestNewMonitorUsesDefaultStateDirectory(t *testing.T) {
	t.Parallel()

	monitor := NewMonitor(nil, nil, Settings{})
	if monitor.path != DefaultStatePath || monitor.grace != backlogGrace || monitor.retryBase != sendRetryBase ||
		monitor.streamBase != streamRetryBase || monitor.heartbeat != heartbeatInterval || monitor.tick != progressInterval ||
		monitor.oversizedWindow != oversizedAlertWindow {
		t.Fatalf("unexpected monitor defaults: %+v", monitor)
	}
}

func TestRunFirstRunFollowsTheLiveJournal(t *testing.T) {
	t.Parallel()

	at := time.Now().Add(time.Hour)
	line := journalLine(t, cursorAt(7), at, keyLogin("root", strangerAddress, "laptop"))
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.start(t, journalEpisode{lines: []string{line}})

	message := h.await(t)
	want := "User: root\nIP Address: 203.0.113.9\nLogin Time: " + at.Format(time.DateTime) + "\nAuth: publickey ED25519 " + fakeFingerprint("laptop")
	if message.Title != "🔐 SSH Login: srv" || !strings.HasPrefix(message.Body, "Alert Time: ") || !strings.Contains(message.Body, want) {
		t.Fatalf("unexpected login notification %q:\n%s", message.Title, message.Body)
	}

	h.assertInvocation(t, 0, "--output=json", "--output-fields=MESSAGE", "--follow", "--no-pager", linesFlag, sshUnitMatch, sshdUnitMatch)
	if strings.Contains(h.journal.invocations()[0], afterCursorFlag) {
		t.Fatalf("expected a first run to avoid replaying the journal, got %q", h.journal.invocations()[0])
	}
	h.awaitCursor(t, cursorAt(7))
	if h.progress.Load() == 0 {
		t.Fatal("expected the monitor to report progress")
	}
}

func TestRunReportsMissedLoginsAfterShortDowntime(t *testing.T) {
	t.Parallel()

	stale := time.Now().Add(-2 * time.Minute)
	lines := []string{
		journalLine(t, cursorAt(2), stale, keyLogin("deploy", officeAddress, "laptop")),
		journalLine(t, cursorAt(3), stale.Add(time.Second), passwordLogin("root", backupAddress)),
		liveLogin(t, 4, "backup", strangerAddress, "vault"),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.seed(t, cursorAt(1), 2*time.Minute)
	h.start(t, journalEpisode{lines: lines})

	first := h.await(t)
	h.assertInvocation(t, 0, afterCursorFlag+cursorAt(1))
	want := "User: deploy\nIP Address: 192.0.2.10\nLogin Time: " + stale.Format(time.DateTime) + "\nAuth: publickey ED25519 " + fakeFingerprint("laptop")
	if !strings.Contains(first.Body, want) {
		t.Fatalf("expected the first missed login with its real time, got %q", first.Body)
	}
	second := h.await(t)
	if want := "User: root\nIP Address: 198.51.100.7\nLogin Time: " + stale.Add(time.Second).Format(time.DateTime) + "\nAuth: password"; !strings.Contains(second.Body, want) {
		t.Fatalf("expected the second missed login, got %q", second.Body)
	}
	third := h.await(t)
	if !strings.Contains(third.Body, "User: backup\nIP Address: 203.0.113.9") {
		t.Fatalf("expected the live login to follow the missed ones, got %q", third.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(4))
}

func TestRunSummarizesLongDowntime(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	stale := started.Add(-3 * time.Hour)
	lines := make([]string, 0, 25)
	for index := range 25 {
		name := strconv.Itoa(index)
		lines = append(lines, journalLine(t, cursorAt(index+2), stale.Add(time.Duration(index)*time.Second), keyLogin("user"+name, strangerAddress, "key"+name)))
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.seedAt(t, cursorAt(1), stale)
	h.start(t, journalEpisode{lines: lines})

	summary := h.await(t)
	firstLogin := "First Login: " + stale.Local().Format(time.DateTime)
	for _, want := range []string{firstLogin, "Downtime: 3h0m0s", "Logins while the monitor was down: 25", "Showing the latest 20.", "user24 from 203.0.113.9 (publickey)", "user5 from 203.0.113.9 (publickey)"} {
		if summary.Title != "🔐 Missed SSH Logins: srv" || !strings.Contains(summary.Body, want) {
			t.Fatalf("expected the summary to contain %q, got %q:\n%s", want, summary.Title, summary.Body)
		}
	}
	if strings.Contains(summary.Body, "user4 from") {
		t.Fatalf("expected only the latest twenty logins, got %q", summary.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(26))
}

func TestRunSummarizesManyLoginsAfterShortDowntime(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	stale := started.Add(-time.Minute)
	lines := make([]string, 0, individualLimit+1)
	for index := range individualLimit + 1 {
		name := strconv.Itoa(index)
		lines = append(lines, journalLine(t, cursorAt(index+2), stale, passwordLogin("user"+name, strangerAddress)))
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.seedAt(t, cursorAt(1), stale)
	h.start(t, journalEpisode{lines: lines})

	summary := h.await(t)
	if !strings.Contains(summary.Body, "Downtime: 1m0s") || !strings.Contains(summary.Body, "Logins while the monitor was down: 21") {
		t.Fatalf("expected one summary for the burst of missed logins, got %q", summary.Body)
	}
	h.expectSilence(t)
}

func TestRunFlushesMissedLoginsOnFirstLiveEntry(t *testing.T) {
	t.Parallel()

	stale := time.Now().Add(-2 * time.Minute)
	lines := []string{
		journalLine(t, cursorAt(2), stale, keyLogin("deploy", officeAddress, "laptop")),
		liveLogin(t, 3, "root", strangerAddress, "vault"),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.seed(t, cursorAt(1), 2*time.Minute)
	h.start(t, journalEpisode{lines: lines})

	if first := h.await(t); !strings.Contains(first.Body, "User: deploy") {
		t.Fatalf("expected the missed login to be flushed by the live one, got %q", first.Body)
	}
	if second := h.await(t); !strings.Contains(second.Body, "User: root") {
		t.Fatalf("expected the live login after the missed one, got %q", second.Body)
	}
	h.expectSilence(t)
}

func TestRunSkipsWhitelistedLogins(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	lines := []string{
		liveLogin(t, 2, "deploy", officeAddress, "laptop"),
		liveLogin(t, 3, "root", strangerAddress, "vault"),
	}
	settings := Settings{ServerName: serverName, Whitelist: []config.WhitelistRule{whitelistRule("deploy", []string{officeAddress}, nil)}}
	h := newHarness(t, settings, newFakeSender(0))
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, journalEpisode{lines: lines})

	message := h.await(t)
	if !strings.Contains(message.Body, "User: root\nIP Address: 203.0.113.9") {
		t.Fatalf("expected only the logins outside the whitelist, got %q", message.Body)
	}
	h.expectSilence(t)
	assertLogged(t, &logs, "whitelisted SSH login")
	h.awaitCursor(t, cursorAt(3))
}

func TestRunReportsLoginsForRulesWithoutLists(t *testing.T) {
	t.Parallel()

	lines := []string{liveLogin(t, 2, "webmaster", officeAddress, "laptop")}
	h := newHarness(t, Settings{ServerName: serverName, Whitelist: []config.WhitelistRule{{User: "webmaster"}}}, newFakeSender(0))
	h.start(t, journalEpisode{lines: lines})

	message := h.await(t)
	if !strings.Contains(message.Body, "User: webmaster\nIP Address: 192.0.2.10") {
		t.Fatalf("expected the login to be reported, got %q", message.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(2))
}

func TestRunSkipsLoginsMatchingAnyListedNetworkOrKey(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	lines := []string{
		liveLogin(t, 2, "root", officeAddress, "laptop"),
		liveLogin(t, 3, "root", backupAddress, "phone"),
		liveLogin(t, 4, "root", strangerAddress, "laptop"),
		liveLogin(t, 5, "root", officeAddress, "vault"),
	}
	rule := whitelistRule("root",
		[]string{officeAddress, "198.51.100.0/24"},
		[]string{fakeFingerprint("laptop"), fakeFingerprint("phone")})
	h := newHarness(t, Settings{ServerName: serverName, Whitelist: []config.WhitelistRule{rule}}, newFakeSender(0))
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, journalEpisode{lines: lines})

	if first := h.await(t); !strings.Contains(first.Body, "User: root\nIP Address: 203.0.113.9") {
		t.Fatalf("expected the login from an unlisted network, got %q", first.Body)
	}
	if second := h.await(t); !strings.Contains(second.Body, "User: root\nIP Address: 192.0.2.10") {
		t.Fatalf("expected the login with an unlisted key, got %q", second.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(5))
}

func TestRunReportsEveryLoginByDefault(t *testing.T) {
	t.Parallel()

	lines := []string{
		liveLogin(t, 2, "deploy", officeAddress, "laptop"),
		liveLogin(t, 3, "deploy", officeAddress, "laptop"),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.start(t, journalEpisode{lines: lines})

	h.await(t)
	h.await(t)
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(3))
}

func TestRunSilencesRepeatedLoginInsideWindow(t *testing.T) {
	t.Parallel()

	lines := []string{
		liveLogin(t, 2, "deploy", officeAddress, "laptop"),
		liveLogin(t, 3, "deploy", officeAddress, "laptop"),
		liveLogin(t, 4, "backup", officeAddress, "vault"),
	}
	h := newHarness(t, Settings{ServerName: serverName, RepeatWindow: time.Hour}, newFakeSender(0))
	h.start(t, journalEpisode{lines: lines})

	h.await(t)
	if message := h.await(t); !strings.Contains(message.Body, "User: backup") {
		t.Fatalf("expected a different identity to be reported, got %q", message.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(4))
}

func TestRunRetriesFailedDelivery(t *testing.T) {
	t.Parallel()

	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(2))
	h.start(t, journalEpisode{lines: []string{liveLogin(t, 2, "root", strangerAddress, "laptop")}})

	message := h.await(t)
	if !strings.Contains(message.Body, "User: root") {
		t.Fatalf("expected the retried login, got %q", message.Body)
	}
	h.expectSilence(t)
	if got := h.sender.calls.Load(); got != 3 {
		t.Fatalf("expected three delivery attempts, got %d", got)
	}
	h.awaitCursor(t, cursorAt(2))
}

func TestRunKeepsOrderAcrossDeliveryFailures(t *testing.T) {
	t.Parallel()

	lines := []string{
		liveLogin(t, 2, "root", strangerAddress, "laptop"),
		liveLogin(t, 3, "deploy", officeAddress, "vault"),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(1))
	h.start(t, journalEpisode{lines: lines})

	if first := h.await(t); !strings.Contains(first.Body, "User: root") {
		t.Fatalf("expected the first login to be retried first, got %q", first.Body)
	}
	if second := h.await(t); !strings.Contains(second.Body, "User: deploy") {
		t.Fatalf("expected the second login to follow, got %q", second.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(3))
}

func TestRunAlertsOnceWhenTheStreamKeepsFailing(t *testing.T) {
	t.Parallel()

	cause := errors.New("journal is sealed")
	episodes := make([]journalEpisode, 0, streamFailureThreshold+3)
	for range streamFailureThreshold + 2 {
		episodes = append(episodes, journalEpisode{fail: cause})
	}
	episodes = append(episodes, journalEpisode{lines: []string{liveLogin(t, 2, "root", strangerAddress, "laptop")}})

	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.start(t, episodes...)

	alert := h.await(t)
	if alert.Title != "⚠ SSH Monitor: srv" || !strings.Contains(alert.Body, "failed 5 times in a row") || !strings.Contains(alert.Body, "Last error: journal is sealed") {
		t.Fatalf("unexpected stream alert %q:\n%s", alert.Title, alert.Body)
	}
	if message := h.await(t); !strings.Contains(message.Body, "User: root") {
		t.Fatalf("expected the stream to recover and report the login, got %q", message.Body)
	}
	h.expectSilence(t)
	if got := len(h.journal.invocations()); got != streamFailureThreshold+3 {
		t.Fatalf("expected %d journal sessions, got %d", streamFailureThreshold+3, got)
	}
}

func TestRunRecoversWhenStreamAlertCannotBeSent(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	episodes := make([]journalEpisode, 0, streamFailureThreshold+1)
	for range streamFailureThreshold {
		episodes = append(episodes, journalEpisode{fail: errors.New("journal is sealed")})
	}
	episodes = append(episodes, journalEpisode{lines: []string{liveLogin(t, 2, "root", strangerAddress, "laptop")}})

	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(1))
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, episodes...)

	if message := h.await(t); !strings.Contains(message.Body, "User: root") {
		t.Fatalf("expected the stream to recover and report the login, got %q", message.Body)
	}
	awaitLogged(t, &logs, "journal stream alert cannot be delivered")
	h.expectSilence(t)
}

func TestRunKeepsUndeliveredLoginsAcrossStreamRestarts(t *testing.T) {
	t.Parallel()

	lines := []string{liveLogin(t, 2, "root", strangerAddress, "laptop")}
	episodes := []journalEpisode{{lines: lines, fail: errors.New("journal vanished")}, {}}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(1))
	h.seed(t, cursorAt(1), time.Minute)
	h.start(t, episodes...)

	message := h.await(t)
	if !strings.Contains(message.Body, "User: root") {
		t.Fatalf("expected the undelivered login to survive the restart, got %q", message.Body)
	}
	h.awaitSessions(t, 2)
	h.assertInvocation(t, 1, afterCursorFlag+cursorAt(2))
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(2))
}

func TestRunIgnoresOtherJournalMessages(t *testing.T) {
	t.Parallel()

	at := time.Now().Add(time.Hour)
	lines := []string{
		journalLine(t, cursorAt(2), at, "Failed password for root from 203.0.113.9 port 1 ssh2"),
		journalLine(t, cursorAt(3), at, "Invalid user admin from 203.0.113.9 port 2"),
		journalLine(t, cursorAt(4), at, "pam_unix(sshd:session): session opened for user root by (uid=0)"),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.start(t, journalEpisode{lines: lines})

	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(4))
}

func TestRunSkipsBrokenJournalRecords(t *testing.T) {
	t.Parallel()

	lines := []string{
		"not json at all",
		`{"MESSAGE":"Accepted publickey for root from 203.0.113.9 port 1 ssh2"}`,
		liveLogin(t, 5, "root", strangerAddress, "laptop"),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.start(t, journalEpisode{lines: lines})

	if message := h.await(t); !strings.Contains(message.Body, "User: root") {
		t.Fatalf("expected the usable record to be reported, got %q", message.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(5))
}

func TestRunStartsFreshOnBrokenState(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.monitor.logger = capturingLogger(&logs)
	if err := os.WriteFile(h.path, []byte("{broken"), 0o600); err != nil {
		t.Fatalf("write broken state: %v", err)
	}
	h.start(t, journalEpisode{lines: []string{liveLogin(t, 2, "root", strangerAddress, "laptop")}})

	h.await(t)
	h.assertInvocation(t, 0, linesFlag)
	assertLogged(t, &logs, "audit state is unreadable")
}

func TestRunKeepsWorkingWithoutStateDirectory(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.path = filepath.Join(h.path, "absent", "state.json")
	h.monitor.path = h.path
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, journalEpisode{lines: []string{liveLogin(t, 2, "root", strangerAddress, "laptop")}})

	h.await(t)
	awaitLogged(t, &logs, "audit state cannot be saved")
	h.expectSilence(t)
}

func TestRunAlertsAndContinuesOnOversizedJournalRecord(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	huge := strings.Repeat("a", journalLineLimit+512)
	lines := []string{
		journalLine(t, cursorAt(2), time.Now().Add(time.Hour), huge),
		journalLine(t, cursorAt(3), time.Now().Add(time.Hour), huge),
		liveLogin(t, 5, "ops", strangerAddress, "vault"),
	}
	h := newHarness(t, Settings{ServerName: "edge.example.net"}, newFakeSender(0))
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, journalEpisode{lines: lines})

	first := h.await(t)
	second := h.await(t)
	h.expectSilence(t)

	var gotAlert, gotLogin bool
	for _, msg := range []string{first.Title + "\n" + first.Body, second.Title + "\n" + second.Body} {
		if strings.Contains(msg, "⚠ SSH Monitor: edge.example.net") &&
			strings.Contains(msg, "Skipped an oversized SSH journal record") &&
			strings.Contains(msg, "limit 262144 bytes") {
			gotAlert = true
		}
		if strings.Contains(msg, "User: ops") {
			gotLogin = true
		}
	}
	if !gotAlert || !gotLogin {
		t.Fatalf("expected oversized alert and login notification, got:\n1: %q\n%s\n2: %q\n%s",
			first.Title, first.Body, second.Title, second.Body)
	}
	assertLogged(t, &logs, "skipping oversized SSH journal record")
	h.awaitCursor(t, cursorAt(5))
	if got := len(h.journal.invocations()); got != 1 {
		t.Fatalf("expected journal stream to continue without restarting, got %d sessions", got)
	}
}

func TestRunContinuesWhenOversizedAlertCannotBeSent(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	huge := strings.Repeat("a", journalLineLimit+512)
	lines := []string{
		journalLine(t, cursorAt(2), time.Now().Add(time.Hour), huge),
		journalLine(t, cursorAt(3), time.Now().Add(time.Hour), "Failed password for root from 203.0.113.9 port 1 ssh2"),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(1))
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, journalEpisode{lines: lines})

	awaitLogged(t, &logs, "oversized journal alert cannot be delivered")
	h.awaitCursor(t, cursorAt(3))
	h.expectSilence(t)
}

func TestRunStopsWithContext(t *testing.T) {
	t.Parallel()

	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.start(t, journalEpisode{})

	h.stop(t)
	h.expectSilence(t)
}

func TestRunStopsWhileWaitingToRestartTheStream(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.monitor.streamBase = time.Hour
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, journalEpisode{fail: errors.New("stream dropped")})

	awaitLogged(t, &logs, "SSH journal stream ended, restarting")
	h.stop(t)
	h.expectSilence(t)
}

func TestRunResumesAcrossNewYearWithoutCursor(t *testing.T) {
	t.Parallel()

	savedAt := time.Date(2026, 12, 31, 23, 59, 50, 800_000_000, time.UTC)
	started := time.Date(2027, 1, 1, 0, 0, 10, 0, time.UTC)
	firstMissedAt := time.Date(2026, 12, 31, 23, 59, 55, 0, time.UTC)
	secondMissedAt := time.Date(2027, 1, 1, 0, 0, 5, 0, time.UTC)
	liveAt := time.Date(2027, 1, 1, 0, 0, 15, 0, time.UTC)

	lines := []string{
		journalLine(t, cursorAt(1), firstMissedAt, keyLogin("deploy", officeAddress, "laptop")),
		journalLine(t, cursorAt(2), secondMissedAt, passwordLogin("root", backupAddress)),
		journalLine(t, cursorAt(3), liveAt, keyLogin("backup", strangerAddress, "vault")),
	}
	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.seedAt(t, "", savedAt)
	h.start(t, journalEpisode{lines: lines})

	first := h.await(t)
	h.assertInvocation(t, 0, sinceFlag(savedAt))
	invocation := h.journal.invocations()[0]
	if strings.Contains(invocation, linesFlag) || strings.Contains(invocation, afterCursorFlag) {
		t.Fatalf("expected resume without cursor to use --since only, got %q", invocation)
	}
	if !strings.Contains(first.Body, "User: deploy") || !strings.Contains(first.Body, firstMissedAt.Local().Format(time.DateTime)) {
		t.Fatalf("expected first missed login from 2026, got %q", first.Body)
	}

	second := h.await(t)
	if !strings.Contains(second.Body, "User: root") || !strings.Contains(second.Body, secondMissedAt.Local().Format(time.DateTime)) {
		t.Fatalf("expected second missed login from 2027, got %q", second.Body)
	}

	third := h.await(t)
	if !strings.Contains(third.Body, "User: backup") || !strings.Contains(third.Body, liveAt.Local().Format(time.DateTime)) {
		t.Fatalf("expected live login after New Year backlog, got %q", third.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(3))
}

func TestRunSummarizesLongDowntimeWithoutCursor(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	savedAt := started.Add(-3 * time.Hour)
	lines := make([]string, 0, 25)
	for index := range 25 {
		name := strconv.Itoa(index)
		lines = append(lines, journalLine(t, cursorAt(index+1), savedAt.Add(time.Duration(index+1)*time.Second), keyLogin("user"+name, strangerAddress, "key"+name)))
	}
	h := newHarness(t, Settings{ServerName: "node.example.net"}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.seedAt(t, "", savedAt)
	h.start(t, journalEpisode{lines: lines})

	summary := h.await(t)
	h.assertInvocation(t, 0, sinceFlag(savedAt))
	for _, want := range []string{"Downtime: 3h0m0s", "Logins while the monitor was down: 25", "Showing the latest 20."} {
		if summary.Title != "🔐 Missed SSH Logins: node.example.net" || !strings.Contains(summary.Body, want) {
			t.Fatalf("expected summary containing %q, got %q:\n%s", want, summary.Title, summary.Body)
		}
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(25))
}

func TestRunClampsNegativeDowntimeWhenClockJumpsBackward(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	savedAt := started.Add(5 * time.Minute)
	liveAt := started.Add(time.Second)

	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.seedAt(t, "", savedAt)
	h.start(t, journalEpisode{lines: []string{
		journalLine(t, cursorAt(1), liveAt, keyLogin("ops", strangerAddress, "laptop")),
	}})

	message := h.await(t)
	h.assertInvocation(t, 0, sinceFlag(savedAt))
	if !strings.Contains(message.Body, "User: ops") {
		t.Fatalf("expected login notification despite backward clock jump, got %q", message.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(1))
}

func TestRunRestartsWithSinceAfterFirstRunStreamFailure(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	liveAt := started.Add(time.Second)
	episodes := []journalEpisode{
		{fail: errors.New("stream dropped")},
		{lines: []string{journalLine(t, cursorAt(1), liveAt, keyLogin("ops", strangerAddress, "laptop"))}},
	}

	h := newHarness(t, Settings{ServerName: serverName}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.start(t, episodes...)

	message := h.await(t)
	if !strings.Contains(message.Body, "User: ops") {
		t.Fatalf("expected login after stream restart, got %q", message.Body)
	}
	h.awaitSessions(t, 2)
	h.assertInvocation(t, 0, linesFlag)
	if strings.Contains(h.journal.invocations()[0], sinceFlag(started)) {
		t.Fatalf("expected first session without state to avoid --since, got %q", h.journal.invocations()[0])
	}
	h.assertInvocation(t, 1, sinceFlag(started))
	if strings.Contains(h.journal.invocations()[1], linesFlag) {
		t.Fatalf("expected restarted session before first entry to avoid --lines=0, got %q", h.journal.invocations()[1])
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(1))
}

func TestRunReportsProgressDuringStreamRestartBackoff(t *testing.T) {
	t.Parallel()

	episodes := []journalEpisode{
		{fail: errors.New("temporary failure")},
		{lines: []string{liveLogin(t, 1, "ops", strangerAddress, "laptop")}},
	}
	h := newHarness(t, Settings{ServerName: "backoff.example.org"}, newFakeSender(0))
	h.monitor.tick = 5 * time.Millisecond
	h.monitor.streamBase = 40 * time.Millisecond
	h.start(t, episodes...)

	message := h.await(t)
	if !strings.Contains(message.Body, "User: ops") {
		t.Fatalf("expected login after backoff, got %q", message.Body)
	}
	if got := h.progress.Load(); got < 3 {
		t.Fatalf("expected periodic progress pings during backoff, got %d", got)
	}
}

func TestRunRecoversFromCorruptedCursor(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	savedAt := time.Date(2026, 6, 1, 11, 55, 0, 0, time.UTC)
	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	missedAt := time.Date(2026, 6, 1, 11, 58, 0, 0, time.UTC)
	cause := errors.New("failed to seek to cursor")

	episodes := make([]journalEpisode, 0, streamFailureThreshold+1)
	for range streamFailureThreshold {
		episodes = append(episodes, journalEpisode{fail: cause})
	}
	episodes = append(episodes, journalEpisode{
		lines: []string{journalLine(t, cursorAt(10), missedAt, keyLogin("recovery", strangerAddress, "laptop"))},
	})

	h := newHarness(t, Settings{ServerName: "corrupt.example.net"}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.monitor.logger = capturingLogger(&logs)
	h.seedAt(t, "corrupt-cursor", savedAt)
	h.start(t, episodes...)

	first := h.await(t)
	second := h.await(t)
	combined := first.Title + "\n" + first.Body + "\n" + second.Title + "\n" + second.Body
	if !strings.Contains(combined, "failed 5 times in a row") || !strings.Contains(combined, "User: recovery") {
		t.Fatalf("expected stream alert and recovered login, got:\n%s", combined)
	}

	h.awaitSessions(t, streamFailureThreshold+1)
	for index := range streamFailureThreshold {
		h.assertInvocation(t, index, afterCursorFlag+"corrupt-cursor")
	}
	h.assertInvocation(t, streamFailureThreshold, sinceFlag(savedAt))
	if strings.Contains(h.journal.invocations()[streamFailureThreshold], afterCursorFlag) {
		t.Fatalf("expected corrupted cursor to be cleared on fallback, got %q", h.journal.invocations()[streamFailureThreshold])
	}
	assertLogged(t, &logs, "clearing failing journal cursor")
	h.awaitCursor(t, cursorAt(10))
}

func TestFallbackSince(t *testing.T) {
	t.Parallel()

	seen := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	started := seen.Add(time.Hour)
	saved := seen.Add(-time.Hour)

	tests := []struct {
		seenAt      time.Time
		started     time.Time
		resumeSince time.Time
		want        time.Time
		name        string
	}{
		{seenAt: seen, started: started, resumeSince: saved, want: seen, name: "last seen entry"},
		{started: started, want: started, name: "daemon start without a saved position"},
		{started: started, resumeSince: saved, want: saved, name: "saved position"},
		{seenAt: time.Unix(-1, 0), started: started, resumeSince: saved, want: saved, name: "entry before the epoch"},
		{seenAt: time.Unix(-1, 0), started: time.Unix(-1, 0), name: "clock before the epoch"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := fallbackSince(tc.seenAt, tc.started, tc.resumeSince); !got.Equal(tc.want) {
				t.Fatalf("expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestRunRetriesPersistAfterTemporaryStateFailure(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	h := newHarness(t, Settings{ServerName: "persist.example.org"}, newFakeSender(0))
	stateDir := filepath.Join(filepath.Dir(h.path), "delayed")
	h.path = filepath.Join(stateDir, "state.json")
	h.monitor.path = h.path
	h.monitor.logger = capturingLogger(&logs)
	h.start(t, journalEpisode{lines: []string{liveLogin(t, 2, "ops", strangerAddress, "laptop")}})

	message := h.await(t)
	if !strings.Contains(message.Body, "User: ops") {
		t.Fatalf("expected login notification, got %q", message.Body)
	}
	awaitLogged(t, &logs, "audit state cannot be saved")

	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create delayed state dir: %v", err)
	}
	h.awaitCursor(t, cursorAt(2))
}

func TestRunExtendsBacklogGraceDuringSlowReplay(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	savedAt := started.Add(-3 * time.Hour)
	lines := make([]string, 0, 5)
	for index := range 5 {
		lines = append(lines, journalLine(t, cursorAt(index+2), savedAt.Add(time.Duration(index+1)*time.Second), keyLogin("slow"+strconv.Itoa(index), strangerAddress, "key"+strconv.Itoa(index))))
	}

	h := newHarness(t, Settings{ServerName: "replay.example.org"}, newFakeSender(0))
	h.monitor.clock = func() time.Time { return started }
	h.monitor.grace = 700 * time.Millisecond
	h.seedAt(t, cursorAt(1), savedAt)
	h.start(t, journalEpisode{lines: lines, lineDelay: 150 * time.Millisecond})

	summary := h.await(t)
	if summary.Title != "🔐 Missed SSH Logins: replay.example.org" || !strings.Contains(summary.Body, "Logins while the monitor was down: 5") {
		t.Fatalf("expected slow replay to fold all 5 logins into one summary, got %q:\n%s", summary.Title, summary.Body)
	}
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(6))
}

func TestRunResetsCursorClearAfterStableSession(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	var ticks atomic.Int64
	episodes := []journalEpisode{
		{fail: errors.New("stream ended after stable run")},
		{lines: []string{journalLine(t, cursorAt(1), base.Add(5*time.Minute), keyLogin("stable", strangerAddress, "laptop"))}},
	}

	h := newHarness(t, Settings{ServerName: "stable.example.org"}, newFakeSender(0))
	h.monitor.clock = func() time.Time {
		return base.Add(time.Duration(ticks.Add(1)) * stableSession)
	}
	h.start(t, episodes...)

	message := h.await(t)
	if !strings.Contains(message.Body, "User: stable") {
		t.Fatalf("expected login after stable session restart, got %q", message.Body)
	}
	h.awaitSessions(t, 2)
	h.expectSilence(t)
	h.awaitCursor(t, cursorAt(1))
}
