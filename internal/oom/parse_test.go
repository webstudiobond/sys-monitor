package oom

import (
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/kernel"
)

func enriched(at time.Time, path, task, trigger string) kill {
	return kill{
		at: at, scope: memcgScope, name: "worker", oomMemcg: path, taskMemcg: task, trigger: trigger,
		pid: 501, uid: 1000, anonKB: 492032, totalKB: 2202009, score: 200,
		memcg: true, hasUID: true, hasScore: true, hasMemory: true,
	}
}

func systemWideKill(at time.Time, task, trigger string) kill {
	current := enriched(at, "", task, trigger)
	current.scope = systemScope
	current.memcg = false
	return current
}

func TestKillContextAwaitsTheKillLineOfAFreshSummary(t *testing.T) {
	t.Parallel()

	var context killContext
	if context.awaiting(alertBase) {
		t.Fatal("expected no hold before any summary")
	}

	if _, killed := context.observe(recordAt("s1", alertBase, summaryText(memcg, scopeA, scopeA, "worker", 501, 1000))); killed {
		t.Fatal("a summary line is not a kill")
	}
	if !context.awaiting(alertBase.Add(time.Second)) {
		t.Fatal("expected the cursor to wait for the kill line that follows the summary")
	}
	if context.awaiting(alertBase.Add(contextTTL + time.Second)) {
		t.Fatal("expected the hold to lapse once no kill line follows")
	}
	if context.awaiting(alertBase.Add(-time.Second)) {
		t.Fatal("expected a clock that stepped back not to hold the cursor")
	}

	if _, killed := context.observe(recordAt("s2", alertBase, killText(memcgScope, "worker", 501, 1000, 200))); !killed {
		t.Fatal("expected the kill line to be reported")
	}
	if context.awaiting(alertBase.Add(time.Second)) {
		t.Fatal("expected the hold to end once the kill line arrived")
	}
}

func TestKillContextAssociatesContextWithItsKill(t *testing.T) {
	t.Parallel()

	later := alertBase.Add(time.Hour)
	tests := []struct {
		name    string
		records []kernel.Record
		want    kill
		none    bool
	}{
		{
			name:    "adjacent summary",
			records: memcgEvent(alertBase),
			want:    enriched(alertBase, scopeA, scopeA+"/init.scope", "cache-node"),
		},
		{
			name: "summary matched by pid behind an unrelated line",
			records: []kernel.Record{
				recordAt("s1", alertBase, summaryText(memcg, scopeA, scopeA, "worker", 501, 1000)),
				recordAt("s2", alertBase, "Tasks state (memory values in pages):"),
				recordAt("s3", alertBase, killText(memcgScope, "worker", 501, 1000, 200)),
			},
			want: enriched(alertBase, scopeA, scopeA, ""),
		},
		{
			name: "stale summary gives way to a fresh cgroup stats line",
			records: []kernel.Record{
				recordAt("s1", alertBase, summaryText(memcg, scopeA, scopeA, "worker", 501, 1000)),
				recordAt("s2", later, "Memory cgroup stats for "+scopeB+":"),
				recordAt("s3", later, killText(memcgScope, "worker", 501, 1000, 200)),
			},
			want: enriched(later, scopeB, "", ""),
		},
		{
			name:    "kill without any context",
			records: []kernel.Record{recordAt("s1", alertBase, killText(memcgScope, "worker", 501, 1000, 200))},
			want:    enriched(alertBase, "", "", ""),
		},
		{
			name: "host wide kill keeps the task cgroup",
			records: []kernel.Record{
				recordAt("s1", alertBase, "cache-agent"+invokerSuffix),
				recordAt("s2", alertBase, summaryText(systemWide, "", scopeB, "worker", 501, 1000)),
				recordAt("s3", alertBase, killText(systemScope, "worker", 501, 1000, 200)),
			},
			want: systemWideKill(alertBase, scopeB, "cache-agent"),
		},
		{
			name: "summary of another process is ignored",
			records: []kernel.Record{
				recordAt("s1", alertBase, summaryText(memcg, scopeA, scopeA, "other", 777, 0)),
				recordAt("s2", alertBase, "Tasks state (memory values in pages):"),
				recordAt("s3", alertBase, killText(systemScope, "worker", 501, 1000, 200)),
			},
			want: systemWideKill(alertBase, "", ""),
		},
		{
			name: "stale invoker is ignored",
			records: []kernel.Record{
				recordAt("s1", alertBase, "cache-agent"+invokerSuffix),
				recordAt("s2", later, killText(systemScope, "worker", 501, 1000, 200)),
			},
			want: systemWideKill(later, "", ""),
		},
		{
			name:    "kill line that cannot be parsed yields no event",
			records: []kernel.Record{recordAt("s1", alertBase, "Out of memory: Killed process zero (worker)")},
			none:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var context killContext
			events := observeAll(&context, tc.records)
			if tc.none {
				if len(events) != 0 {
					t.Fatalf("expected no event, got %+v", events)
				}
				return
			}
			if len(events) != 1 || events[0] != tc.want {
				t.Fatalf("expected one event %+v, got %+v", tc.want, events)
			}
		})
	}
}

