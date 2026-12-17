//go:build !linux

package load

import "errors"

var errDiskUsageUnsupported = errors.New("filesystem usage is unavailable on this platform")

func statfsPath(string) (statfsCounts, error) {
	return statfsCounts{}, errDiskUsageUnsupported
}
