package load

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func placeholderInfoFor(paths ...string) string {
	var out strings.Builder
	out.WriteString("32 24 253:0 / / rw,relatime shared:1 - xfs /dev/mapper/vg0-root rw\n")
	for index, target := range paths {
		fmt.Fprintf(&out, "%d 24 0:30 /systemd/inaccessible/dir %s ro,nosuid,nodev,noexec shared:%d - tmpfs tmpfs ro\n",
			33+index, target, 2+index)
	}
	return out.String()
}

func TestValidateMountPointsAgainstMounts(t *testing.T) {
	t.Parallel()

	mounts := parseMountInfo([]byte(mountInfoFixture))
	if err := validateMountPoints(slices.Sorted(maps.Keys(mounts)), mounts); err != nil {
		t.Fatalf("expected every active mountpoint to validate, got %v", err)
	}

	for _, missing := range []string{"/hom", "/backups"} {
		err := validateMountPoints([]string{"/", missing}, mounts)
		if err == nil || !strings.Contains(err.Error(), "not an active mountpoint") {
			t.Fatalf("expected error for %q, got %v", missing, err)
		}
	}

	hidden := []string{"/home/backup", "/srv/backup"}
	placeholders := parseMountInfo([]byte(placeholderInfoFor(hidden...)))
	err := validateMountPoints(append(slices.Clone(hidden), "/"), placeholders)
	if err == nil || err.Error() != `disk mount "/home/backup" is hidden by the systemd sandbox: the daemon would inspect a placeholder instead of the filesystem; add a drop-in that exposes the path` {
		t.Fatalf("expected the first placeholder to be reported, got %v", err)
	}
	if err := validateMountPoints([]string{"/"}, placeholders); err != nil {
		t.Fatalf("expected the visible root to validate, got %v", err)
	}
}

func TestValidateMountPoints(t *testing.T) {
	previousClose := closeRoot
	t.Cleanup(func() { closeRoot = previousClose })

	useMountInfoDir(t, t.TempDir(), false)
	if err := ValidateMountPoints([]string{"/srv/absent"}); err != nil {
		t.Fatalf("expected no mount validation off Linux, got %v", err)
	}

	useMountInfoDir(t, filepath.Join(t.TempDir(), "missing-dir"), true)
	if err := ValidateMountPoints([]string{"/"}); err == nil || !strings.Contains(err.Error(), "open mountinfo directory") {
		t.Fatalf("expected missing mountinfo directory error, got %v", err)
	}

	useMountInfoDir(t, t.TempDir(), true)
	if err := ValidateMountPoints([]string{"/"}); err == nil || !strings.Contains(err.Error(), "open mountinfo") {
		t.Fatalf("expected missing mountinfo file error, got %v", err)
	}

	useMountInfoDir(t, mountInfoDirWith(t, mountInfoFixture), true)
	if err := ValidateMountPoints([]string{"/", "/mnt/with space"}); err != nil {
		t.Fatalf("expected valid mountpoints to pass, got %v", err)
	}
	if err := ValidateMountPoints([]string{"/", "/missing"}); err == nil || !strings.Contains(err.Error(), "not an active mountpoint") {
		t.Fatalf("expected missing mountpoint error, got %v", err)
	}

	useMountInfoDir(t, mountInfoDirWith(t, placeholderInfoFor("/var/tmp/cache")), true)
	if err := ValidateMountPoints([]string{"/", "/var/tmp/cache"}); err == nil || !strings.Contains(err.Error(), "hidden by the systemd sandbox") {
		t.Fatalf("expected the placeholder to be rejected, got %v", err)
	}

	closeRoot = func(root *os.Root) error {
		return errors.Join(root.Close(), errors.New("simulated mountinfo root close failure"))
	}
	if err := ValidateMountPoints([]string{"/"}); err == nil || !strings.Contains(err.Error(), "close mountinfo root") {
		t.Fatalf("expected root close failure, got %v", err)
	}
}

func TestHiddenMountPointsListsOnlyVisiblePlaceholders(t *testing.T) {
	previousClose := closeRoot
	t.Cleanup(func() { closeRoot = previousClose })

	masked := "/run/user/1000"
	useMountInfoDir(t, t.TempDir(), false)
	if hidden, err := HiddenMountPoints([]string{masked}); err != nil || hidden != nil {
		t.Fatalf("expected no placeholders off Linux, got %q, %v", hidden, err)
	}

	useMountInfoDir(t, filepath.Join(t.TempDir(), "missing-dir"), true)
	if hidden, err := HiddenMountPoints([]string{masked}); err == nil || hidden != nil || !strings.Contains(err.Error(), "open mountinfo directory") {
		t.Fatalf("expected the unreadable mountinfo to surface, got %q, %v", hidden, err)
	}

	placeholders := []string{"/home/restore", "/var/tmp/cache"}
	useMountInfoDir(t, mountInfoDirWith(t, placeholderInfoFor(placeholders...)), true)
	hidden, err := HiddenMountPoints(slices.Concat(placeholders, []string{"/", "/not-mounted"}))
	if err != nil || !slices.Equal(hidden, placeholders) {
		t.Fatalf("expected both placeholders in the order of the configuration, got %q, %v", hidden, err)
	}
	if hidden, err := HiddenMountPoints(nil); err != nil || len(hidden) != 0 {
		t.Fatalf("expected nothing to hide without configured paths, got %q, %v", hidden, err)
	}
}