func TestKillContextKeepsTheContextOfConsecutiveKills(t *testing.T) {
	t.Parallel()

	var context killContext
	events := observeAll(&context, []kernel.Record{
		recordAt("k1", alertBase, "leader-node"+invokerSuffix),
		recordAt("k2", alertBase, cgroupStatsPrefix+scopeA+":"),
		recordAt("k3", alertBase, summaryText(memcg, scopeA, scopeA+"/init.scope", "first", 601, 1000)),
		recordAt("k4", alertBase, killText(memcgScope, "first", 601, 1000, 200)),
		recordAt("k5", alertBase, killText(memcgScope, "second", 602, 1000, 200)),
	})
	want := kill{
		at: alertBase, scope: memcgScope, name: "second", oomMemcg: scopeA, trigger: "leader-node",
		pid: 602, uid: 1000, anonKB: 492032, totalKB: 2202009, score: 200,
		memcg: true, hasUID: true, hasScore: true, hasMemory: true,
	}
	if len(events) != 2 || events[1] != want {
		t.Fatalf("expected the kill that follows a kill to share its context, got %+v", events)
	}
}

func TestKillContextForgetsTheContextOnceTheEventIsOver(t *testing.T) {
	t.Parallel()

	later := alertBase.Add(2 * time.Second)
	tests := []struct {
		name    string
		between string
	}{
		{name: "an unrelated record", between: "EXT4-fs warning (device sda1): something unrelated"},
		{name: "a rejected kill line", between: forgedAudit + ": Killed process 1 (systemd) total-vm:1kB" + forgedAuditTail},
		{name: "a rejected invocation", between: forgedAudit + "y invoked oom-killer: gfp_mask=0xd0, order=0, oom_score_adj=0" + forgedAuditTail},
		{name: "a rejected summary", between: summaryPrefix + "constraint=" + memcg + ",nodemask=(null),task=cron"},
		{name: "a rejected stats line", between: cgroupStatsPrefix + scopeB},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var context killContext
			events := observeAll(&context, append(memcgEvent(alertBase),
				recordAt("u1", alertBase.Add(time.Second), tc.between),
				killRecord("k9", later, "other", 777)))
			want := enriched(later, "", "", "")
			want.name, want.pid = "other", 777
			if len(events) != 2 || events[1] != want {
				t.Fatalf("expected the later kill to carry no context, got %+v", events)
			}
		})
	}
}

func TestKillContextIgnoresForgedLinesInsideAnEvent(t *testing.T) {
	t.Parallel()

	var context killContext
	events := observeAll(&context, []kernel.Record{
		recordAt("k1", alertBase, "real-node"+invokerSuffix),
		recordAt("k2", alertBase, forgedAudit+"y invoked oom-killer: gfp_mask=0xd0, order=0, oom_score_adj=0"+forgedAuditTail),
		recordAt("k3", alertBase, forgedAudit+": Killed process 1 (systemd) total-vm:1kB"+forgedAuditTail),
		recordAt("k4", alertBase, killText(systemScope, "worker", 501, 1000, 200)),
	})
	if want := systemWideKill(alertBase, "", "real-node"); len(events) != 1 || events[0] != want {
		t.Fatalf("expected the real kill to keep its own trigger, got %+v", events)
	}
}

