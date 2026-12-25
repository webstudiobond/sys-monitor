package load

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	cpuSummaryFields = 8
	cpuIdleField     = 3
	cpuIOWaitField   = 4
	netRxBytesField  = 0
	netTxBytesField  = 8
	diskNameField    = 2
	diskSectorsRead  = 5
	diskSectorsWrote = 9
	diskSectorBytes  = 512
)

var virtualNetPrefixes = []string{
	"docker", "br-", "veth", "virbr", "vmbr", "cni", "flannel", "cali", "cilium",
	"podman", "lxc", "lxd", "incus", "wg", "tailscale", "tun", "tap", "dummy",
	"sit", "gre", "ip6tnl", "ip6gre", "ifb",
}

type cpuTimes struct {
	idle  uint64
	total uint64
}

type diskCounters struct {
	sectorsRead    uint64
	sectorsWritten uint64
}

type netCounters struct {
	rxBytes uint64
	txBytes uint64
}

type procCounts struct {
	blocked int
	running int
}

type counters struct {
	processes map[int]processStat
	cpu       cpuTimes
	disk      diskCounters
	net       netCounters
	procs     procCounts
	cpuCores  int
}

type activity struct {
	cpuPct        float64
	diskReadMBps  float64
	diskWriteMBps float64
	netRxMbps     float64
	netTxMbps     float64
	procs         procCounts
}

func readCounters(proc *procfs) (*counters, error) {
	data, err := proc.readFile("stat")
	if err != nil {
		return nil, err
	}
	cpu, err := parseCPUTimes(data)
	if err != nil {
		return nil, err
	}

	current := &counters{
		cpu:       cpu,
		cpuCores:  parseCPUCores(data),
		procs:     parseProcCounts(data),
		processes: readProcessTimes(proc),
	}
	if diskData, ok := proc.readOptional("diskstats"); ok {
		current.disk = parseDiskCounters(diskData)
	}
	if netData, ok := proc.readOptional("net/dev"); ok {
		current.net = parseNetCounters(netData)
	}
	return current, nil
}

func parseCPUTimes(data []byte) (cpuTimes, error) {
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) <= cpuSummaryFields || fields[0] != "cpu" {
			continue
		}
		var times cpuTimes
		for index, field := range fields[1 : cpuSummaryFields+1] {
			value, ok := parseCounter(field)
			if !ok {
				return cpuTimes{}, errors.New("malformed cpu summary in /proc/stat")
			}
			times.total += value
			if index == cpuIdleField || index == cpuIOWaitField {
				times.idle += value
			}
		}
		return times, nil
	}
	return cpuTimes{}, errors.New("cpu summary line is missing from /proc/stat")
}

func parseCPUCores(data []byte) int {
	cores := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if rest, ok := strings.CutPrefix(fields[0], "cpu"); ok && hasDigitSuffix(rest) {
			cores++
		}
	}
	return max(cores, 1)
}

func parseDiskCounters(data []byte) diskCounters {
	var counters diskCounters
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) <= diskSectorsWrote || !isWholeDisk(fields[diskNameField]) {
			continue
		}
		read, readOK := parseCounter(fields[diskSectorsRead])
		written, writtenOK := parseCounter(fields[diskSectorsWrote])
		if readOK && writtenOK {
			counters.sectorsRead += read
			counters.sectorsWritten += written
		}
	}
	return counters
}

func isWholeDisk(name string) bool {
	for _, prefix := range []string{"xvd", "sd", "vd", "hd"} {
		if suffix, ok := strings.CutPrefix(name, prefix); ok {
			return hasLowerAlphaSuffix(suffix)
		}
	}
	if rest, ok := strings.CutPrefix(name, "nvme"); ok {
		return isNVMeDisk(rest)
	}
	for _, prefix := range []string{"mmcblk", "rbd"} {
		if suffix, ok := strings.CutPrefix(name, prefix); ok {
			return hasDigitSuffix(suffix)
		}
	}
	return false
}

func hasLowerAlphaSuffix(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func hasDigitSuffix(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isNVMeDisk(rest string) bool {
	controller, ns, ok := strings.Cut(rest, "n")
	return ok && hasDigitSuffix(controller) && hasDigitSuffix(ns)
}

func parseNetCounters(data []byte) netCounters {
	var counters netCounters
	for line := range strings.SplitSeq(string(data), "\n") {
		iface, raw, found := strings.Cut(line, ":")
		if !found || isVirtualInterface(iface) {
			continue
		}
		fields := strings.Fields(raw)
		if len(fields) <= netTxBytesField {
			continue
		}
		received, rxOK := parseCounter(fields[netRxBytesField])
		sent, txOK := parseCounter(fields[netTxBytesField])
		if rxOK && txOK {
			counters.rxBytes += received
			counters.txBytes += sent
		}
	}
	return counters
}

func isVirtualInterface(rawName string) bool {
	name := strings.TrimSpace(rawName)
	if name == "" || name == "lo" {
		return true
	}
	for _, prefix := range virtualNetPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func parseProcCounts(data []byte) procCounts {
	var counts procCounts
	for line := range strings.SplitSeq(string(data), "\n") {
		key, raw, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		value, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		switch key {
		case "procs_running":
			counts.running = value
		case "procs_blocked":
			counts.blocked = value
		}
	}
	return counts
}

func activityBetween(before, after *counters, elapsed time.Duration) activity {
	seconds := elapsed.Seconds()
	if seconds < sampleWindow.Seconds()/2 {
		seconds = sampleWindow.Seconds()
	}
	return activity{
		procs:         after.procs,
		cpuPct:        max(0, min(100, cpuPercentage(before.cpu, after.cpu))),
		diskReadMBps:  float64(counterDelta(before.disk.sectorsRead, after.disk.sectorsRead)) * diskSectorBytes / 1024 / 1024 / seconds,
		diskWriteMBps: float64(counterDelta(before.disk.sectorsWritten, after.disk.sectorsWritten)) * diskSectorBytes / 1024 / 1024 / seconds,
		netRxMbps:     float64(counterDelta(before.net.rxBytes, after.net.rxBytes)) * 8 / 1000 / 1000 / seconds,
		netTxMbps:     float64(counterDelta(before.net.txBytes, after.net.txBytes)) * 8 / 1000 / 1000 / seconds,
	}
}

func counterDelta(before, after uint64) uint64 {
	if after < before {
		return 0
	}
	return after - before
}

func cpuPercentage(before, after cpuTimes) float64 {
	total := counterDelta(before.total, after.total)
	if total == 0 {
		return 0
	}
	return (1 - float64(counterDelta(before.idle, after.idle))/float64(total)) * 100
}