func TestMaskedMountPathsFollowsTheSandboxPrefixes(t *testing.T) {
	t.Parallel()

	prefixes := []string{"/home", "/root", "/run/user", "/tmp", "/var/tmp"}
	below := []string{"/home/backup", "/root", "/run/user/1000", "/tmp/cache", "/var/tmp/archive"}
	tests := []struct {
		paths []string
		name  string
		want  []string
	}{
		{name: "nothing configured", paths: nil},
		{name: "visible mounts", paths: []string{"/", "/opt", "/srv/backup", "/run"}},
		{name: "the prefix itself", paths: prefixes, want: prefixes},
		{name: "mounts below a masked prefix", paths: append(slices.Clone(below), "/var/lib"), want: below},
		{name: "a path that only shares the prefix", paths: []string{"/homework", "/runner", "/tmpfs", "/var/tmporary"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := MaskedMountPaths(tc.paths); !slices.Equal(got, tc.want) {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestUnderPath(t *testing.T) {
	t.Parallel()

	prefix := "/srv/data"
	tests := []struct {
		target string
		want   bool
	}{
		{target: "/srv/data", want: true},
		{target: "/srv/data/archive", want: true},
		{target: "/srv/database"},
		{target: "/"},
	}

	for _, tc := range tests {
		if got := underPath(tc.target, prefix); got != tc.want {
			t.Fatalf("underPath(%q, %q) = %v, want %v", tc.target, prefix, got, tc.want)
		}
	}
}

func TestHiddenBySandboxDetectsAncestorsAndPrivateTmp(t *testing.T) {
	t.Parallel()

	homeDir := inaccessiblePrefixes[0]
	userDir := inaccessiblePrefixes[2]
	tmpDir := privateTmpPaths[0]
	varTmpDir := privateTmpPaths[1]

	mounts := map[string]mountEntry{
		"/":            {root: "/"},
		userDir:        {root: inaccessibleRoot + "dir"},
		userDir + "/0": {root: "/"},
		homeDir:        {root: inaccessibleRoot + "dir"},
		tmpDir:         {root: "/systemd-private-abc123-sys-monitor.service-xyz789/tmp"},
		varTmpDir:      {root: "/var/tmp/systemd-private-abc123-sys-monitor.service-xyz789/tmp"},
		"/mnt/work":    {root: "/systemd-private-abc123-other.service-xyz789/tmp"},
	}

	tests := []struct {
		target   string
		want     bool
		validate bool
	}{
		{target: "/", want: false},
		{target: ".", want: false},
		{target: userDir, want: true},
		{target: userDir + "/0", want: true, validate: true},
		{target: homeDir + "/data", want: true},
		{target: tmpDir, want: true, validate: true},
		{target: varTmpDir, want: true},
		{target: varTmpDir + "/spool", want: true},
		{target: "/mnt/work", want: false, validate: true},
	}

	for _, tc := range tests {
		if got := hiddenBySandbox(tc.target, mounts); got != tc.want {
			t.Fatalf("hiddenBySandbox(%q) = %v, want %v", tc.target, got, tc.want)
		}
		if !tc.validate {
			continue
		}
		err := validateMountPoints([]string{tc.target}, mounts)
		if tc.want && (err == nil || !strings.Contains(err.Error(), "hidden by the systemd sandbox")) {
			t.Fatalf("validateMountPoints(%q) = %v, want sandbox placeholder error", tc.target, err)
		}
		if !tc.want && err != nil {
			t.Fatalf("validateMountPoints(%q) = %v, want nil", tc.target, err)
		}
	}

	exposed := map[string]mountEntry{
		tmpDir:    {root: "/"},
		varTmpDir: {root: varTmpDir},
	}
	for _, target := range privateTmpPaths {
		if hiddenBySandbox(target, exposed) {
			t.Fatalf("expected exposed %q not to be treated as a PrivateTmp placeholder", target)
		}
	}
}

func TestHiddenMountPointsIncludesOccludedAndUnlistedChildren(t *testing.T) {
	info := strings.Join([]string{
		"32 24 253:0 / / rw,relatime shared:1 - xfs /dev/vdb1 rw",
		"33 24 0:30 /systemd/inaccessible/dir /run/user ro,nosuid,nodev,noexec shared:2 - devtmpfs none ro",
		"34 33 0:31 / /run/user/100 rw,nosuid,nodev shared:3 - devtmpfs none rw",
		"35 24 0:32 /systemd/inaccessible/dir /home ro,nosuid,nodev,noexec shared:4 - devtmpfs none ro",
		"36 24 253:0 /systemd-private-1234-sys-monitor.service-abcd/tmp /tmp rw,relatime shared:5 - xfs /dev/vdb1 rw",
	}, "\n")
	useMountInfoDir(t, mountInfoDirWith(t, info), true)

	want := []string{inaccessiblePrefixes[2] + "/100", inaccessiblePrefixes[0] + "/archive", privateTmpPaths[0]}
	targets := slices.Concat([]string{"/"}, want, []string{"/srv/visible"})
	hidden, err := HiddenMountPoints(targets)
	if err != nil || !slices.Equal(hidden, want) {
		t.Fatalf("HiddenMountPoints() = (%q, %v), want (%q, nil)", hidden, err, want)
	}
}