func TestKillContextDropsThePreviousHeaderWhenANewOneBegins(t *testing.T) {
	t.Parallel()

	later := alertBase.Add(time.Second)
	var context killContext
	events := observeAll(&context, []kernel.Record{
		recordAt("k1", alertBase, cgroupStatsPrefix+scopeA+":"),
		recordAt("k2", alertBase, killText(memcgScope, "worker", 501, 1000, 200)),
		recordAt("k3", later, "other-node"+invokerSuffix),
		recordAt("k4", later, killText(memcgScope, "second", 502, 1000, 200)),
	})
	want := enriched(later, "", "", "other-node")
	want.name, want.pid = "second", 502
	if len(events) != 2 || events[0].oomMemcg != scopeA || events[1] != want {
		t.Fatalf("expected the new event to start without the previous cgroup, got %+v", events)
	}
}

func TestKillContextIgnoresContextDatedAfterTheKill(t *testing.T) {
	t.Parallel()

	header := alertBase.Add(time.Hour)
	var context killContext
	events := observeAll(&context, []kernel.Record{
		recordAt("k1", header, "early-node"+invokerSuffix),
		recordAt("k2", header, cgroupStatsPrefix+scopeA+":"),
		recordAt("k3", header, summaryText(memcg, scopeA, scopeA, "worker", 501, 1000)),
		recordAt("k4", alertBase, killText(memcgScope, "worker", 501, 1000, 200)),
	})
	if len(events) != 1 || events[0] != enriched(alertBase, "", "", "") {
		t.Fatalf("expected a kill dated before its header to carry no context, got %+v", events)
	}
}

func TestFresh(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		elapsed time.Duration
		want    bool
	}{
		{name: "same instant", want: true},
		{name: "end of the lifetime", elapsed: contextTTL, want: true},
		{name: "past the lifetime", elapsed: contextTTL + time.Nanosecond},
		{name: "clock stepped back", elapsed: -time.Nanosecond},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := fresh(alertBase.Add(tc.elapsed), alertBase); got != tc.want {
				t.Fatalf("expected %v for %+v, got %v", tc.want, tc.elapsed, got)
			}
		})
	}
}

