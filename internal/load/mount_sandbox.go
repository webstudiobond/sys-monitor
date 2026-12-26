package load

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

const (
	inaccessibleRoot = "/systemd/inaccessible/"
	privateTmpMarker = "/systemd-private-"
	privateTmpSuffix = "/tmp"
)

var (
	inaccessiblePrefixes = []string{"/home", "/root", "/run/user"}
	privateTmpPaths      = []string{"/tmp", "/var/tmp"}
	maskedMountPrefixes  = slices.Concat(inaccessiblePrefixes, privateTmpPaths)
)

// ValidateMountPoints verifies on Linux that each configured path corresponds to an active host
// mountpoint that the systemd sandbox of the daemon leaves visible.
func ValidateMountPoints(paths []string) error {
	if !isLinux() {
		return nil
	}
	mounts, err := readMountInfo()
	if err != nil {
		return err
	}
	return validateMountPoints(paths, mounts)
}

func validateMountPoints(paths []string, mounts map[string]mountEntry) error {
	for _, target := range paths {
		if _, ok := mounts[target]; !ok {
			return fmt.Errorf("disk mount %q is not an active mountpoint", target)
		}
		if hiddenBySandbox(target, mounts) {
			return fmt.Errorf("disk mount %q is hidden by the systemd sandbox: the daemon would inspect a placeholder instead of the filesystem; add a drop-in that exposes the path", target)
		}
	}
	return nil
}

// HiddenMountPoints lists the configured paths behind which the daemon sees a systemd placeholder
// instead of the real filesystem, because the unit hides them and no drop-in exposes them.
func HiddenMountPoints(paths []string) ([]string, error) {
	if !isLinux() {
		return nil, nil
	}
	mounts, err := readMountInfo()
	if err != nil {
		return nil, err
	}

	hidden := make([]string, 0, len(paths))
	for _, target := range paths {
		if hiddenBySandbox(target, mounts) {
			hidden = append(hidden, target)
		}
	}
	return hidden, nil
}

// MaskedMountPaths lists the configured paths under the prefixes that the systemd unit hides by
// default; such a path is only visible to the daemon through a drop-in.
func MaskedMountPaths(paths []string) []string {
	masked := make([]string, 0, len(paths))
	for _, target := range paths {
		if slices.ContainsFunc(maskedMountPrefixes, func(prefix string) bool {
			return underPath(target, prefix)
		}) {
			masked = append(masked, target)
		}
	}
	return masked
}

func hiddenBySandbox(target string, mounts map[string]mountEntry) bool {
	for current := path.Clean(target); ; current = path.Dir(current) {
		if entry, ok := mounts[current]; ok && isPlaceholder(current, entry) {
			return true
		}
		if current == "/" || current == "." {
			return false
		}
	}
}

func isPlaceholder(point string, entry mountEntry) bool {
	if strings.HasPrefix(entry.root, inaccessibleRoot) {
		return true
	}
	return slices.Contains(privateTmpPaths, point) &&
		strings.Contains(entry.root, privateTmpMarker) &&
		strings.HasSuffix(entry.root, privateTmpSuffix)
}

func underPath(target, prefix string) bool {
	return target == prefix || strings.HasPrefix(target, prefix+"/")
}
