package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	hiddenMountsRetryBase = 5 * time.Second
	hiddenMountsMaxShift  = 6
	hiddenMountsMaxDelay  = 5 * time.Minute
)

func mountPaths(disk config.DiskConfig) []string {
	paths := make([]string, 0, len(disk.Mounts))
	for _, mount := range disk.Mounts {
		paths = append(paths, mount.Path)
	}
	return paths
}

func visibleDisk(disk config.DiskConfig, env *environment) (visible config.DiskConfig, hidden []string) {
	hidden, err := env.hiddenMounts(mountPaths(disk))
	if err != nil {
		slog.Warn("mount points cannot be checked for systemd placeholders, every configured mount is used as it is", "error", err)
		return disk, nil
	}
	if len(hidden) == 0 {
		return disk, nil
	}

	slog.Error("the systemd sandbox hides configured mounts, they are left out of every report", "mounts", strings.Join(hidden, ", "))
	return withoutMounts(disk, hidden), hidden
}

func withoutMounts(disk config.DiskConfig, hidden []string) config.DiskConfig {
	mounts := make([]config.DiskMountConfig, 0, len(disk.Mounts))
	for _, mount := range disk.Mounts {
		if !slices.Contains(hidden, mount.Path) {
			mounts = append(mounts, mount)
		}
	}
	disk.Mounts = mounts
	return disk
}

func defaultWaitFor(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func announceHiddenMounts(ctx context.Context, dispatcher notify.Notifier, server string, hidden []string, now func() time.Time, wait func(context.Context, time.Duration) bool) {
	message := hiddenMountsMessage(server, hidden, now())
	message.ID = rand.Text()
	for attempts := 1; ; attempts++ {
		err := dispatcher.Send(ctx, message)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		delay := journal.Backoff(hiddenMountsRetryBase, attempts, hiddenMountsMaxShift, hiddenMountsMaxDelay)
		slog.Error("hidden mounts alert cannot be delivered, retrying", "error", err, "attempt", attempts, "delay", delay)
		if !wait(ctx, delay) {
			return
		}
	}
}

func hiddenMountsMessage(server string, hidden []string, now time.Time) notify.Message {
	escaped := make([]string, 0, len(hidden))
	for _, mount := range hidden {
		escaped = append(escaped, printable.Text(mount))
	}
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    healthcheckTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nThe systemd sandbox hides these configured mounts, so the daemon cannot measure them: %s.\nAdd a systemd drop-in that exposes them; the README describes it.",
			now.Format(time.DateTime), strings.Join(escaped, ", ")),
	}
}
