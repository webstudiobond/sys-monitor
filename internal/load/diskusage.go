package load

import (
	"fmt"
	"math"
)

const bytesPerGB = 1 << 30

type statfsCounts struct {
	blockSize int64
	blocks    uint64
	free      uint64
	avail     uint64
}

type diskUsage struct {
	path    string
	freeGB  float64
	totalGB float64
	usedPct int
	known   bool
}

var readPathStatfs = statfsPath

func measureDisk(path string) (diskUsage, error) {
	if path == "" {
		path = "/"
	}
	stats, err := readPathStatfs(path)
	if err != nil {
		return diskUsage{path: path}, fmt.Errorf("measure filesystem %q: %w", path, err)
	}
	return usageFromStatfs(path, stats), nil
}

func usageFromStatfs(path string, stats statfsCounts) diskUsage {
	used := counterDelta(stats.free, stats.blocks)
	usedPct := 0
	if total := used + stats.avail; total > 0 {
		usedPct = int(math.Ceil(float64(used) / float64(total) * 100))
	}
	blockSize := max(stats.blockSize, 0)
	return diskUsage{
		path:    path,
		freeGB:  float64(stats.avail) * float64(blockSize) / bytesPerGB,
		totalGB: float64(stats.blocks) * float64(blockSize) / bytesPerGB,
		known:   true,
		usedPct: usedPct,
	}
}
