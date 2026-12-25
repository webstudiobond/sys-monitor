package oom

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	maxNameBytes      = 64
	maxTriggerBytes   = 64
	maxScopeBytes     = 256
	maxCommBytes      = 15
	contextTTL        = 5 * time.Second
	memcgConstraint   = "CONSTRAINT_MEMCG"
	cgroupScopePrefix = "Memory cgroup"
	cgroupStatsPrefix = "Memory cgroup stats for "
	summaryPrefix     = "oom-kill:"
	invokerMarker     = " invoked oom-killer: gfp_mask="
	memoryTail        = ") total-vm:"
	fallbackName      = "unknown"
)

var (
	killLine    = regexp.MustCompile(`^(?:(Out of memory(?: \(oom_kill_allocating_task\))?|Memory cgroup out of memory): )?Killed process (\d+) \((.*)$`)
	summaryTail = regexp.MustCompile(`task=(.*),pid=(\d+),uid=(-?\d+)$`)
)

type kill struct {
	at        time.Time
	scope     string
	name      string
	oomMemcg  string
	taskMemcg string
	trigger   string
	uid       uint32
	anonKB    uint64
	totalKB   uint64
	score     int
	pid       uint32
	memcg     bool
	hasUID    bool
	hasScore  bool
	hasMemory bool
}

type killContext struct {
	summary  *oomSummary
	invoker  *invocation
	stats    *cgroupStats
	seen     string
	consumed bool
}

type oomSummary struct {
	at         time.Time
	constraint string
	oomMemcg   string
	taskMemcg  string
	cursor     string
	pid        uint32
}

type invocation struct {
	at   time.Time
	name string
}

type cgroupStats struct {
	at   time.Time
	path string
}

func (c *killContext) observe(record kernel.Record) (kill, bool) {
	adjacent := c.summary != nil && c.summary.cursor == c.seen
	c.seen = record.Cursor
	if event, killed := parseKill(record.Message); killed {
		event.at = record.At
		c.enrich(&event, adjacent)
		c.consumed = true
		return event, true
	}
	if !c.keepHeader(record) && c.consumed {
		c.forget()
	}
	return kill{}, false
}

func (c *killContext) keepHeader(record kernel.Record) bool {
	switch {
	case strings.Contains(record.Message, invokerMarker):
		parsed := parseInvocation(record.Message, record.At)
		if parsed == nil {
			return false
		}
		c.begin()
		c.invoker = parsed
	case strings.HasPrefix(record.Message, summaryPrefix):
		parsed := parseSummary(record.Message)
		if parsed == nil {
			return false
		}
		parsed.at = record.At
		parsed.cursor = record.Cursor
		c.begin()
		c.summary = parsed
	case strings.HasPrefix(record.Message, cgroupStatsPrefix):
		parsed := parseCgroupStats(record.Message, record.At)
		if parsed == nil {
			return false
		}
		c.begin()
		c.stats = parsed
	default:
		return false
	}
	return true
}

func (c *killContext) begin() {
	if c.consumed {
		c.forget()
	}
}

func (c *killContext) forget() {
	c.summary, c.invoker, c.stats, c.consumed = nil, nil, nil, false
}

func (c *killContext) enrich(event *kill, adjacent bool) {
	event.memcg = strings.HasPrefix(event.scope, cgroupScopePrefix)
	summary := c.summary
	c.summary = nil
	if summary != nil && (adjacent || summary.pid == event.pid) && fresh(event.at, summary.at) {
		event.oomMemcg = summary.oomMemcg
		event.taskMemcg = summary.taskMemcg
		event.memcg = summary.constraint == memcgConstraint
	} else if event.memcg && c.stats != nil && fresh(event.at, c.stats.at) {
		event.oomMemcg = c.stats.path
	}
	if c.invoker != nil && fresh(event.at, c.invoker.at) {
		event.trigger = c.invoker.name
	}
}

func (c *killContext) awaiting(now time.Time) bool {
	return c.summary != nil && c.summary.cursor == c.seen && fresh(now, c.summary.at)
}

