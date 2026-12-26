package load

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

const (
	modeRetryShift = 4
	modeRetryLimit = 5 * time.Minute

	maxFSTypeBytes  = 64
	maxSourceBytes  = 128
	maxOptionsBytes = 256
)

// MountModes reports every watched mount whose filesystem turned read-only, which is how ext4
// reacts to storage errors, and forgets the mount once it is writable again.
type MountModes struct {
	read        func() (map[string]mountEntry, error)
	load        func(string) (state.State, error)
	persist     func(string, func(*state.State)) error
	reported    map[string]struct{}
	undelivered map[string]notify.Message
	writable    map[string]time.Time
	unlisted    map[string]struct{}
	retryAt     time.Time
	server      string
	statePath   string
	mounts      []config.DiskMountConfig
	interval    time.Duration
	attempts    int
	enabled     bool
	unreadable  bool
	loaded      bool
	loadWarned  bool
	dirty       bool
}

// NewMountModes creates a read-only remount monitor for the mounts of settings that are not declared
// read-only, and keeps the reported mounts in statePath across daemon restarts. A mount behind a
// systemd placeholder is left alone, because the daemon would only see the options of the placeholder.
func NewMountModes(settings config.DiskConfig, serverName, statePath string) *MountModes {
	mounts := make([]config.DiskMountConfig, 0, len(settings.Mounts))
	for _, mount := range settings.Mounts {
		if mount.ReadOnly {
			continue
		}
		mounts = append(mounts, mount)
	}
	return &MountModes{
		read:        readMountInfo,
		load:        state.Load,
		persist:     state.Update,
		reported:    make(map[string]struct{}, len(mounts)),
		undelivered: make(map[string]notify.Message),
		writable:    make(map[string]time.Time, len(mounts)),
		unlisted:    make(map[string]struct{}),
		mounts:      mounts,
		server:      serverName,
		statePath:   statePath,
		interval:    settings.ReadOnly.CheckInterval,
		enabled:     settings.ReadOnly.Enabled,
	}
}

// Interval returns the delay between two consecutive read-only checks.
func (m *MountModes) Interval() time.Duration {
	return m.interval
}

// Active reports whether the monitor is switched on and has a mount to watch.
func (m *MountModes) Active() bool {
	return m.enabled && len(m.mounts) > 0
}

// Check inspects every watched mount once and reports a filesystem that turned read-only, deferring
// the next attempt while the notification channels stay unreachable.
func (m *MountModes) Check(ctx context.Context, notifier notify.Notifier, now time.Time) {
	if len(m.mounts) == 0 {
		return
	}
	m.ensureLoaded()
	if m.dirty {
		m.save()
	}

	entries, err := m.read()
	if err != nil {
		if !m.unreadable {
			m.unreadable = true
			slog.Warn("mount table cannot be read, the read-only state of the filesystems is unknown until it returns", "error", err)
		}
		return
	}
	m.unreadable = false

	sendBlocked := false
	for _, mount := range m.mounts {
		entry, listed := entries[mount.Path]
		switch {
		case hiddenBySandbox(mount.Path, entries):
			m.warnBlind(mount.Path, "the systemd sandbox hides it behind a placeholder")
			continue
		case !listed:
			m.warnBlind(mount.Path, "it is not listed in the mount table")
			continue
		}
		delete(m.unlisted, mount.Path)

		if !entry.readOnly() {
			m.recordWritable(mount.Path, now)
			continue
		}
		if _, reported := m.reported[mount.Path]; reported || sendBlocked || now.Before(m.retryAt) {
			continue
		}
		if !m.report(ctx, notifier, mount.Path, entry, now) {
			sendBlocked = true
		}
	}
}

