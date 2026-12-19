package storage

import (
	"testing"
	"time"
)

var reportAt = startedAt.Add(testBurst)

func TestFaultMessageReportsAFreshBurst(t *testing.T) {
	t.Parallel()

	faults := []*fault{{
		device: "sdb", class: classBlock,
		first: blockErrorAt(1, 1), latest: blockErrorAt(1, 2),
		firstAt: startedAt, lastAt: startedAt.Add(2 * time.Second),
		total: 2, unreported: 2,
	}}
	message := faultMessage(serverName, faults, burstReport, 0, reportAt, labelOnly)

	want := "Time: 2026-12-19 23:40:28\n\nBlock I/O: 2 messages, 23:39:58 - 23:40:00\n  " + blockErrorAt(1, 1)
	assertMessage(t, message, errorTitle+serverName, want)
}

func TestFaultMessageTitlesReportsByKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		title string
		name  string
		kind  reportKind
	}{
		{name: "burst", kind: burstReport, title: errorTitle + serverName},
		{name: "replay", kind: replayReport, title: errorTitle + serverName},
		{name: "digest", kind: digestReport, title: errorsTitle + serverName},
		{name: "closing digest", kind: closingReport, title: errorsTitle + serverName},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			faults := []*fault{{device: "sdd", class: classBlock, first: blockErrorAt(3, 1), firstAt: startedAt, lastAt: startedAt, total: 1, unreported: 1}}
			message := faultMessage(serverName, faults, tc.kind, 0, reportAt, labelOnly)
			assertMessage(t, message, tc.title, "Time: 2026-12-19 23:40:28\n\nBlock I/O: 1 message, 23:39:58 - 23:39:58\n  "+blockErrorAt(3, 1))
		})
	}
}

func TestFaultMessageQuotesTheDowntimeOfAReplay(t *testing.T) {
	t.Parallel()

	faults := []*fault{{device: "sde", class: classBlock, first: blockErrorAt(4, 1), firstAt: startedAt, lastAt: startedAt.Add(time.Minute), total: 3, unreported: 3}}

	message := faultMessage(serverName, faults, replayReport, 2*time.Hour+5*time.Minute+700*time.Millisecond, reportAt, labelOnly)
	want := "Time: 2026-12-19 23:40:28\nDowntime: 2h5m1s\n\nBlock I/O: 3 messages, 23:39:58 - 23:40:58\n  " + blockErrorAt(4, 1)
	assertMessage(t, message, errorTitle+serverName, want)

	message = faultMessage(serverName, faults, replayReport, 0, reportAt, labelOnly)
	want = "Time: 2026-12-19 23:40:28\n\nBlock I/O: 3 messages, 23:39:58 - 23:40:58\n  " + blockErrorAt(4, 1)
	assertMessage(t, message, errorTitle+serverName, want)
}

func TestFaultMessageSummarisesFaultsReportedBefore(t *testing.T) {
	t.Parallel()

	reported := &fault{
		device: "sdf", class: classBlock,
		first: blockErrorAt(5, 1), latest: blockErrorAt(5, 2),
		firstAt: startedAt, lastAt: startedAt.Add(time.Hour),
		next: reportAt.Add(time.Hour), total: 3, unreported: 1,
	}

	message := faultMessage(serverName, []*fault{reported}, digestReport, 0, reportAt.Add(time.Hour), labelOnly)
	want := "Time: 2026-12-20 00:40:28\n\nBlock I/O: 1 message since the last report, 3 in total, the last one at 00:39:58\n  " + blockErrorAt(5, 2)
	assertMessage(t, message, errorsTitle+serverName, want)

	message = faultMessage(serverName, []*fault{reported}, closingReport, 0, reportAt.Add(time.Hour), labelOnly)
	want = "Time: 2026-12-20 00:40:28\n\nBlock I/O: 1 message since the last report, 3 in total, the last one at 00:39:58, then quiet\n  " + blockErrorAt(5, 2)
	assertMessage(t, message, errorsTitle+serverName, want)
}

func TestFaultMessageCountsOverflowFaultsWithoutTheirText(t *testing.T) {
	t.Parallel()

	overflow := &fault{class: classOther, firstAt: startedAt, lastAt: startedAt.Add(time.Second), total: 12, unreported: 12}
	unknown := &fault{class: classJournal, first: journalChecksumError(), firstAt: startedAt, lastAt: startedAt, total: 1, unreported: 1}
	message := faultMessage(serverName, []*fault{unknown, overflow}, burstReport, 0, reportAt, labelOnly)

	want := "Time: 2026-12-19 23:40:28\n\nJournal: 1 message, 23:39:58 - 23:39:58\n  " + journalChecksumError() +
		"\n\nOther: 12 messages, 23:39:58 - 23:39:59"
	assertMessage(t, message, errorTitle+serverName, want)
}

func TestFaultMessageUsesFullStampsFromAnotherDay(t *testing.T) {
	t.Parallel()

	previous := startedAt.Add(20 * time.Minute)
	faults := []*fault{{
		device: "dm-20", class: classFilesystem,
		first: fsErrorAt(20, 1), latest: fsErrorAt(20, 2),
		firstAt: previous, lastAt: previous.Add(10 * time.Minute),
		total: 4, unreported: 4,
	}}
	next := reportAt.Add(3 * time.Hour)
	message := faultMessage(serverName, faults, burstReport, 0, next, labelOnly)
	want := "Time: 2026-12-20 02:40:28\n\nFilesystem: 4 messages, 2026-12-19 23:59:58 - 2026-12-20 00:09:58\n  " + fsErrorAt(20, 1)
	assertMessage(t, message, errorTitle+serverName, want)
}

func TestSpanUsesOneLayoutForBothStamps(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.Local)
	tests := []struct {
		first time.Time
		last  time.Time
		name  string
		want  string
	}{
		{
			name:  "both errors on the day of the report",
			first: now.Add(-time.Hour),
			last:  now.Add(-55 * time.Minute),
			want:  "09:00:00 - 09:05:00",
		},
		{
			name:  "the episode opened on the previous day",
			first: now.Add(-10*time.Hour - 10*time.Minute),
			last:  now.Add(-10 * time.Hour),
			want:  "2026-12-19 23:50:00 - 2026-12-20 00:00:00",
		},
		{
			name:  "the last error falls on the day after the report",
			first: now.Add(-time.Hour),
			last:  now.Add(14*time.Hour + 10*time.Minute),
			want:  "2026-12-20 09:00:00 - 2026-12-21 00:10:00",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := span(tc.first, tc.last, now); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestCount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want     string
		messages int
	}{
		{messages: 0, want: "0 messages"},
		{messages: 1, want: "1 message"},
		{messages: 1480, want: "1480 messages"},
	}

	for _, tc := range tests {
		if got := count(tc.messages); got != tc.want {
			t.Fatalf("expected %q, got %q", tc.want, got)
		}
	}
}

func TestReportKindTellsDigestsFromFirstReports(t *testing.T) {
	t.Parallel()

	for kind, want := range map[reportKind]bool{
		burstReport:   false,
		replayReport:  false,
		digestReport:  true,
		closingReport: true,
	} {
		if got := kind.digest(); got != want {
			t.Fatalf("expected digest %t for report kind %d, got %t", want, kind, got)
		}
	}
}
