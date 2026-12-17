//go:build !linux

package load

import (
	"errors"
	"testing"
)

func TestStatfsPathIsUnsupportedOffLinux(t *testing.T) {
	t.Parallel()

	_, err := measureDisk("/")
	if !errors.Is(err, errDiskUsageUnsupported) {
		t.Fatalf("expected the unsupported platform error, got %v", err)
	}
}
