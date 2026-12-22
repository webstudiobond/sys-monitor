package reboot

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	bootDirectory       = "/boot"
	runDirectory        = "/run"
	vmlinuzPrefix       = "vmlinuz-"
	rebootMarkerFile    = "reboot-required"
	rebootPackagesFile  = "reboot-required.pkgs"
	maxBootEntries      = 256
	maxPackagesBytes    = 4096
	maxListedPackages   = 16
	maxPackageNameBytes = 128
	maxKernelNameBytes  = 128
)

type pendingStatus struct {
	bootID          string
	runningKernel   string
	installedKernel string
	packages        []string
	extraPackages   int
	marker          bool
}

func (s *pendingStatus) required() bool {
	return s.marker || s.installedKernel != ""
}

func defaultPendingStatus() (pendingStatus, error) {
	return readPendingStatus(procDirectory, bootDirectory, runDirectory)
}

func readPendingStatus(procDir, bootDir, runDir string) (pendingStatus, error) {
	bootID, running, err := readProcKernel(procDir)
	if err != nil {
		return pendingStatus{}, err
	}
	installed, err := findNewerKernel(bootDir, running)
	if err != nil {
		return pendingStatus{}, err
	}
	marker, packages, extra, err := readRebootMarker(runDir)
	if err != nil {
		return pendingStatus{}, err
	}
	return pendingStatus{
		bootID:          bootID,
		runningKernel:   printable.Clip(running, maxKernelNameBytes),
		installedKernel: printable.Clip(installed, maxKernelNameBytes),
		packages:        packages,
		extraPackages:   extra,
		marker:          marker,
	}, nil
}

func readProcKernel(procDir string) (bootID, release string, err error) {
	root, err := os.OpenRoot(procDir)
	if err != nil {
		return "", "", fmt.Errorf("open proc filesystem %s: %w", procDir, err)
	}
	release, err = readOSRelease(root)
	if err == nil {
		if id, idErr := readProcValue(root, bootIDFile); idErr == nil && bootIDPattern.MatchString(id) {
			bootID = id
		}
	}
	if closeErr := closeRoot(root); closeErr != nil && err == nil {
		err = fmt.Errorf("close proc filesystem: %w", closeErr)
	}
	if err == nil && release == "" {
		err = fmt.Errorf("%s is empty", osReleaseFile)
	}
	return bootID, release, err
}

func defaultOpenBootDirectory(root *os.Root) (fs.ReadDirFile, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open boot directory entries: %w", err)
	}
	return dir, nil
}

var openBootDirectory = defaultOpenBootDirectory

func findNewerKernel(bootDir, running string) (string, error) {
	root, err := os.OpenRoot(bootDir)
	if err != nil {
		return "", fmt.Errorf("open boot directory %s: %w", bootDir, err)
	}
	dir, err := openBootDirectory(root)
	if err != nil {
		return "", errors.Join(err, closeRoot(root))
	}
	entries, readErr := dir.ReadDir(maxBootEntries)
	closeDirErr := dir.Close()
	closeErr := closeRoot(root)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return "", fmt.Errorf("read boot directory %s: %w", bootDir, readErr)
	}
	if closeDirErr != nil {
		return "", fmt.Errorf("close boot directory entries: %w", closeDirErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close boot directory: %w", closeErr)
	}

	bestVersion, runFlavor := splitKernelRelease(running)
	bestRelease := ""
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		candidate, ok := strings.CutPrefix(entry.Name(), vmlinuzPrefix)
		if !ok || candidate == "" {
			continue
		}
		candVersion, candFlavor := splitKernelRelease(candidate)
		if candFlavor != runFlavor {
			continue
		}
		if compareDebianVersion(candVersion, bestVersion) > 0 {
			bestVersion = candVersion
			bestRelease = candidate
		}
	}
	return bestRelease, nil
}

