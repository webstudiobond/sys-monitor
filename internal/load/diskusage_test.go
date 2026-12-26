package load

import (
	"errors"
	"slices"
	"testing"

	"github.com/webstudiobond/sys-monitor/internal/config"
)

func TestMeasureDiskReportsMeasuredFilesystem(t *testing.T) {
	useStatfsStub(t, statfsStub{
		byPath: map[string]statfsStub{
			"/":         {counts: statfsCounts{blockSize: 4096, blocks: 1000000, free: 500000, avail: 300000}},
			"/var/data": {counts: statfsCounts{blockSize: 4096, blocks: 2000000, free: 1000000, avail: 1000000}},
		},
	})

	root, err := measureDisk("/")
	if err != nil || !root.known || root.path != "/" || fixed(root.freeGB, 2) != "1.14" || fixed(root.totalGB, 2) != "3.81" || root.usedPct != 63 {
		t.Fatalf("expected measured root filesystem, got %+v, %v", root, err)
	}
	data, err := measureDisk("/var/data")
	if err != nil || !data.known || data.path != "/var/data" || fixed(data.freeGB, 2) != "3.81" || data.usedPct != 50 {
		t.Fatalf("expected measured /var/data filesystem, got %+v, %v", data, err)
	}
}

func TestMeasureDiskReportsInodeUsage(t *testing.T) {
	tests := []struct {
		name   string
		want   diskUsage
		counts statfsCounts
	}{
		{
			name:   "inode count reported",
			counts: statfsCounts{blockSize: 4096, blocks: 2621440, free: 1310720, avail: 1310720, files: 2000000, ffree: 140000},
			want:   diskUsage{inodesFree: 140000, inodesTotal: 2000000, inodesUsedPct: 93, known: true, inodesKnown: true},
		},
		{
			name:   "inode count missing",
			counts: statfsCounts{blockSize: 4096, blocks: 2621440, free: 1310720, avail: 1310720, ffree: 10},
			want:   diskUsage{known: true},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			useStatfsStub(t, statfsStub{counts: tc.counts})

			got, err := measureDisk("/")
			want := tc.want
			want.path, want.freeGB, want.totalGB, want.usedPct = "/", 5, 10, 50
			if err != nil || got != want {
				t.Fatalf("expected %+v, got %+v, %v", want, got, err)
			}
		})
	}
}

func TestMeasureDiskSurfacesMeasurementFailure(t *testing.T) {
	cause := errors.New("the disk is gone")
	useStatfsStub(t, statfsStub{err: cause})

	got, err := measureDisk("/opt/app")
	if err == nil || err.Error() != `measure filesystem "/opt/app": the disk is gone` || !errors.Is(err, cause) || got.known || got.path != "/opt/app" {
		t.Fatalf("expected the failure to surface without usage, got %+v, %v", got, err)
	}
}

func TestMeasureDiskDefaultsToRootFilesystem(t *testing.T) {
	useStatfsStub(t, statfsStub{
		byPath: map[string]statfsStub{
			"/": {counts: statfsCounts{blockSize: 4096, blocks: 786432, free: 393216, avail: 262144}},
		},
	})

	got, err := measureDisk("")
	if err != nil || !got.known || got.path != "/" || fixed(got.freeGB, 2) != "1.00" || fixed(got.totalGB, 2) != "3.00" || got.usedPct != 60 {
		t.Fatalf("expected the root filesystem to be measured, got %+v, %v", got, err)
	}
}

