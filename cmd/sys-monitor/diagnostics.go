package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/ntp"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

const (
	heartbeatStaleAfter = 5 * time.Minute
	testTitle           = "🧪 Test High Load: "
)

func runConfigCmd(ctx context.Context, args []string, out, errOut io.Writer, env *environment) error {
	if len(args) < 1 {
		printUsage(errOut)
		return errors.New("config requires a subcommand: validate")
	}

	subcommand := args[0]
	rest := args[1:]
	switch {
	case slices.Contains(helpFlags, subcommand):
		if len(rest) > 0 {
			return fmt.Errorf("config does not accept arguments: %v", args)
		}
		printUsage(out)
		return nil
	case subcommand == "validate":
		return runConfigValidateCmd(ctx, rest, out, errOut, env)
	default:
		printUsage(errOut)
		return fmt.Errorf("unknown config subcommand %q", subcommand)
	}
}

func runConfigValidateCmd(ctx context.Context, args []string, out, errOut io.Writer, env *environment) error {
	help, err := parseArguments("config validate", args, out)
	if err != nil || help {
		return err
	}

	settings, err := env.loadConfig(ctx)
	if err != nil {
		return fmt.Errorf("configuration is invalid: %w", err)
	}
	if err := env.validateMounts(mountPaths(settings.Disk)); err != nil {
		return fmt.Errorf("configuration is invalid: %w", err)
	}
	if err := env.validateUnits(ctx, settings.Units.Watch); err != nil {
		return fmt.Errorf("configuration is invalid: %w", err)
	}
	channels := notify.NewDispatcher(notify.Routing{}, env.senders(settings)...).Names()

	writeFormatted(out, "configuration is valid\n")
	writeFormatted(out, "  server name:    %s\n", settings.ServerName)
	writeFormatted(out, "  channels:       %s\n", strings.Join(channels, ", "))
	writeFormatted(out, "  load threshold: %.2f\n", settings.Load.Threshold)
	writeFormatted(out, "  check interval: %s\n", settings.Load.CheckInterval)
	writeFormatted(out, "  load cooldown:  %s\n", formatWindow(settings.Load.Cooldown))
	writeFormatted(out, "  disk mounts:    %s\n", formatDiskMounts(settings.Disk))
	writeFormatted(out, "  read-only fs:   %s\n", formatReadOnly(settings.Disk.ReadOnly))
	writeFormatted(out, "  watched units:  %s\n", formatWatchedUnits(settings.Units))
	writeFormatted(out, "  unit restarts:  %s\n", formatUnitRestarts(settings.Units))
	writeFormatted(out, "  repeat window:  %s\n", formatWindow(settings.Audit.RepeatWindow))
	writeFormatted(out, "  whitelist:      %d rule(s)\n", len(settings.Audit.Whitelist))
	writeFormatted(out, "  oom monitoring: %s\n", formatOOM(settings.OOM))
	writeFormatted(out, "  reboot alerts:  %s\n", formatSwitch(settings.Reboot.Enabled))
	writeFormatted(out, "  reboot needed:  %s\n", formatRebootRequired(settings.Reboot.Required))
	writeFormatted(out, "  storage errors: %s\n", formatStorage(settings.Storage))
	writeFormatted(out, "  clock sync:     %s\n", formatNTP(settings.NTP))
	for _, path := range env.maskedMounts(mountPaths(settings.Disk)) {
		writeFormatted(errOut, "warning: %s is under a path hidden by the systemd sandbox unless a drop-in exposes it\n", path)
	}
	for _, path := range env.inodeWarnings(settings.Disk.Mounts) {
		writeFormatted(errOut, "warning: %s does not report inode counts; inode_threshold_pct is ignored\n", path)
	}
	if settings.NTP.Enabled {
		warnClockSync(ctx, env.queryClock, errOut)
	}
	return nil
}

