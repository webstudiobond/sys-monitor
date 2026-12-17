package load

import (
	"errors"
	"strings"
)

var errNoMemTotal = errors.New("meminfo does not report MemTotal")

type memoryStats struct {
	swapPct     float64
	swapTotalGB float64
	swapUsedGB  float64
	totalGB     float64
	usedGB      float64
	usedPct     float64
	totalKB     uint64
}

func readMemory(proc *procfs) (memoryStats, error) {
	data, err := proc.readFile("meminfo")
	if err != nil {
		return memoryStats{}, err
	}
	return parseMemoryInfo(data)
}

func parseMemoryInfo(data []byte) (memoryStats, error) {
	values := make(map[string]uint64)
	for line := range strings.SplitSeq(string(data), "\n") {
		key, raw, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		if value, ok := parseKilobytes(raw); ok {
			values[key] = value
		}
	}

	total := values["MemTotal"]
	if total == 0 {
		return memoryStats{}, errNoMemTotal
	}
	usedKB := memoryUsedKB(values, total)
	swapTotal := values["SwapTotal"]
	swapUsedKB := counterDelta(values["SwapFree"], swapTotal)
	stats := memoryStats{
		swapTotalGB: gigabytes(swapTotal),
		swapUsedGB:  gigabytes(swapUsedKB),
		totalGB:     gigabytes(total),
		usedGB:      gigabytes(usedKB),
		usedPct:     percentage(usedKB, total),
		totalKB:     total,
	}
	if swapTotal > 0 {
		stats.swapPct = percentage(swapUsedKB, swapTotal)
	}
	return stats, nil
}

func memoryUsedKB(values map[string]uint64, total uint64) uint64 {
	if available, ok := values["MemAvailable"]; ok {
		return counterDelta(available, total)
	}
	cached := counterDelta(values["Shmem"], values["Cached"])
	reclaimable := values["MemFree"] + values["Buffers"] + cached + values["SReclaimable"]
	return counterDelta(reclaimable, total)
}

func gigabytes(kilobytes uint64) float64 {
	return float64(kilobytes) / 1024 / 1024
}

func percentage(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}
