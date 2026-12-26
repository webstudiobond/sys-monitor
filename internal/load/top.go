package load

import (
	"cmp"
	"fmt"
	"log/slog"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	userTimeIndex        = 11
	systemTimeIndex      = 12
	startTimeIndex       = 19
	rssIndex             = 21
	processUIDIndex      = 1
	dockerShortIDLen     = 12
	kilobytesPerMB       = 1 << 10
	kilobytesPerGB       = 1 << 20
	processStatMinFields = 20
)

type processStat struct {
	startTime  uint64
	systemTime uint64
	userTime   uint64
	rssPages   uint64
}

type processCandidate struct {
	cpuTime   uint64
	rssPages  uint64
	startTime uint64
	pid       int
}

type process struct {
	name       string
	unit       string
	user       string
	pid        int
	residentKB uint64
	cpuPct     float64
	memPct     float64
}

type processDetail struct {
	name       string
	unit       string
	residentKB uint64
	uid        int
}

func readProcessStat(proc *procfs, pid int) (processStat, bool) {
	data, ok := proc.readOptional(strconv.Itoa(pid) + "/stat")
	if !ok {
		return processStat{}, false
	}
	return parseProcessStat(data)
}

func readProcessTimes(proc *procfs) map[int]processStat {
	pids, truncated, err := proc.pids()
	if err != nil {
		slog.Debug("process directories are unreadable", "error", err)
		return nil
	}
	if truncated {
		slog.Warn("process listing truncated at sampling limit", "limit", maxSampledPIDs)
	}
	stats := make(map[int]processStat, len(pids))
	for _, pid := range pids {
		if stat, valid := readProcessStat(proc, pid); valid {
			stats[pid] = stat
		}
	}
	return stats
}

func (m *Monitor) readProcesses(proc *procfs, before, after *counters, memTotalKB uint64) (top []*process, self *process) {
	cpuTotal := counterDelta(before.cpu.total, after.cpu.total)
	cores := max(after.cpuCores, 1)
	candidates := make([]processCandidate, 0, len(after.processes))
	for pid, current := range after.processes {
		previous, ok := before.processes[pid]
		if !ok || previous.startTime != current.startTime {
			continue
		}
		cpuTime := counterDelta(previous.userTime, current.userTime) + counterDelta(previous.systemTime, current.systemTime)
		if m.selfPID > 0 && pid == m.selfPID {
			self = buildSelfProcess(proc, pid, current.startTime, cpuTime, cpuTotal, cores, memTotalKB)
			continue
		}
		candidates = append(candidates, processCandidate{
			cpuTime:   cpuTime,
			rssPages:  current.rssPages,
			startTime: current.startTime,
			pid:       pid,
		})
	}
	slices.SortFunc(candidates, compareCandidates)

	limit := min(len(candidates), topProcessLimit)
	result := make([]*process, 0, limit)
	userCache := make(map[int]string, limit)
	for _, candidate := range candidates {
		if len(result) >= topProcessLimit {
			break
		}
		detail, ok := readProcessDetail(proc, candidate.pid, candidate.startTime)
		if !ok {
			continue
		}
		result = append(result, &process{
			name:       detail.name,
			unit:       detail.unit,
			user:       resolveUserName(detail.uid, userCache, m.userNames),
			pid:        candidate.pid,
			residentKB: detail.residentKB,
			cpuPct:     percentage(candidate.cpuTime, cpuTotal) * float64(cores),
			memPct:     percentage(detail.residentKB, memTotalKB),
		})
	}
	slices.SortFunc(result, compareProcesses)
	return result, self
}

func buildSelfProcess(proc *procfs, pid int, startTime, cpuTime, cpuTotal uint64, cores int, memTotalKB uint64) *process {
	detail, ok := readProcessDetail(proc, pid, startTime)
	if !ok {
		return nil
	}
	return &process{
		pid:        pid,
		residentKB: detail.residentKB,
		cpuPct:     percentage(cpuTime, cpuTotal) * float64(cores),
		memPct:     percentage(detail.residentKB, memTotalKB),
	}
}

func compareCandidates(left, right processCandidate) int {
	if order := cmp.Compare(right.cpuTime, left.cpuTime); order != 0 {
		return order
	}
	if order := cmp.Compare(right.rssPages, left.rssPages); order != 0 {
		return order
	}
	return cmp.Compare(left.pid, right.pid)
}

func resolveUserName(uid int, cache map[int]string, lookup func(int) string) string {
	if uid < 0 {
		return "?"
	}
	if name, ok := cache[uid]; ok {
		return name
	}
	name := printable.Text(lookup(uid))
	cache[uid] = name
	return name
}

func compareProcesses(left, right *process) int {
	if order := cmp.Compare(right.cpuPct, left.cpuPct); order != 0 {
		return order
	}
	if order := cmp.Compare(right.residentKB, left.residentKB); order != 0 {
		return order
	}
	return cmp.Compare(left.pid, right.pid)
}

func systemUserName(uid int) string {
	if uid < 0 {
		return "?"
	}
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return strconv.Itoa(uid)
	}
	return account.Username
}