func warnClockSync(ctx context.Context, query func(context.Context) (ntp.Status, error), errOut io.Writer) {
	status, err := query(ctx)
	switch {
	case err != nil:
		writeFormatted(errOut, "warning: clock synchronization cannot be queried: %v\n", err)
	case !status.Synchronized && !status.NTPEnabled:
		writeFormatted(errOut, "warning: system clock is not synchronized and no NTP client is enabled on this host\n")
	case !status.Synchronized:
		writeFormatted(errOut, "warning: system clock is currently not synchronized\n")
	}
}

func formatRebootRequired(settings config.RebootRequiredConfig) string {
	switch {
	case !settings.Enabled:
		return formatSwitch(false)
	case settings.Cooldown <= 0:
		return fmt.Sprintf("on, every %s, grace %s, once per boot", settings.CheckInterval, settings.Grace)
	default:
		return fmt.Sprintf("on, every %s, grace %s, remind every %s", settings.CheckInterval, settings.Grace, settings.Cooldown)
	}
}

func formatNTP(settings config.NTPConfig) string {
	switch {
	case !settings.Enabled:
		return formatSwitch(false)
	case settings.Cooldown <= 0:
		return fmt.Sprintf("on, every %s, grace %s, once per episode", settings.CheckInterval, settings.Grace)
	default:
		return fmt.Sprintf("on, every %s, grace %s, cooldown %s", settings.CheckInterval, settings.Grace, settings.Cooldown)
	}
}

func formatSwitch(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}

func formatStorage(settings config.StorageConfig) string {
	switch {
	case !settings.Enabled:
		return formatSwitch(false)
	case settings.Burst <= 0:
		return fmt.Sprintf("on, first error at once, cooldown %s", settings.Cooldown)
	default:
		return fmt.Sprintf("on, burst %s, cooldown %s", settings.Burst, settings.Cooldown)
	}
}

func formatOOM(settings config.OOMConfig) string {
	switch {
	case !settings.Enabled:
		return formatSwitch(false)
	case settings.Window <= 0:
		return "on, every kill on its own"
	default:
		return "on, window " + settings.Window.String()
	}
}

func formatReadOnly(settings config.ReadOnlyConfig) string {
	if !settings.Enabled {
		return formatSwitch(false)
	}
	return "on, every " + settings.CheckInterval.String()
}

func formatUnitRestarts(units config.UnitsConfig) string {
	if len(units.Watch) == 0 || !units.Restarts.Enabled {
		return formatSwitch(false)
	}
	return fmt.Sprintf("on, >=%d in %s, cooldown %s", units.Restarts.Threshold, units.Restarts.Window, units.Restarts.Cooldown)
}

func formatWatchedUnits(units config.UnitsConfig) string {
	if len(units.Watch) == 0 {
		return "none"
	}
	return strings.Join(units.Watch, ", ")
}

func formatDiskMounts(disk config.DiskConfig) string {
	parts := make([]string, 0, len(disk.Mounts))
	for _, mount := range disk.Mounts {
		parts = append(parts, fmt.Sprintf("%s (%s)", mount.Path, formatDiskMount(mount)))
	}
	return strings.Join(parts, ", ")
}

func formatDiskMount(mount config.DiskMountConfig) string {
	switch {
	case !mount.ReadOnly:
		return formatDiskThresholds(mount)
	case mount.AlertsEnabled():
		return formatDiskThresholds(mount) + ", read-only"
	default:
		return "read-only"
	}
}

func formatDiskThresholds(mount config.DiskMountConfig) string {
	switch {
	case mount.ThresholdPct > 0 && mount.InodeThresholdPct > 0:
		return fmt.Sprintf(">=%d%%, inodes >=%d%%", mount.ThresholdPct, mount.InodeThresholdPct)
	case mount.InodeThresholdPct > 0:
		return fmt.Sprintf("inodes >=%d%%", mount.InodeThresholdPct)
	case mount.ThresholdPct > 0:
		return fmt.Sprintf(">=%d%%", mount.ThresholdPct)
	default:
		return "display only"
	}
}

