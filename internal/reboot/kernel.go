package reboot

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	bootDirectory       = "/boot"
	runDirectory        = "/run"
	vmlinuzPrefix       = "vmlinuz-"
	rebootMarkerFile    = "reboot-required"
	rebootPackagesFile  = "reboot-required.pkgs"
	bootReadBatch       = 128
	maxBootEntries      = 1024
	maxPackagesBytes    = 4096
	maxListedPackages   = 16
	maxPackageNameBytes = 128
	maxKernelNameBytes  = 128
)

var (
	openBootDirectory = defaultOpenBootDirectory
	rootOpenFile      = (*os.Root).OpenFile
	fileStat          = (*os.File).Stat
	fileClose         = (*os.File).Close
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

func findNewerKernel(bootDir, running string) (string, error) {
	root, err := os.OpenRoot(bootDir)
	if err != nil {
		return "", fmt.Errorf("open boot directory %s: %w", bootDir, err)
	}
	dir, err := openBootDirectory(root)
	if err != nil {
		return "", errors.Join(err, closeRoot(root))
	}

	bestVersion, runFlavor := splitKernelRelease(running)
	bestRelease, readErr := scanBootDirectory(dir, bootDir, bestVersion, runFlavor)
	closeDirErr := dir.Close()
	closeErr := closeRoot(root)
	if readErr != nil {
		return "", readErr
	}
	if closeDirErr != nil {
		return "", fmt.Errorf("close boot directory entries: %w", closeDirErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close boot directory: %w", closeErr)
	}
	return bestRelease, nil
}

func scanBootDirectory(dir fs.ReadDirFile, bootDir, bestVersion, runFlavor string) (string, error) {
	bestRelease := ""
	seen := 0
	for seen < maxBootEntries {
		batch, readErr := dir.ReadDir(min(bootReadBatch, maxBootEntries-seen))
		seen += len(batch)
		for _, entry := range batch {
			if version, release, ok := newerKernelCandidate(entry, bestVersion, runFlavor); ok {
				bestVersion = version
				bestRelease = release
			}
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", fmt.Errorf("read boot directory %s: %w", bootDir, readErr)
		}
		if errors.Is(readErr, io.EOF) || len(batch) == 0 {
			return bestRelease, nil
		}
	}

	extra, extraErr := dir.ReadDir(1)
	if len(extra) > 0 {
		slog.Warn("boot directory listing truncated at entry limit", "dir", bootDir, "limit", maxBootEntries)
		return bestRelease, nil
	}
	if extraErr != nil && !errors.Is(extraErr, io.EOF) {
		return "", fmt.Errorf("read boot directory %s: %w", bootDir, extraErr)
	}
	return bestRelease, nil
}

func newerKernelCandidate(entry fs.DirEntry, bestVersion, runFlavor string) (version, release string, ok bool) {
	if !entry.Type().IsRegular() {
		return "", "", false
	}
	candidate, hasPrefix := strings.CutPrefix(entry.Name(), vmlinuzPrefix)
	if !hasPrefix || candidate == "" || hasIgnoredKernelSuffix(candidate) {
		return "", "", false
	}
	candVersion, candFlavor := splitKernelRelease(candidate)
	if candFlavor != runFlavor || compareDebianVersion(candVersion, bestVersion) <= 0 {
		return "", "", false
	}
	return candVersion, candidate, true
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
	file, err := rootOpenFile(root, rebootPackagesFile, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, fmt.Errorf("open %s: %w", rebootPackagesFile, err)
	}
	if verifyErr := verifyMarkerFile(file, info); verifyErr != nil {
		return nil, 0, closeMarkerFile(file, verifyErr)
	}
	raw, err := readBounded(file, rebootPackagesFile, maxPackagesBytes)
	if err != nil {
		return nil, 0, err
	}
	packages, extra = normalizePackages(raw)
	return packages, extra, nil
}

func verifyMarkerFile(file *os.File, expected fs.FileInfo) error {
	opened, err := fileStat(file)
	if err != nil {
		return fmt.Errorf("stat %s: %w", rebootPackagesFile, err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(expected, opened) {
		return errors.New("reboot packages file changed during read")
	}
	return nil
}

func closeMarkerFile(file *os.File, err error) error {
	if closeErr := fileClose(file); closeErr != nil {
		return errors.Join(err, fmt.Errorf("close %s: %w", rebootPackagesFile, closeErr))
	}
	return err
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
