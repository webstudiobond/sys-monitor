package oom

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestKillMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want string
		kill kill
	}{
		{
			name: "memory cgroup kill with everything known",
			kill: enriched(alertBase, scopeA, scopeA+"/init.scope", "cache-node"),
			want: "Time: 2026-12-19 12:00:00\n" +
				"Killed At: 2026-12-19 12:00:00\n" +
				"Victim: worker (pid 501, uid 1000, oom_score_adj 200)\n" +
				"Memory: anon-rss 480.5 MB, total-vm 2.1 GB\n" +
				"Scope: memory cgroup /system.slice/app-aaaa.scope\n" +
				"Task cgroup: /system.slice/app-aaaa.scope/init.scope\n" +
				"Trigger: cache-node invoked oom-killer",
		},
		{
			name: "host wide kill shows no scope but keeps the task cgroup",
			kill: systemWideKill(alertBase, scopeB, ""),
			want: "Time: 2026-12-19 12:00:00\n" +
				"Killed At: 2026-12-19 12:00:00\n" +
				"Victim: worker (pid 501, uid 1000, oom_score_adj 200)\n" +
				"Memory: anon-rss 480.5 MB, total-vm 2.1 GB\n" +
				"Task cgroup: /system.slice/app-bbbb.scope",
		},
		{
			name: "task cgroup equal to the scope is not repeated",
			kill: enriched(alertBase, scopeA, scopeA, ""),
			want: "Time: 2026-12-19 12:00:00\n" +
				"Killed At: 2026-12-19 12:00:00\n" +
				"Victim: worker (pid 501, uid 1000, oom_score_adj 200)\n" +
				"Memory: anon-rss 480.5 MB, total-vm 2.1 GB\n" +
				"Scope: memory cgroup /system.slice/app-aaaa.scope",
		},
		{
			name: "scope without a known path",
			kill: enriched(alertBase, "", "", ""),
			want: "Time: 2026-12-19 12:00:00\n" +
				"Killed At: 2026-12-19 12:00:00\n" +
				"Victim: worker (pid 501, uid 1000, oom_score_adj 200)\n" +
				"Memory: anon-rss 480.5 MB, total-vm 2.1 GB\n" +
				"Scope: memory cgroup",
		},
		{
			name: "bare kill without memory details",
			kill: kill{at: alertBase.Add(-time.Minute), name: "site", pid: 9},
			want: "Time: 2026-12-19 12:00:00\n" +
				"Killed At: 2026-12-19 11:59:00\n" +
				"Victim: site (pid 9)",
		},
		{
			name: "huge and tiny memory values",
			kill: kill{at: alertBase, name: "db", pid: 2, anonKB: 512, totalKB: 1073741824, hasMemory: true},
			want: "Time: 2026-12-19 12:00:00\n" +
				"Killed At: 2026-12-19 12:00:00\n" +
				"Victim: db (pid 2)\n" +
				"Memory: anon-rss 512 KB, total-vm 1.0 TB",
		},
		{
			name: "negative adjustment without a uid",
			kill: kill{at: alertBase, name: "mail", pid: 3, score: -1000, hasScore: true},
			want: "Time: 2026-12-19 12:00:00\n" +
				"Killed At: 2026-12-19 12:00:00\n" +
				"Victim: mail (pid 3, oom_score_adj -1000)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			message := killMessage("srv", &tc.kill, alertBase)
			if message.Category != notify.CategoryOOM || message.Title != "💀 OOM Kill: srv" || message.ID == "" || message.Body != tc.want {
				t.Fatalf("unexpected message %+v, want body:\n%s", message, tc.want)
			}
		})
	}
}

func TestKillMessagesCarryUniqueIDs(t *testing.T) {
	t.Parallel()

	victim := sampleKills(1, alertBase)[0]
	first := killMessage("srv", victim, alertBase)
	second := killMessage("srv", victim, alertBase)
	if first.ID == "" || second.ID == "" || first.ID == second.ID {
		t.Fatalf("expected a fresh ID for every detailed alert, got %q and %q", first.ID, second.ID)
	}
}