func TestParseKill(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		line   string
		want   kill
		killed bool
	}{
		{
			name:   "full line",
			line:   killText(memcgScope, "worker", 501, 1000, 200),
			want:   kill{scope: memcgScope, name: "worker", pid: 501, uid: 1000, anonKB: 492032, totalKB: 2202009, score: 200, hasUID: true, hasScore: true, hasMemory: true},
			killed: true,
		},
		{
			name:   "name with spaces and parentheses",
			line:   killText(systemScope, "cache (worker) v2", 7, 0, 0),
			want:   kill{scope: systemScope, name: "cache (worker) v2", pid: 7, uid: 0, anonKB: 492032, totalKB: 2202009, hasUID: true, hasScore: true, hasMemory: true},
			killed: true,
		},
		{
			name:   "line without memory details",
			line:   "Out of memory: Killed process 9 (web)",
			want:   kill{scope: systemScope, name: "web", pid: 9},
			killed: true,
		},
		{
			name:   "unknown and reordered fields are skipped",
			line:   "Out of memory: Killed process 11 (api) pgtables:64kB, extra, anon-rss:1024kB, future-field:5, oom_score_adj:-500",
			want:   kill{scope: systemScope, name: "api", pid: 11, anonKB: 1024, score: -500, hasScore: true, hasMemory: true},
			killed: true,
		},
		{
			name:   "malformed memory value",
			line:   "Out of memory: Killed process 12 (cron) total-vm:manykB, anon-rss:2048kB",
			want:   kill{scope: systemScope, name: "cron", pid: 12, anonKB: 2048, hasMemory: true},
			killed: true,
		},
		{
			name:   "malformed uid and score",
			line:   "Out of memory: Killed process 13 (agent) UID:root oom_score_adj:high",
			want:   kill{scope: systemScope, name: "agent", pid: 13},
			killed: true,
		},
		{
			name:   "negative uid is rejected",
			line:   "Out of memory: Killed process 20 (bot) UID:-1",
			want:   kill{scope: systemScope, name: "bot", pid: 20},
			killed: true,
		},
		{
			name:   "uid at the uint32 limit",
			line:   "Out of memory: Killed process 21 (tool) UID:4294967295",
			want:   kill{scope: systemScope, name: "tool", pid: 21, uid: ^uint32(0), hasUID: true},
			killed: true,
		},
		{
			name:   "uid beyond uint32 is rejected",
			line:   "Out of memory: Killed process 22 (agent) UID:4294967296",
			want:   kill{scope: systemScope, name: "agent", pid: 22},
			killed: true,
		},
		{
			name:   "closing parenthesis inside the metrics tail",
			line:   "Out of memory: Killed process 23 (queue) total-vm:64kB, anon-rss:32kB, note:(x)",
			want:   kill{scope: systemScope, name: "queue", pid: 23, anonKB: 32, totalKB: 64, hasMemory: true},
			killed: true,
		},
		{
			name:   "name with parentheses and no memory details",
			line:   "Out of memory: Killed process 24 (cache (worker) v2)",
			want:   kill{scope: systemScope, name: "cache (worker) v2", pid: 24},
			killed: true,
		},
		{
			name:   "empty name",
			line:   "Out of memory: Killed process 14 () total-vm:0kB",
			want:   kill{scope: systemScope, name: fallbackName, pid: 14},
			killed: true,
		},
		{
			name:   "control characters in the name are escaped",
			line:   "Out of memory: Killed process 15 (\x1b[31mred\x1b[0m)",
			want:   kill{scope: systemScope, name: `\x1b[31mred\x1b[0m`, pid: 15},
			killed: true,
		},
		{
			name:   "long name is cut to its limit",
			line:   killText(systemScope, strings.Repeat("n", 200), 16, 0, 0),
			want:   kill{scope: systemScope, name: strings.Repeat("n", maxNameBytes), pid: 16, anonKB: 492032, totalKB: 2202009, hasUID: true, hasScore: true, hasMemory: true},
			killed: true,
		},
		{
			name:   "kill of the allocating task",
			line:   "Out of memory (oom_kill_allocating_task): Killed process 3 (db) total-vm:64kB",
			want:   kill{scope: "Out of memory (oom_kill_allocating_task)", name: "db", pid: 3, totalKB: 64, hasMemory: true},
			killed: true,
		},
		{
			name:   "line without a scope on kernels before 5.4",
			line:   "Killed process 4 (mail) total-vm:64kB, anon-rss:32kB",
			want:   kill{name: "mail", pid: 4, anonKB: 32, totalKB: 64, hasMemory: true},
			killed: true,
		},
		{name: "forged kill inside an audit line", line: forgedAudit + ": Killed process 1 (systemd) total-vm:999999kB" + forgedAuditTail},
		{name: "unknown scope", line: "Killed by the kernel: Killed process 5 (web)"},
		{name: "scope not at the start of the line", line: "xOut of memory: Killed process 5 (web)"},
		{name: "allocating task variant of a cgroup kill", line: "Memory cgroup out of memory (oom_kill_allocating_task): Killed process 5 (web)"},
		{name: "not a kill", line: "Invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL)"},
		{name: "missing pid", line: "Out of memory: Killed process zero (queue)"},
		{name: "pid beyond the kernel range", line: "Out of memory: Killed process 4294967296 (queue)"},
		{name: "unterminated name", line: "Out of memory: Killed process 17 (queue"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, killed := parseKill(tc.line)
			if killed != tc.killed || got != tc.want {
				t.Fatalf("parseKill(%q) = %+v, %v, want %+v, %v", tc.line, got, killed, tc.want, tc.killed)
			}
		})
	}
}

func TestParseSummary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want *oomSummary
		name string
		line string
	}{
		{
			name: "memory cgroup kill",
			line: summaryText(memcg, scopeA, scopeA+"/init.scope", "worker", 501, 1000),
			want: &oomSummary{constraint: memcg, oomMemcg: scopeA, taskMemcg: scopeA + "/init.scope", pid: 501},
		},
		{
			name: "host wide kill has no cgroups",
			line: summaryText(systemWide, "", "", "worker", 501, 1000),
			want: &oomSummary{constraint: systemWide, pid: 501},
		},
		{
			name: "task name with commas and key lookalikes",
			line: summaryText(memcg, scopeA, scopeA, "odd,name=1,pid=2", 501, 1000),
			want: &oomSummary{constraint: memcg, oomMemcg: scopeA, taskMemcg: scopeA, pid: 501},
		},
		{
			name: "path with commas",
			line: summaryText(memcg, "/system.slice/app,odd.scope", scopeA, "worker", 501, 1000),
			want: &oomSummary{constraint: memcg, oomMemcg: "/system.slice/app,odd.scope", taskMemcg: scopeA, pid: 501},
		},
		{
			name: "cgroups are cut and escaped",
			line: summaryText(memcg, "/"+strings.Repeat("p", 300)+"\u202e", scopeB, "worker", 501, 1000),
			want: &oomSummary{constraint: memcg, oomMemcg: "/" + strings.Repeat("p", maxScopeBytes-1), taskMemcg: scopeB, pid: 501},
		},
		{name: "missing uid", line: "oom-kill:constraint=CONSTRAINT_MEMCG,task=worker,pid=501"},
		{name: "non numeric pid", line: "oom-kill:constraint=CONSTRAINT_MEMCG,task=worker,pid=abc,uid=0"},
		{name: "pid beyond the kernel range", line: "oom-kill:constraint=CONSTRAINT_MEMCG,task=worker,pid=4294967296,uid=0"},
		{name: "missing prefix", line: "constraint=CONSTRAINT_MEMCG,task=worker,pid=501,uid=0"},
		{name: "another line", line: "oom-kill: constraint=CONSTRAINT_MEMCG"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := parseSummary(tc.line)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("parseSummary(%q) = %+v, want %+v", tc.line, got, tc.want)
			}
		})
	}
}

