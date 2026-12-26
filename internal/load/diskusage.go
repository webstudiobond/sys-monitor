package load

import (
	"fmt"
	"math"
	"strconv"

	"github.com/webstudiobond/sys-monitor/internal/config"
)

const (
	bytesPerGB  = 1 << 30
	inodeUnit   = 1000
	inodeTenths = 10
)

var inodeSuffixes = [...]string{"K", "M", "G", "T", "P", "E"}

type statfsCounts struct {
	blockSize int64
	blocks    uint64
	free      uint64
	avail     uint64
	files     uint64
	ffree     uint64
}

type diskUsage struct {
	path          string
	freeGB        float64
	totalGB       float64
	inodesFree    uint64
	inodesTotal   uint64
	usedPct       int
	inodesUsedPct int
	known         bool
	inodesKnown   bool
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
	blockSize := max(stats.blockSize, 0)
	usage := diskUsage{
		path:    path,
		freeGB:  float64(stats.avail) * float64(blockSize) / bytesPerGB,
		totalGB: float64(stats.blocks) * float64(blockSize) / bytesPerGB,
		known:   true,
		usedPct: usagePercentage(float64(used), float64(used)+float64(stats.avail)),
	}
	usage.inodesUsedPct, usage.inodesKnown = inodeUsage(stats)
	if usage.inodesKnown {
		usage.inodesFree, usage.inodesTotal = stats.ffree, stats.files
	}
	return usage
}

func usagePercentage(used, total float64) int {
	if total <= 0 {
		return 0
	}
	return min(100, int(math.Ceil(used/total*100)))
}

func inodeUsage(stats statfsCounts) (int, bool) {
	if stats.files == 0 {
		return 0, false
	}
	return usagePercentage(float64(counterDelta(stats.ffree, stats.files)), float64(stats.files)), true
}

func formatInodeCount(count uint64) string {
	if count < inodeUnit {
		return strconv.FormatUint(count, 10)
	}
	tenthsDivisor := uint64(inodeUnit / inodeTenths)
	tenths, suffix := uint64(0), inodeSuffixes[len(inodeSuffixes)-1]
	for _, candidate := range inodeSuffixes {
		tenths = divideRounded(count, tenthsDivisor)
		if tenths < inodeUnit*inodeTenths {
			suffix = candidate
			break
		}
		tenthsDivisor *= inodeUnit
	}
	return strconv.FormatUint(tenths/inodeTenths, 10) + "." + strconv.FormatUint(tenths%inodeTenths, 10) + suffix
}

func divideRounded(value, divisor uint64) uint64 {
	quotient, remainder := value/divisor, value%divisor
	if remainder >= divisor/2 {
		quotient++
	}
	return quotient
}

// MountsWithoutInodes lists the configured mounts whose filesystem reports no inode count, which
// leaves their inode threshold without effect.
func MountsWithoutInodes(mounts []config.DiskMountConfig) []string {
	affected := make([]string, 0, len(mounts))
	for _, mount := range mounts {
		if mount.InodeThresholdPct <= 0 {
			continue
		}
		usage, err := measureDisk(mount.Path)
		if err != nil || usage.inodesKnown {
			continue
		}
		affected = append(affected, mount.Path)
	}
	return affected
}
