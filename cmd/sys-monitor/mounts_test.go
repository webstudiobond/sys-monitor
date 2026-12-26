package main

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func sandboxMountAt(index int) string {
	return "/srv/fs" + strconv.Itoa(index)
}

func sandboxMounts(count int) []config.DiskMountConfig {
	mounts := make([]config.DiskMountConfig, 0, count)
	for index := 1; index <= count; index++ {
		mounts = append(mounts, config.DiskMountConfig{Path: sandboxMountAt(index), ThresholdPct: 80 + index})
	}
	return mounts
}

func TestMountPaths(t *testing.T) {
	t.Parallel()

	if got := mountPaths(config.DiskConfig{Mounts: sandboxMounts(3)}); !slices.Equal(got, []string{sandboxMountAt(1), sandboxMountAt(2), sandboxMountAt(3)}) {
		t.Fatalf("expected the configured mount points in order, got %q", got)
	}
	if got := mountPaths(config.DiskConfig{}); len(got) != 0 {
		t.Fatalf("expected no paths without mounts, got %q", got)
	}
}

func TestVisibleDisk(t *testing.T) {
	mounts := sandboxMounts(3)
	disk := config.DiskConfig{Mounts: mounts, ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: 45 * time.Second}}
	hidden := []string{sandboxMountAt(2)}

	visible, reported := visibleDisk(disk, &environment{hiddenMounts: func([]string) ([]string, error) {
		return hidden, nil
	}})
	if !slices.Equal(visible.Mounts, []config.DiskMountConfig{mounts[0], mounts[2]}) || !slices.Equal(reported, hidden) {
		t.Fatalf("expected the hidden mount to be left out and reported, got %+v and %q", visible.Mounts, reported)
	}
	if visible.ReadOnly != disk.ReadOnly || !slices.Equal(disk.Mounts, mounts) {
		t.Fatalf("expected the other settings to survive and the input to stay untouched, got %+v and %+v", visible, disk.Mounts)
	}
	logs := captureLogs(t)
	visibleDisk(disk, &environment{hiddenMounts: func([]string) ([]string, error) {
		return hidden, nil
	}})
	if !strings.Contains(logs.String(), "the systemd sandbox hides configured mounts") || !strings.Contains(logs.String(), sandboxMountAt(2)) {
		t.Fatalf("expected the hidden mounts to be logged as an error, got %q", logs.String())
	}

	tests := []struct {
		err     error
		name    string
		wantLog string
	}{
		{name: "nothing hidden"},
		{name: "unreadable mount table", err: errors.New("open mountinfo: permission denied"), wantLog: "mount points cannot be checked for systemd placeholders"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)

			unchanged, reported := visibleDisk(disk, &environment{hiddenMounts: func([]string) ([]string, error) {
				return nil, tc.err
			}})
			if !slices.Equal(unchanged.Mounts, mounts) || reported != nil {
				t.Fatalf("expected every configured mount to stay, got %+v and %q", unchanged.Mounts, reported)
			}
			if got := logs.String(); !strings.Contains(got, tc.wantLog) || (tc.err == nil && got != "") {
				t.Fatalf("expected the log to mention %q, got %q", tc.wantLog, got)
			}
		})
	}
}

func TestWithoutMounts(t *testing.T) {
	t.Parallel()

	mounts := sandboxMounts(4)
	tests := []struct {
		name   string
		hidden []string
		want   []config.DiskMountConfig
	}{
		{name: "nothing hidden", want: mounts},
		{name: "one mount in the middle", hidden: []string{sandboxMountAt(2)}, want: []config.DiskMountConfig{mounts[0], mounts[2], mounts[3]}},
		{
			name:   "every mount",
			hidden: []string{sandboxMountAt(1), sandboxMountAt(2), sandboxMountAt(3), sandboxMountAt(4)},
		},
		{name: "a mount that is not configured", hidden: []string{"/mnt/gone"}, want: mounts},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := withoutMounts(config.DiskConfig{Mounts: mounts}, tc.hidden)
			if !slices.Equal(got.Mounts, tc.want) || len(mounts) != 4 {
				t.Fatalf("expected %+v, got %+v", tc.want, got.Mounts)
			}
		})
	}
}

func TestHiddenMountsMessage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	message := hiddenMountsMessage("hidden.example.net", []string{sandboxMountAt(1), "/mnt/archive"}, now)
	want := "Alert Time: 2026-06-01 12:00:00\n\nThe systemd sandbox hides these configured mounts, so the daemon cannot measure them: /srv/fs1, /mnt/archive.\n" +
		"Add a systemd drop-in that exposes them; the README describes it."
	if message.Category != notify.CategoryHealthcheck || message.Title != "⚠ sys-monitor: hidden.example.net" || message.Body != want {
		t.Fatalf("unexpected hidden mounts alert %+v", message)
	}

	escaped := hiddenMountsMessage("hidden.example.net", []string{"/mnt/a\u202eb\nc"}, now)
	if !strings.Contains(escaped.Body, "measure them: /mnt/a\\u202eb\\x0ac.\n") {
		t.Fatalf("expected hidden mount path to be escaped, got %q", escaped.Body)
	}
}

func TestAnnounceHiddenMounts(t *testing.T) {
	sender := newRecordingSender()
	announceHiddenMounts(t.Context(), notify.NewDispatcher(notify.Routing{}, sender), "announce.example.org", []string{sandboxMountAt(1)}, func() time.Time {
		return time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	})
	if message := sender.await(t); message.Title != "⚠ sys-monitor: announce.example.org" {
		t.Fatalf("expected the hidden mounts alert to be delivered, got %+v", message)
	}

	logs := captureLogs(t)
	sender.failures.Store(1)
	announceHiddenMounts(t.Context(), notify.NewDispatcher(notify.Routing{}, sender), "announce.example.org", []string{sandboxMountAt(1)}, time.Now)
	if !strings.Contains(logs.String(), "hidden mounts alert cannot be delivered") {
		t.Fatalf("expected the failed alert to be logged, got %q", logs.String())
	}
}

func TestHostEnvironmentInspectsTheSandbox(t *testing.T) {
	t.Parallel()

	env := hostEnvironment(nil)
	if env.hiddenMounts == nil {
		t.Fatal("expected the daemon to inspect the mount table for systemd placeholders")
	}
	if got := env.maskedMounts([]string{sandboxMountAt(1), "/home/backup"}); !slices.Equal(got, []string{"/home/backup"}) {
		t.Fatalf("expected the masked paths to be reported, got %q", got)
	}
}
