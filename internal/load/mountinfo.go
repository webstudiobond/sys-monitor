package load

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
)

const (
	mountInfoName      = "mountinfo"
	mountInfoRootIdx   = 3
	mountInfoFieldIdx  = 4
	mountInfoSeparator = " - "
	maxMountInfoSize   = 1 << 20
)

var mountInfoDir = "/proc/self"

func defaultIsLinux() bool {
	return runtime.GOOS == "linux"
}

var isLinux = defaultIsLinux

type mountEntry struct {
	root         string
	fsType       string
	source       string
	superOptions string
}

func (e mountEntry) readOnly() bool {
	return slices.Contains(strings.Split(e.superOptions, ","), "ro")
}

func readMountInfo() (map[string]mountEntry, error) {
	root, err := os.OpenRoot(mountInfoDir)
	if err != nil {
		return nil, fmt.Errorf("open mountinfo directory: %w", err)
	}

	file, openErr := root.Open(mountInfoName)
	if openErr != nil {
		return nil, errors.Join(fmt.Errorf("open mountinfo: %w", openErr), closeMountInfoRoot(root))
	}

	data, readErr := readBoundedMountInfo(file)
	if err := errors.Join(readErr, closeMountInfoRoot(root)); err != nil {
		return nil, err
	}
	return parseMountInfo(data), nil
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

func parseMountInfo(data []byte) map[string]mountEntry {
	mounts := make(map[string]mountEntry)
	for line := range strings.SplitSeq(string(data), "\n") {
		point, entry, ok := parseMountEntry(line)
		if !ok {
			continue
		}
		mounts[point] = entry
	}
	return mounts
}

func parseMountEntry(line string) (string, mountEntry, bool) {
	line = strings.TrimRight(line, "\r\n")
	head, tail, ok := strings.Cut(line, mountInfoSeparator)
	if !ok {
		return "", mountEntry{}, false
	}
	fields := strings.Fields(head)
	if len(fields) <= mountInfoFieldIdx {
		return "", mountEntry{}, false
	}
	parts := strings.SplitN(tail, " ", 3)
	if len(parts) != 3 {
		return "", mountEntry{}, false
	}
	superOptions := strings.TrimRight(parts[2], " \t")
	if parts[0] == "" || superOptions == "" {
		return "", mountEntry{}, false
	}
	entry := mountEntry{
		root:         unescapeMountField(fields[mountInfoRootIdx]),
		fsType:       unescapeMountField(parts[0]),
		source:       unescapeMountField(parts[1]),
		superOptions: unescapeMountField(superOptions),
	}
	return unescapeMountField(fields[mountInfoFieldIdx]), entry, true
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
	var value int
	for i := range 3 {
		ch := digits[i]
		if ch < '0' || ch > '7' {
			return 0, false
		}
		value = value*8 + int(ch-'0')
	}
	if value > 0o377 {
		return 0, false
	}
	return byte(value), true
}
