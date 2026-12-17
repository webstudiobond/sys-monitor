package load

import (
	"errors"
	"slices"
	"strconv"
	"testing"
)

func TestParseMemoryInfo(t *testing.T) {
	t.Parallel()

	stats, err := parseMemoryInfo([]byte(meminfoFixture))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got := []string{
		strconv.FormatUint(stats.totalKB, 10),
		fixed(stats.totalGB, 2),
		fixed(stats.usedGB, 2),
		fixed(stats.usedPct, 1),
		fixed(stats.swapTotalGB, 2),
		fixed(stats.swapUsedGB, 2),
		fixed(stats.swapPct, 1),
	}
	want := []string{"16777216", "16.00", "8.00", "50.0", "2.00", "0.10", "5.0"}
	if !slices.Equal(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

func TestParseMemoryInfoWithoutSwap(t *testing.T) {
	t.Parallel()

	stats, err := parseMemoryInfo([]byte("MemTotal: 1048576 kB\nMemFree: 262144 kB\n"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fixed(stats.usedGB, 2) != "0.75" || fixed(stats.usedPct, 1) != "75.0" || stats.swapPct != 0 || stats.swapUsedGB != 0 {
		t.Fatalf("unexpected figures for a host without swap: %+v", stats)
	}
}

func TestParseMemoryInfoClampsImpossibleCounters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "available exceeds total",
			raw:  "MemTotal: 100 kB\nMemAvailable: 120 kB\nSwapTotal: 10 kB\nSwapFree: 20 kB\n",
		},
		{
			name: "fallback reclaimable exceeds total",
			raw:  "MemTotal: 100 kB\nMemFree: 90 kB\nBuffers: 50 kB\nCached: 50 kB\nSReclaimable: 50 kB\nSwapTotal: 10 kB\nSwapFree: 20 kB\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stats, err := parseMemoryInfo([]byte(tc.raw))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if stats.usedPct != 0 || stats.usedGB != 0 || stats.swapPct != 0 || stats.swapUsedGB != 0 {
				t.Fatalf("expected counters above the total to clamp to zero, got %+v", stats)
			}
		})
	}
}

func TestParseMemoryInfoFallbackAndZeroAvailable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		wantGB  string
		wantPct string
	}{
		{
			name:    "zero MemAvailable is honored",
			raw:     "MemTotal: 5242880 kB\nMemAvailable: 0 kB\nMemFree: 262144 kB\n",
			wantGB:  "5.00",
			wantPct: "100.0",
		},
		{
			name:    "fallback accounts for Shmem",
			raw:     "MemTotal: 1048576 kB\nMemFree: 262144 kB\nBuffers: 0 kB\nCached: 524288 kB\nShmem: 131072 kB\nSReclaimable: 0 kB\n",
			wantGB:  "0.38",
			wantPct: "37.5",
		},
		{
			name:    "fallback clamps Shmem above Cached",
			raw:     "MemTotal: 1048576 kB\nMemFree: 262144 kB\nCached: 100 kB\nShmem: 200 kB\n",
			wantGB:  "0.75",
			wantPct: "75.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stats, err := parseMemoryInfo([]byte(tc.raw))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if fixed(stats.usedGB, 2) != tc.wantGB || fixed(stats.usedPct, 1) != tc.wantPct {
				t.Fatalf("expected %s GB (%s%%), got %+v", tc.wantGB, tc.wantPct, stats)
			}
		})
	}
}

func TestParseMemoryInfoRejectsMissingTotal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{name: "only free memory", raw: "MemFree: 100 kB\n"},
		{name: "zero total", raw: "MemTotal: 0 kB\n"},
		{name: "no input", raw: ""},
		{name: "unsupported unit", raw: "MemTotal: 1024 MB\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := parseMemoryInfo([]byte(tc.raw)); !errors.Is(err, errNoMemTotal) {
				t.Fatalf("expected the missing MemTotal error, got %v", err)
			}
		})
	}
}

func TestPercentage(t *testing.T) {
	t.Parallel()

	if percentage(1, 0) != 0 || percentage(1, 4) != 25 || percentage(0, 9) != 0 {
		t.Fatal("unexpected percentage")
	}
}

func TestGigabytes(t *testing.T) {
	t.Parallel()

	if gigabytes(1<<20) != 1 || gigabytes(0) != 0 {
		t.Fatal("unexpected gigabyte conversion")
	}
}