func formatWindow(window time.Duration) string {
	if window <= 0 {
		return "off"
	}
	return window.String()
}

func runTestNotifyCmd(ctx context.Context, args []string, out io.Writer, env *environment) error {
	help, err := parseArguments("test-notify", args, out)
	if err != nil || help {
		return err
	}

	settings, err := env.loadConfig(ctx)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	message, err := env.newLoad(env.runner, settings.Load, mountPaths(settings.Disk), settings.ServerName).Report(ctx)
	if err != nil {
		return fmt.Errorf("build high load report: %w", err)
	}
	message.Title = testTitle + settings.ServerName

	dispatcher := notify.NewDispatcher(notify.Routing{}, env.senders(settings)...)
	if err := dispatcher.SendAll(ctx, *message); err != nil {
		return fmt.Errorf("send test notification: %w", err)
	}
	writeFormatted(out, "test notification delivered to %s\n", strings.Join(dispatcher.Names(), ", "))
	return nil
}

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
	saved, err := state.Load(env.statePath)
	if err != nil {
		message := unreadableStateMessage(settings.ServerName, err, now, settings)
		if sendErr := notify.NewDispatcher(buildRouting(&settings.Routing), env.senders(settings)...).Send(ctx, message); sendErr != nil {
			return fmt.Errorf("read daemon state: %w", errors.Join(err, fmt.Errorf("send daemon state alert: %w", sendErr)))
		}
		slog.Error("daemon state is unreadable, alert delivered", "error", err)
		writeFormatted(out, "daemon state is unreadable, alert delivered\n")
		return fmt.Errorf("read daemon state: %w", err)
	}

	if !saved.SavedAt.IsZero() && now.Sub(saved.SavedAt) <= heartbeatStaleAfter {
		writeFormatted(out, "daemon heartbeat is fresh, saved at %s\n", saved.SavedAt.Format(time.DateTime))
		return nil
	}

	message := silentDaemonMessage(settings.ServerName, saved.SavedAt, now, settings)
	if err := notify.NewDispatcher(buildRouting(&settings.Routing), env.senders(settings)...).Send(ctx, message); err != nil {
		return fmt.Errorf("send daemon heartbeat alert: %w", err)
	}
	slog.Warn("daemon heartbeat is stale, alert sent", "saved_at", saved.SavedAt)
	writeFormatted(out, "daemon heartbeat is stale, alert delivered\n")
	return nil
}

func healthcheckTitle(server string) string {
	return "⚠ sys-monitor: " + server
}

func silentDaemonMessage(server string, savedAt, now time.Time, settings *config.Config) notify.Message {
	status := "The monitoring daemon has never reported a heartbeat."
	if !savedAt.IsZero() {
		status = fmt.Sprintf("The monitoring daemon has not reported for %s, the last heartbeat was at %s.",
			now.Sub(savedAt).Round(time.Second), savedAt.Format(time.DateTime))
	}
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    healthcheckTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\n%s\n%s are not monitored until it is back.",
			now.Format(time.DateTime), status, unmonitored(settings)),
	}
}

func unreadableStateMessage(server string, cause error, now time.Time, settings *config.Config) notify.Message {
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    healthcheckTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nThe monitoring daemon state cannot be read: %v.\n%s may not be monitored properly until it is checked.",
			now.Format(time.DateTime), cause, unmonitored(settings)),
	}
}

func unmonitored(settings *config.Config) string {
	monitored := make([]string, 0, 5)
	monitored = append(monitored, "SSH logins")
	if settings.OOM.Enabled {
		monitored = append(monitored, "OOM kills")
	}
	if settings.Storage.Enabled {
		monitored = append(monitored, "storage errors")
	}
	if settings.NTP.Enabled {
		monitored = append(monitored, "clock synchronization")
	}
	monitored = append(monitored, "the load average")

	last := len(monitored) - 1
	conjunction := " and "
	if last > 1 {
		conjunction = ", and "
	}
	return strings.Join(monitored[:last], ", ") + conjunction + monitored[last]
}
