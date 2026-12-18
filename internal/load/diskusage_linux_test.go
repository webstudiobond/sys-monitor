//go:build linux

package load

import (
	"syscall"
	"testing"
)

func TestCountsFromStatfs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		raw    syscall.Statfs_t
		counts statfsCounts
	}{
		{
			name:   "fragment size is preferred",
			raw:    syscall.Statfs_t{Frsize: 4096, Bsize: 4096, Blocks: 100, Bfree: 60, Bavail: 50, Files: 1000, Ffree: 400},
			counts: statfsCounts{blockSize: 4096, blocks: 100, free: 60, avail: 50, files: 1000, ffree: 400},
		},
		{
			name:   "missing fragment size falls back to the block size",
			raw:    syscall.Statfs_t{Frsize: 0, Bsize: 512, Blocks: 100, Bfree: 60, Bavail: 50},
			counts: statfsCounts{blockSize: 512, blocks: 100, free: 60, avail: 50},
		},
		{
			name:   "negative fragment size falls back to the block size",
			raw:    syscall.Statfs_t{Frsize: -1, Bsize: 1024, Blocks: 100, Bfree: 60, Bavail: 50},
			counts: statfsCounts{blockSize: 1024, blocks: 100, free: 60, avail: 50},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := countsFromStatfs(&tc.raw); got != tc.counts {
				t.Fatalf("expected %+v, got %+v", tc.counts, got)
			}
		})
	}
}
