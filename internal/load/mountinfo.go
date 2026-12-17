package load

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

const (
	mountInfoName     = "mountinfo"
	mountInfoFieldIdx = 4
	maxMountInfoSize  = 1 << 20
)

var mountInfoDir = "/proc/self"

func defaultIsLinux() bool {
	return runtime.GOOS == "linux"
}

var isLinux = defaultIsLinux

// ValidateMountPoints verifies on Linux that each configured path corresponds to an active host mountpoint.
func ValidateMountPoints(paths []string) error {
	if !isLinux() {
		return nil
	}
	data, err := readMountInfoFile()
	if err != nil {
		return err
	}
	return validateMountPointsData(paths, data)
}

func readMountInfoFile() ([]byte, error) {
	root, err := os.OpenRoot(mountInfoDir)
	if err != nil {
		return nil, fmt.Errorf("open mountinfo directory: %w", err)
	}

	file, openErr := root.Open(mountInfoName)
	if openErr != nil {
		return nil, errors.Join(fmt.Errorf("open mountinfo: %w", openErr), closeMountInfoRoot(root))
	}

	data, readErr := readBoundedMountInfo(file)
	return data, errors.Join(readErr, closeMountInfoRoot(root))
}

func closeMountInfoRoot(root *os.Root) error {
	if err := closeRoot(root); err != nil {
		return fmt.Errorf("close mountinfo root: %w", err)
	}
	return nil
}

func readBoundedMountInfo(file io.ReadCloser) ([]byte, error) {
	data, readErr := io.ReadAll(io.LimitReader(file, maxMountInfoSize+1))
	closeErr := file.Close()
	if readErr != nil {
		return nil, errors.Join(fmt.Errorf("read mountinfo: %w", readErr), closeErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close mountinfo: %w", closeErr)
	}
	if len(data) > maxMountInfoSize {
		return nil, fmt.Errorf("mountinfo exceeds maximum size of %d bytes", maxMountInfoSize)
	}
	return data, nil
}

func validateMountPointsData(paths []string, data []byte) error {
	mounts := parseMountPoints(data)
	for _, target := range paths {
		if _, ok := mounts[target]; !ok {
			return fmt.Errorf("disk mount %q is not an active mountpoint", target)
		}
	}
	return nil
}

func parseMountPoints(data []byte) map[string]struct{} {
	mounts := make(map[string]struct{})
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) <= mountInfoFieldIdx {
			continue
		}
		mounts[unescapeMountField(fields[mountInfoFieldIdx])] = struct{}{}
	}
	return mounts
}

func unescapeMountField(raw string) string {
	if !strings.ContainsRune(raw, '\\') {
		return raw
	}
	var out strings.Builder
	out.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+3 < len(raw) {
			if value, ok := parseOctalByte(raw[i+1 : i+4]); ok {
				out.WriteByte(value)
				i += 3
				continue
			}
		}
		out.WriteByte(raw[i])
	}
	return out.String()
}

func parseOctalByte(digits string) (byte, bool) {
	var value byte
	for i := range 3 {
		ch := digits[i]
		if ch < '0' || ch > '7' {
			return 0, false
		}
		value = value*8 + (ch - '0')
	}
	return value, true
}