func fresh(at, reference time.Time) bool {
	elapsed := at.Sub(reference)
	return elapsed >= 0 && elapsed <= contextTTL
}

func parseKill(message string) (kill, bool) {
	match := killLine.FindStringSubmatch(message)
	if match == nil {
		return kill{}, false
	}
	pid, err := strconv.ParseUint(match[2], 10, 32)
	if err != nil {
		return kill{}, false
	}
	name, tail, found := splitVictim(match[3])
	if !found {
		return kill{}, false
	}
	event := kill{pid: uint32(pid), name: victimName(name), scope: cgroupPath(match[1])}
	parseKillTail(&event, tail)
	event.hasMemory = event.anonKB > 0 || event.totalKB > 0
	return event, true
}

func splitVictim(rest string) (name, tail string, found bool) {
	name, metrics, found := strings.CutLast(rest, memoryTail)
	if found {
		return name, "total-vm:" + metrics, true
	}
	name, tail, found = strings.CutLast(rest, ")")
	return name, strings.TrimPrefix(tail, " "), found
}

func parseKillTail(event *kill, tail string) {
	for field := range strings.FieldsSeq(tail) {
		key, raw, found := strings.Cut(strings.TrimSuffix(field, ","), ":")
		if !found {
			continue
		}
		switch key {
		case "total-vm":
			event.totalKB = parseKilobytes(raw)
		case "anon-rss":
			event.anonKB = parseKilobytes(raw)
		case "UID":
			if uid, err := strconv.ParseUint(raw, 10, 32); err == nil {
				event.uid = uint32(uid)
				event.hasUID = true
			}
		case "oom_score_adj":
			if score, err := strconv.Atoi(raw); err == nil {
				event.score = score
				event.hasScore = true
			}
		}
	}
}

func parseKilobytes(raw string) uint64 {
	value, err := strconv.ParseUint(strings.TrimSuffix(raw, "kB"), 10, 64)
	if err != nil {
		return 0
	}
	return value
}

func parseInvocation(message string, at time.Time) *invocation {
	name, _, found := strings.Cut(message, invokerMarker)
	if !found || name == "" || len(name) > maxCommBytes {
		return nil
	}
	clean := printable.Clip(strings.TrimSpace(name), maxTriggerBytes)
	if clean == "" {
		return nil
	}
	return &invocation{name: clean, at: at}
}

func parseSummary(message string) *oomSummary {
	body, found := strings.CutPrefix(message, summaryPrefix)
	if !found {
		return nil
	}
	tail := summaryTail.FindStringSubmatch(body)
	if tail == nil {
		return nil
	}
	pid, err := strconv.ParseUint(tail[2], 10, 32)
	if err != nil {
		return nil
	}
	return &oomSummary{
		constraint: summaryValue(body, "constraint", "nodemask"),
		oomMemcg:   cgroupPath(summaryValue(body, "oom_memcg", "task_memcg", "task")),
		taskMemcg:  cgroupPath(summaryValue(body, "task_memcg", "task")),
		pid:        uint32(pid),
	}
}

func summaryValue(line, key string, following ...string) string {
	rest, found := strings.CutPrefix(line, key+"=")
	if !found {
		index := strings.Index(line, ","+key+"=")
		if index < 0 {
			return ""
		}
		rest = line[index+len(key)+2:]
	}
	end := len(rest)
	for _, next := range following {
		if index := strings.Index(rest, ","+next+"="); index >= 0 && index < end {
			end = index
		}
	}
	return rest[:end]
}

func parseCgroupStats(message string, at time.Time) *cgroupStats {
	path, found := strings.CutPrefix(message, cgroupStatsPrefix)
	if !found || !strings.HasSuffix(path, ":") {
		return nil
	}
	return &cgroupStats{path: cgroupPath(strings.TrimSuffix(path, ":")), at: at}
}

func victimName(name string) string {
	clean := printable.Clip(strings.TrimSpace(name), maxNameBytes)
	if clean == "" {
		return fallbackName
	}
	return clean
}

func cgroupPath(path string) string {
	return printable.Clip(strings.TrimSpace(path), maxScopeBytes)
}
