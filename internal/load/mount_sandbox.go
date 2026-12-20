package load

import (
	"fmt"
	"slices"
	"strings"
)

const inaccessibleRoot = "/systemd/inaccessible/"

var maskedMountPrefixes = []string{"/home", "/root", "/run/user", "/tmp", "/var/tmp"}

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
		entry, ok := mounts[target]
		if !ok {
			return fmt.Errorf("disk mount %q is not an active mountpoint", target)
		}
		if isPlaceholder(entry) {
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
		if entry, ok := mounts[target]; ok && isPlaceholder(entry) {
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

func isPlaceholder(entry mountEntry) bool {
	return strings.HasPrefix(entry.root, inaccessibleRoot)
}

func underPath(target, prefix string) bool {
	return target == prefix || strings.HasPrefix(target, prefix+"/")
}