func TestSummaryValue(t *testing.T) {
	t.Parallel()

	line := "constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=/a,b.scope,task_memcg=/c.scope,task=odd,pid=5,uid=0"
	tests := []struct {
		name      string
		key       string
		want      string
		following []string
	}{
		{name: "first key after the prefix", key: "constraint", want: memcg, following: []string{"nodemask"}},
		{name: "middle key ends at the following key", key: "cpuset", want: "/", following: []string{"mems_allowed"}},
		{name: "value with commas ends at its known successor", key: "oom_memcg", want: "/a,b.scope", following: []string{"task_memcg", "task"}},
		{name: "value ends before task", key: "task_memcg", want: "/c.scope", following: []string{"task"}},
		{name: "absent key", key: "missing", want: ""},
		{name: "key only looked up with its leading comma", key: "kill", want: ""},
		{name: "last key runs to the end", key: "uid", want: "0"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := summaryValue(line, tc.key, tc.following...); got != tc.want {
				t.Fatalf("summaryValue(%q) = %q, want %q", tc.key, got, tc.want)
			}
		})
	}
}

func TestParseInvocation(t *testing.T) {
	t.Parallel()

	at := alertBase.Add(time.Second)
	tests := []struct {
		want *invocation
		name string
		line string
	}{
		{name: "invoker", line: "cache-node" + invokerSuffix, want: &invocation{name: "cache-node", at: at}},
		{name: "name with spaces", line: "  node worker " + invokerSuffix, want: &invocation{name: "node worker", at: at}},
		{name: "escape sequence in the name", line: "\x1b[0mnode" + invokerSuffix, want: &invocation{name: `\x1b[0mnode`, at: at}},
		{name: "layout of kernel 4.19", line: "cache-node invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL), nodemask=(null), order=0, oom_score_adj=0", want: &invocation{name: "cache-node", at: at}},
		{name: "longest name", line: "abcdefghijklmno" + invokerSuffix, want: &invocation{name: "abcdefghijklmno", at: at}},
		{name: "name beyond the kernel limit", line: "abcdefghijklmnop" + invokerSuffix},
		{name: "empty name", line: invokerSuffix},
		{name: "blank name", line: "   " + invokerSuffix},
		{name: "forged invocation inside an audit line", line: forgedAudit + "y invoked oom-killer: gfp_mask=0xd0, order=0, oom_score_adj=0" + forgedAuditTail},
		{name: "not an invocation", line: "cache-node invoked something else:"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := parseInvocation(tc.line, at)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("parseInvocation(%q) = %+v, want %+v", tc.line, got, tc.want)
			}
		})
	}
}

func TestParseCgroupStats(t *testing.T) {
	t.Parallel()

	at := alertBase.Add(time.Second)
	tests := []struct {
		want *cgroupStats
		name string
		line string
	}{
		{name: "stats line", line: "Memory cgroup stats for " + scopeA + ":", want: &cgroupStats{path: scopeA, at: at}},
		{name: "missing colon", line: "Memory cgroup stats for " + scopeA},
		{name: "another line", line: "Memory cgroup out of memory"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := parseCgroupStats(tc.line, at)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("parseCgroupStats(%q) = %+v, want %+v", tc.line, got, tc.want)
			}
		})
	}
}