func readProcessDetail(proc *procfs, pid int, startTime uint64) (processDetail, bool) {
	pidText := strconv.Itoa(pid)
	statusData, ok := proc.readOptional(pidText + "/status")
	if !ok {
		return processDetail{}, false
	}
	detail := parseProcessStatus(statusData)
	detail.name = printable.Text(detail.name)
	if cgroupData, found := proc.readOptional(pidText + "/cgroup"); found {
		detail.unit = printable.Text(parseCgroupUnit(cgroupData))
	}
	stat, valid := readProcessStat(proc, pid)
	if !valid || stat.startTime != startTime {
		return processDetail{}, false
	}
	return detail, true
}

func parseProcessStat(data []byte) (processStat, bool) {
	text := strings.TrimSpace(string(data))
	commandStart := strings.Index(text, "(")
	commandEnd := strings.LastIndex(text, ")")
	if commandStart < 0 || commandStart > commandEnd {
		return processStat{}, false
	}
	fields := strings.Fields(text[commandEnd+1:])
	if len(fields) < processStatMinFields {
		return processStat{}, false
	}

	var current processStat
	for _, target := range []struct {
		value *uint64
		field string
	}{{&current.userTime, fields[userTimeIndex]}, {&current.systemTime, fields[systemTimeIndex]}, {&current.startTime, fields[startTimeIndex]}} {
		value, ok := parseCounter(target.field)
		if !ok {
			return processStat{}, false
		}
		*target.value = value
	}
	if len(fields) > rssIndex {
		rssPages, ok := parseCounter(fields[rssIndex])
		if ok {
			current.rssPages = rssPages
		}
	}
	return current, true
}

func parseProcessStatus(data []byte) processDetail {
	detail := processDetail{uid: -1}
	for line := range strings.SplitSeq(string(data), "\n") {
		key, raw, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		switch key {
		case "Name":
			detail.name = strings.TrimSpace(raw)
		case "Uid":
			detail.uid = parseUID(raw)
		case "VmRSS":
			detail.residentKB, _ = parseKilobytes(raw)
		}
	}
	return detail
}

func parseCgroupUnit(data []byte) string {
	var service string
	for line := range strings.SplitSeq(string(data), "\n") {
		_, rest, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found {
			continue
		}
		_, path, found := strings.Cut(rest, ":")
		if !found || path == "" {
			continue
		}
		unit, isDocker := unitFromCgroupPath(path)
		if isDocker {
			return unit
		}
		if unit != "" && service == "" {
			service = unit
		}
	}
	return service
}

func unitFromCgroupPath(path string) (unit string, isDocker bool) {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for index, segment := range segments {
		if id, ok := dockerContainerID(segment); ok {
			return "docker:" + id, true
		}
		if segment == "docker" && index+1 < len(segments) && isContainerHex(segments[index+1]) {
			return "docker:" + segments[index+1][:dockerShortIDLen], true
		}
	}
	for _, segment := range slices.Backward(segments) {
		if len(segment) > len(".service") && strings.HasSuffix(segment, ".service") {
			return segment, false
		}
	}
	return "", false
}

func dockerContainerID(segment string) (string, bool) {
	rest, ok := strings.CutPrefix(segment, "docker-")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, ".scope")
	if !ok || !isContainerHex(id) {
		return "", false
	}
	return id[:dockerShortIDLen], true
}

func isContainerHex(value string) bool {
	if len(value) < dockerShortIDLen {
		return false
	}
	for index := range len(value) {
		ch := value[index]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') && (ch < 'A' || ch > 'F') {
			return false
		}
	}
	return true
}

func parseUID(raw string) int {
	fields := strings.Fields(raw)
	if len(fields) <= processUIDIndex {
		return -1
	}
	uid, err := strconv.Atoi(fields[processUIDIndex])
	if err != nil {
		return -1
	}
	return uid
}

func renderProcesses(processes []*process) string {
	if len(processes) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("Top Processes:\n")
	for index, current := range processes {
		fmt.Fprintf(&out, "%d. %.1f%% CPU | %s (%.1f%%) | %s | %s (pid %d)\n",
			index+1,
			current.cpuPct,
			humanKilobytes(current.residentKB),
			current.memPct,
			current.user,
			formatProcessLabel(current.name, current.unit),
			current.pid,
		)
	}
	return strings.TrimRight(out.String(), "\n")
}

func renderSelfDiagnostics(self *process) string {
	if self == nil {
		return ""
	}
	return fmt.Sprintf("Self-Diagnostics:\nsys-monitor: %.1f%% CPU | %s (%.1f%%) | pid %d",
		self.cpuPct,
		humanKilobytes(self.residentKB),
		self.memPct,
		self.pid,
	)
}

func formatProcessLabel(name, unit string) string {
	if name == "" {
		if unit == "" {
			return "unknown"
		}
		return unit
	}
	if unit == "" {
		return name
	}
	if strings.TrimSuffix(unit, ".service") == name {
		return unit
	}
	return name + " [" + unit + "]"
}

func humanKilobytes(kilobytes uint64) string {
	switch {
	case kilobytes >= kilobytesPerGB:
		return strconv.FormatFloat(float64(kilobytes)/kilobytesPerGB, 'f', 1, 64) + "G"
	case kilobytes >= kilobytesPerMB:
		return strconv.FormatFloat(float64(kilobytes)/kilobytesPerMB, 'f', 0, 64) + "M"
	default:
		return strconv.FormatUint(kilobytes, 10) + "K"
	}
}