func readRebootMarker(runDir string) (marker bool, packages []string, extra int, err error) {
	root, err := os.OpenRoot(runDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil, 0, nil
		}
		return false, nil, 0, fmt.Errorf("open runtime directory %s: %w", runDir, err)
	}
	marker, packages, extra, err = inspectMarker(root)
	if closeErr := closeRoot(root); closeErr != nil && err == nil {
		err = fmt.Errorf("close runtime directory: %w", closeErr)
	}
	return marker, packages, extra, err
}

func inspectMarker(root *os.Root) (marker bool, packages []string, extra int, err error) {
	info, err := root.Lstat(rebootMarkerFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil, 0, nil
		}
		return false, nil, 0, fmt.Errorf("stat %s: %w", rebootMarkerFile, err)
	}
	if !info.Mode().IsRegular() {
		return false, nil, 0, nil
	}
	packages, extra, err = readMarkerPackages(root)
	return true, packages, extra, err
}

func readMarkerPackages(root *os.Root) (packages []string, extra int, err error) {
	info, err := root.Lstat(rebootPackagesFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("stat %s: %w", rebootPackagesFile, err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, nil
	}
	file, err := root.Open(rebootPackagesFile)
	if err != nil {
		return nil, 0, fmt.Errorf("open %s: %w", rebootPackagesFile, err)
	}
	raw, err := readBounded(file, rebootPackagesFile, maxPackagesBytes)
	if err != nil {
		return nil, 0, err
	}
	packages, extra = normalizePackages(raw)
	return packages, extra, nil
}

func normalizePackages(raw string) (packages []string, extra int) {
	lines := strings.Split(raw, "\n")
	names := make([]string, 0, len(lines))
	for _, line := range lines {
		cleaned := strings.TrimSpace(line)
		if cleaned == "" {
			continue
		}
		names = append(names, printable.Clip(cleaned, maxPackageNameBytes))
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > maxListedPackages {
		return names[:maxListedPackages], len(names) - maxListedPackages
	}
	return names, 0
}

func splitKernelRelease(release string) (version, flavor string) {
	parts := strings.Split(release, "-")
	split := len(parts)
	for i := 1; i < len(parts); i++ {
		if parts[i] == "" || !isDigit(parts[i][0]) {
			split = i
			break
		}
	}
	version = strings.Join(parts[:split], "-")
	if split < len(parts) {
		flavor = strings.Join(parts[split:], "-")
	}
	return version, flavor
}

func compareKernelReleases(a, b string) int {
	verA, _ := splitKernelRelease(a)
	verB, _ := splitKernelRelease(b)
	return compareDebianVersion(verA, verB)
}

func compareDebianVersion(a, b string) int {
	for a != "" || b != "" {
		ai, bi := 0, 0
		for ai < len(a) && !isDigit(a[ai]) {
			ai++
		}
		for bi < len(b) && !isDigit(b[bi]) {
			bi++
		}
		if diff := compareNonDigit(a[:ai], b[:bi]); diff != 0 {
			return diff
		}
		a, b = a[ai:], b[bi:]

		ai, bi = 0, 0
		for ai < len(a) && isDigit(a[ai]) {
			ai++
		}
		for bi < len(b) && isDigit(b[bi]) {
			bi++
		}
		if diff := compareNumeric(a[:ai], b[:bi]); diff != 0 {
			return diff
		}
		a, b = a[ai:], b[bi:]
	}
	return 0
}

func compareNonDigit(a, b string) int {
	limit := max(len(a), len(b))
	for i := range limit {
		var oa, ob int
		if i < len(a) {
			oa = orderChar(a[i])
		}
		if i < len(b) {
			ob = orderChar(b[i])
		}
		if diff := cmp.Compare(oa, ob); diff != 0 {
			return diff
		}
	}
	return 0
}

func compareNumeric(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if diff := cmp.Compare(len(a), len(b)); diff != 0 {
		return diff
	}
	return strings.Compare(a, b)
}

func orderChar(ch byte) int {
	switch {
	case ch == '~':
		return -1
	case (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z'):
		return int(ch)
	default:
		return int(ch) + 256
	}
}

func isDigit(ch byte) bool {
	return ch >= '0' && ch <= '9'
}
