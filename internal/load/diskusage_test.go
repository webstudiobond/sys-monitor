package load

import (
	"errors"
	"testing"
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
		name    string
		free    string
		stats   statfsCounts
		usedPct int
	}{
		{name: "half full", stats: statfsCounts{blockSize: 4096, blocks: 2621440, free: 1048576, avail: 1048576}, free: "4.00", usedPct: 60},
		{name: "rounded up like df", stats: statfsCounts{blockSize: 4096, blocks: 2621440, free: 2621439, avail: 2621439}, free: "10.00", usedPct: 1},
		{name: "root reserved blocks stay unused", stats: statfsCounts{blockSize: 4096, blocks: 2621440, free: 1310720, avail: 1048576}, free: "4.00", usedPct: 56},
		{name: "free above the block count", stats: statfsCounts{blockSize: 4096, blocks: 10, free: 15, avail: 786432}, free: "3.00", usedPct: 0},
		{name: "negative block size", stats: statfsCounts{blockSize: -4096, blocks: 100, free: 40, avail: 40}, free: "0.00", usedPct: 60},
		{name: "empty filesystem", stats: statfsCounts{}, free: "0.00", usedPct: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := usageFromStatfs("/", tc.stats)
			if !got.known || fixed(got.freeGB, 2) != tc.free || got.usedPct != tc.usedPct {
				t.Fatalf("expected %s GB free, %d%% used, got %+v", tc.free, tc.usedPct, got)
			}
		})
	}
}