func (m *MountModes) ensureLoaded() {
	if m.loaded {
		return
	}
	if m.statePath == "" {
		m.loaded = true
		return
	}
	saved, err := m.load(m.statePath)
	if err != nil {
		if !m.loadWarned {
			m.loadWarned = true
			slog.Warn("read-only mounts could not be loaded, a filesystem that is still read-only may be reported again", "error", err)
		} else {
			slog.Debug("read-only mounts still cannot be loaded", "error", err)
		}
		return
	}
	m.loaded = true
	m.loadWarned = false
	for _, mount := range m.mounts {
		if slices.Contains(saved.ReadOnlyMounts, mount.Path) {
			m.reported[mount.Path] = struct{}{}
		}
	}
}

func (m *MountModes) report(ctx context.Context, notifier notify.Notifier, path string, entry mountEntry, now time.Time) bool {
	message, waiting := m.undelivered[path]
	if !waiting {
		message = readOnlyMessage(m.server, path, entry, now, m.writable[path])
	}
	if err := notifier.Send(ctx, message); err != nil {
		m.undelivered[path] = message
		m.attempts++
		m.retryAt = now.Add(journal.Backoff(m.interval, m.attempts, modeRetryShift, modeRetryLimit))
		slog.Error("read-only filesystem alert cannot be delivered, retrying", "path", path, "error", err, "attempt", m.attempts)
		return false
	}

	m.attempts = 0
	m.retryAt = time.Time{}
	delete(m.undelivered, path)
	m.reported[path] = struct{}{}
	slog.Error("filesystem turned read-only", "path", path, "filesystem", printable.Text(entry.fsType), "source", printable.Text(entry.source))
	m.save()
	return true
}

func (m *MountModes) recordWritable(path string, now time.Time) {
	m.writable[path] = now
	if _, waiting := m.undelivered[path]; waiting {
		delete(m.undelivered, path)
		if len(m.undelivered) == 0 {
			m.attempts = 0
			m.retryAt = time.Time{}
		}
		slog.Info("filesystem is writable again before its read-only alert was delivered", "path", path)
	}
	if _, reported := m.reported[path]; !reported {
		return
	}
	delete(m.reported, path)
	slog.Info("filesystem is writable again", "path", path)
	m.save()
}

func (m *MountModes) warnBlind(path, cause string) {
	if _, warned := m.unlisted[path]; warned {
		return
	}
	m.unlisted[path] = struct{}{}
	slog.Warn("mount point cannot be watched for a read-only remount", "path", path, "cause", cause)
}

func (m *MountModes) save() {
	if m.statePath == "" {
		return
	}
	reported := slices.Sorted(maps.Keys(m.reported))
	if err := m.persist(m.statePath, func(current *state.State) {
		current.ReadOnlyMounts = reported
	}); err != nil {
		if !m.dirty {
			m.dirty = true
			slog.Warn("read-only mounts cannot be saved; a filesystem that is still read-only is reported again after a daemon restart",
				"error", err)
		} else {
			slog.Debug("read-only mounts still cannot be saved", "error", err)
		}
		return
	}
	if m.dirty {
		m.dirty = false
		slog.Info("read-only mounts saved after previous write failure")
	}
}

func readOnlyMessage(server, path string, entry mountEntry, now, writableAt time.Time) notify.Message {
	current := "read-only when first observed"
	if !writableAt.IsZero() {
		current = "remounted read-only, writable at " + writableAt.Format(time.TimeOnly)
	}
	filesystem := printable.Clip(entry.fsType, maxFSTypeBytes)
	if source := printable.Clip(entry.source, maxSourceBytes); source != "" {
		filesystem += " on " + source
	}

	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nMount: %s\nFilesystem: %s", now.Format(time.DateTime), printable.Text(path), filesystem)
	if options := printable.Clip(entry.superOptions, maxOptionsBytes); options != "" {
		fmt.Fprintf(&body, "\nOptions: %s", options)
	}
	fmt.Fprintf(&body, "\nState: %s", current)
	return notify.Message{
		Category: notify.CategoryStorage,
		ID:       rand.Text(),
		Title:    "🔒 Read-Only Filesystem: " + server,
		Body:     body.String(),
	}
}