func TestDigestIDFollowsTheKillCount(t *testing.T) {
	t.Parallel()

	events := sampleKills(2, alertBase)
	var pending batch
	pending.add(events[0])
	first := digestMessage("srv", &pending, alertBase).ID
	pending.add(events[1])
	second := digestMessage("srv", &pending, alertBase).ID
	if first != pending.id+"_1" || second != pending.id+"_2" {
		t.Fatalf("expected the digest ID to follow the kill count, got %q then %q", first, second)
	}
}

func TestDigestMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		want     string
		events   []*kill
		downtime time.Duration
	}{
		{
			name:     "storm after downtime",
			events:   sampleKills(digestListSize+1, alertBase),
			downtime: 2*time.Hour + 5*time.Minute,
			want: "Time: 2026-12-19 12:00:00\n" +
				"Downtime: 2h5m0s\n" +
				"Period: 2026-12-19 12:00:00 - 2026-12-19 12:05:00\n" +
				"OOM kills: 6\n" +
				"Showing the latest 5.\n" +
				"\n" +
				"12:01:00 proc-1 (pid 601) /system.slice/app-aaaa.scope\n" +
				"12:02:00 proc-2 (pid 602) /system.slice/app-aaaa.scope\n" +
				"12:03:00 proc-3 (pid 603) /system.slice/app-aaaa.scope\n" +
				"12:04:00 proc-4 (pid 604) /system.slice/app-aaaa.scope\n" +
				"12:05:00 proc-5 (pid 605) /system.slice/app-aaaa.scope",
		},
		{
			name:   "single kill with a long cgroup path",
			events: []*kill{{at: alertBase, name: "cron", pid: 9, taskMemcg: "/" + strings.Repeat("x", 200)}},
			want: "Time: 2026-12-19 12:00:00\n" +
				"Period: 2026-12-19 12:00:00 - 2026-12-19 12:00:00\n" +
				"OOM kills: 1\n" +
				"\n" +
				"12:00:00 cron (pid 9) /" + strings.Repeat("x", digestPathSize-1),
		},
		{
			name:   "kill without a location",
			events: []*kill{{at: alertBase, name: "tool", pid: 9}},
			want: "Time: 2026-12-19 12:00:00\n" +
				"Period: 2026-12-19 12:00:00 - 2026-12-19 12:00:00\n" +
				"OOM kills: 1\n" +
				"\n" +
				"12:00:00 tool (pid 9)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var pending batch
			for _, event := range tc.events {
				pending.add(event)
			}
			pending.downtime = tc.downtime

			message := digestMessage("srv", &pending, alertBase)
			if message.Category != notify.CategoryOOM || message.Title != "💀 OOM Kills: srv" ||
				message.ID != pending.id+"_"+strconv.Itoa(pending.total) || message.Body != tc.want {
				t.Fatalf("unexpected message %+v, want body:\n%s", message, tc.want)
			}
		})
	}
}

func TestFormatMemory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want      string
		kilobytes uint64
	}{
		{want: "0 KB", kilobytes: 0},
		{want: "512 KB", kilobytes: 512},
		{want: "1.0 MB", kilobytes: 1024},
		{want: "480.5 MB", kilobytes: 492032},
		{want: "1.0 GB", kilobytes: 1048576},
		{want: "2.1 GB", kilobytes: 2202009},
		{want: "1.0 TB", kilobytes: 1073741824},
		{want: "1.0 PB", kilobytes: 1099511627776},
		{want: "16777216.0 PB", kilobytes: ^uint64(0)},
	}

	for _, tc := range tests {
		if got := formatMemory(tc.kilobytes); got != tc.want {
			t.Fatalf("formatMemory(%d) = %q, want %q", tc.kilobytes, got, tc.want)
		}
	}
}
