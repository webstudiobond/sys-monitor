package reboot

import (
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	procDirectory    = "/proc"
	bootIDFile       = "sys/kernel/random/boot_id"
	osReleaseFile    = "sys/kernel/osrelease"
	uptimeFile       = "uptime"
	procLimit        = 4096
	nanosecondDigits = 9
)

var (
	bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	closeRoot     = (*os.Root).Close
)

type boot struct {
	id        string
	uptime    time.Duration
	hasUptime bool
}

func defaultBoot() (boot, error) {
	return readBoot(procDirectory)
}

func readBoot(proc string) (boot, error) {
	root, err := os.OpenRoot(proc)
	if err != nil {
		return boot{}, fmt.Errorf("open proc filesystem %s: %w", proc, err)
	}
	current, err := readRunning(root)
	if closeErr := closeRoot(root); closeErr != nil && err == nil {
		err = fmt.Errorf("close proc filesystem: %w", closeErr)
	}
	return current, err
}

func readRunning(root *os.Root) (boot, error) {
	id, err := readProcValue(root, bootIDFile)
	if err != nil {
		return boot{}, err
	}
	if !bootIDPattern.MatchString(id) {
		return boot{}, fmt.Errorf("%s holds %q instead of a kernel boot identifier", bootIDFile, id)
	}
	current := boot{id: id}
	if text, err := readProcValue(root, uptimeFile); err == nil {
		current.uptime, current.hasUptime = parseUptime(text)
	}
	return current, nil
}

func readOSRelease(root *os.Root) (string, error) {
	return readProcValue(root, osReleaseFile)
}

func readProcValue(root *os.Root, name string) (string, error) {
	file, err := root.Open(name)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", name, err)
	}
	return readBounded(file, name, procLimit)
}

func readBounded(file io.ReadCloser, name string, limit int64) (string, error) {
	data, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	closeErr := file.Close()
	if readErr != nil {
		return "", fmt.Errorf("read %s: %w", name, readErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close %s: %w", name, closeErr)
	}
	if int64(len(data)) > limit {
		return "", fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return strings.TrimSpace(string(data)), nil
}

func parseUptime(text string) (time.Duration, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return 0, false
	}
	whole, fraction, found := strings.Cut(fields[0], ".")
	seconds, err := strconv.ParseUint(whole, 10, 64)
	if err != nil || seconds > math.MaxInt64/uint64(time.Second) {
		return 0, false
	}
	nanos, ok := fractionNanos(fraction, found)
	if !ok {
		return 0, false
	}
	base := time.Duration(seconds) * time.Second
	if time.Duration(nanos) > time.Duration(math.MaxInt64)-base {
		return 0, false
	}
	return base + time.Duration(nanos), true
}

func fractionNanos(fraction string, found bool) (uint32, bool) {
	if !found {
		return 0, true
	}
	if fraction == "" || len(fraction) > nanosecondDigits {
		return 0, false
	}
	parsed, err := strconv.ParseUint(fraction, 10, 32)
	if err != nil {
		return 0, false
	}
	nanos := uint32(parsed)
	for range nanosecondDigits - len(fraction) {
		nanos *= 10
	}
	return nanos, true
}