func TestUsageFromStatfs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		free        string
		stats       statfsCounts
		usedPct     int
		inodesPct   int
		inodesKnown bool
	}{
		{name: "half full", stats: statfsCounts{blockSize: 4096, blocks: 2621440, free: 1048576, avail: 1048576}, free: "4.00", usedPct: 60},
		{name: "rounded up like df", stats: statfsCounts{blockSize: 4096, blocks: 2621440, free: 2621439, avail: 2621439}, free: "10.00", usedPct: 1},
		{name: "root reserved blocks stay unused", stats: statfsCounts{blockSize: 4096, blocks: 2621440, free: 1310720, avail: 1048576}, free: "4.00", usedPct: 56},
		{name: "free above the block count", stats: statfsCounts{blockSize: 4096, blocks: 10, free: 15, avail: 786432}, free: "3.00", usedPct: 0},
		{name: "negative block size", stats: statfsCounts{blockSize: -4096, blocks: 100, free: 40, avail: 40}, free: "0.00", usedPct: 60},
		{name: "empty filesystem", stats: statfsCounts{}, free: "0.00", usedPct: 0},
		{name: "overflowing counters stay accurate", stats: statfsCounts{blocks: 1 << 63, free: 0, avail: 1 << 63, blockSize: 1}, free: "8589934592.00", usedPct: 50},
		{
			name:        "inode usage rounds up",
			stats:       statfsCounts{blockSize: 4096, blocks: 2621440, free: 1310720, avail: 1310720, files: 2000000, ffree: 186000},
			free:        "5.00",
			usedPct:     50,
			inodesPct:   91,
			inodesKnown: true,
		},
		{
			name:        "exhausted inodes stay at hundred percent",
			stats:       statfsCounts{blockSize: 4096, blocks: 3145728, free: 1572864, avail: 1572864, files: 1000, ffree: 0},
			free:        "6.00",
			usedPct:     50,
			inodesPct:   100,
			inodesKnown: true,
		},
		{
			name:        "free inodes above the total count as unused",
			stats:       statfsCounts{blockSize: 4096, blocks: 3670016, free: 1835008, avail: 1835008, files: 1000, ffree: 1500},
			free:        "7.00",
			usedPct:     50,
			inodesKnown: true,
		},
		{name: "filesystem without inode count", stats: statfsCounts{blockSize: 4096, blocks: 4194304, free: 2097152, avail: 2097152, ffree: 10}, free: "8.00", usedPct: 50},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := usageFromStatfs("/", tc.stats)
			if !got.known || fixed(got.freeGB, 2) != tc.free || got.usedPct != tc.usedPct {
				t.Fatalf("expected %s GB free, %d%% used, got %+v", tc.free, tc.usedPct, got)
			}
			if got.inodesKnown != tc.inodesKnown || got.inodesUsedPct != tc.inodesPct {
				t.Fatalf("expected inode usage known=%v at %d%%, got %+v", tc.inodesKnown, tc.inodesPct, got)
			}
		})
	}
}

func TestFormatInodeCount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want  string
		count uint64
	}{
		{want: "0", count: 0},
		{want: "640", count: 640},
		{want: "999", count: 999},
		{want: "1.0K", count: 1000},
		{want: "140.0K", count: 140000},
		{want: "999.9K", count: 999949},
		{want: "1.0M", count: 999950},
		{want: "2.0M", count: 2000000},
		{want: "999.9M", count: 999949999},
		{want: "1.0G", count: 999950000},
		{want: "999.9G", count: 999949999999},
		{want: "1.0T", count: 999950000000},
		{want: "999.9T", count: 999949999999999},
		{want: "1.0P", count: 999950000000000},
		{want: "999.9P", count: 999949999999999999},
		{want: "1.0E", count: 999950000000000000},
		{want: "18.4E", count: 18446744073709551615},
	}

	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			if got := formatInodeCount(tc.count); got != tc.want {
				t.Fatalf("expected %d to render as %q, got %q", tc.count, tc.want, got)
			}
		})
	}
}

func TestMountsWithoutInodes(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		path   string
		counts statfsCounts
		want   bool
	}{
		{name: "inode count reported", path: "/", counts: statfsCounts{files: 2000000, ffree: 100000}},
		{name: "inode count missing", path: "/boot/efi", want: true},
		{name: "only free inodes reported", path: "/srv/fuse", counts: statfsCounts{ffree: 10}, want: true},
		{name: "unmeasurable mount", path: "/srv/gone", err: errors.New("statfs is unavailable")},
	}

	mounts := make([]config.DiskMountConfig, 0, len(tests))
	stub := statfsStub{byPath: make(map[string]statfsStub, len(tests))}
	want := make([]string, 0, len(tests))
	for _, tc := range tests {
		mounts = append(mounts, config.DiskMountConfig{Path: tc.path, InodeThresholdPct: 90})
		stub.byPath[tc.path] = statfsStub{counts: tc.counts, err: tc.err}
		if tc.want {
			want = append(want, tc.path)
		}
	}
	useStatfsStub(t, stub)

	if got := MountsWithoutInodes(mounts); !slices.Equal(got, want) {
		t.Fatalf("expected %v to lack inode counts, got %v", want, got)
	}
}

func TestMountsWithoutInodesIgnoresMountsLackingAnInodeThreshold(t *testing.T) {
	useStatfsStub(t, statfsStub{err: errors.New("statfs must not be called")})

	mounts := []config.DiskMountConfig{{Path: "/"}, {Path: "/var", ThresholdPct: 80}}
	if got := MountsWithoutInodes(mounts); len(got) != 0 {
		t.Fatalf("expected mounts without an inode threshold to stay unchecked, got %v", got)
	}
}
