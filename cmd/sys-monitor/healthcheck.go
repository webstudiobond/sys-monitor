package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

const (
	heartbeatStaleAfter    = 5 * time.Minute
	heartbeatSkewTolerance = 5 * time.Minute
	maxStateErrorBytes     = 512
)

var (
	errNoHeartbeat     = errors.New("daemon heartbeat has never been reported")
	errStaleHeartbeat  = errors.New("daemon heartbeat is stale")
	errFutureHeartbeat = errors.New("daemon heartbeat is dated in the future")
)

func runHealthcheckCmd(ctx context.Context, args []string, out io.Writer, env *environment) error {
	help, err := parseArguments("healthcheck", args, out)
	if err != nil || help {
		return err
	}

	settings, err := env.loadConfig(ctx)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	now := env.now()
	deliver := func(message notify.Message) error {
		return notify.NewDispatcher(buildRouting(&settings.Routing), env.senders(settings)...).Send(ctx, message)
	}

	saved, err := state.Load(env.statePath)
	if err != nil {
		if sendErr := deliver(unreadableStateMessage(settings.ServerName, err, now, settings)); sendErr != nil {
			return fmt.Errorf("read daemon state: %w", errors.Join(err, fmt.Errorf("send daemon state alert: %w", sendErr)))
		}
		slog.Error("daemon state is unreadable, alert delivered", "error", err)
		writeFormatted(out, "daemon state is unreadable, alert delivered\n")
		return fmt.Errorf("read daemon state: %w", err)
	}

	finding := heartbeatFinding(saved.SavedAt, now)
	if finding == nil {
		writeFormatted(out, "daemon heartbeat is fresh, saved at %s\n", saved.SavedAt.Format(time.DateTime))
		return nil
	}
	status := heartbeatStatus(finding, saved.SavedAt, now)
	if sendErr := deliver(silentDaemonMessage(settings.ServerName, status, now, settings)); sendErr != nil {
		return errors.Join(finding, fmt.Errorf("send daemon heartbeat alert: %w", sendErr))
	}
	slog.Warn("daemon heartbeat alert sent", "finding", finding, "saved_at", saved.SavedAt)
	writeFormatted(out, "%s, alert delivered\n", finding)
	return finding
}

func heartbeatFinding(savedAt, now time.Time) error {
	switch {
	case savedAt.IsZero():
		return errNoHeartbeat
	case savedAt.After(now.Add(heartbeatSkewTolerance)):
		return errFutureHeartbeat
	case now.Sub(savedAt) > heartbeatStaleAfter:
		return errStaleHeartbeat
	}
	return nil
}

func heartbeatStatus(finding error, savedAt, now time.Time) string {
	switch {
	case errors.Is(finding, errNoHeartbeat):
		return "The monitoring daemon has never reported a heartbeat."
	case errors.Is(finding, errFutureHeartbeat):
		return fmt.Sprintf("The monitoring daemon heartbeat is dated %s, which lies in the future: the system clock has probably moved backwards, so the daemon cannot be confirmed alive.",
			savedAt.Format(time.DateTime))
	default:
		return fmt.Sprintf("The monitoring daemon has not reported for %s, the last heartbeat was at %s.",
			now.Sub(savedAt).Round(time.Second), savedAt.Format(time.DateTime))
	}
}

func healthcheckTitle(server string) string {
	return "⚠ sys-monitor: " + server
}

func silentDaemonMessage(server, status string, now time.Time, settings *config.Config) notify.Message {
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    healthcheckTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\n%s\n%s are not monitored until it is back.",
			now.Format(time.DateTime), status, unmonitored(settings)),
	}
}

func unreadableStateMessage(server string, cause error, now time.Time, settings *config.Config) notify.Message {
	reason := "<nil>"
	if cause != nil {
		reason = printable.Clip(cause.Error(), maxStateErrorBytes)
	}
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    healthcheckTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nThe monitoring daemon state cannot be read: %s.\n%s may not be monitored properly until it is checked.",
			now.Format(time.DateTime), reason, unmonitored(settings)),
	}
}

func hasDiskAlerts(disk config.DiskConfig) bool {
	for _, mount := range disk.Mounts {
		if mount.AlertsEnabled() || (disk.ReadOnly.Enabled && !mount.ReadOnly) {
			return true
		}
	}
	return false
}

func unmonitored(settings *config.Config) string {
	monitored := make([]string, 0, 8)
	monitored = append(monitored, "SSH logins")
	if hasDiskAlerts(settings.Disk) {
		monitored = append(monitored, "disk health")
	}
	if len(settings.Units.Watch) > 0 {
		monitored = append(monitored, "systemd units")
	}
	if settings.OOM.Enabled {
		monitored = append(monitored, "OOM kills")
	}
	if settings.Storage.Enabled {
		monitored = append(monitored, "storage errors")
	}
	if settings.NTP.Enabled {
		monitored = append(monitored, "clock synchronization")
	}
	if settings.Reboot.Required.Enabled {
		monitored = append(monitored, "pending reboots")
	}
	monitored = append(monitored, "the load average")

	last := len(monitored) - 1
	conjunction := " and "
	if last > 1 {
		conjunction = ", and "
	}
	return strings.Join(monitored[:last], ", ") + conjunction + monitored[last]
}
