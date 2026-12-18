//go:build linux

package load

import (
	"fmt"
	"syscall"
)

func statfsPath(path string) (statfsCounts, error) {
	var stats syscall.Statfs_t
	if err := syscall.Statfs(path, &stats); err != nil {
		return statfsCounts{}, fmt.Errorf("statfs of %q: %w", path, err)
	}
	return countsFromStatfs(&stats), nil
}

func countsFromStatfs(stats *syscall.Statfs_t) statfsCounts {
	size := stats.Frsize
	if size <= 0 {
		size = stats.Bsize
	}
	return statfsCounts{blocks: stats.Blocks, free: stats.Bfree, avail: stats.Bavail, blockSize: size, files: stats.Files, ffree: stats.Ffree}
}
