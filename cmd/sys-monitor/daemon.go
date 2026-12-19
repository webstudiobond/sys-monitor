package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/audit"
	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/load"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/oom"
	"github.com/webstudiobond/sys-monitor/internal/reboot"
)

const (
	housekeepingInterval = 10 * time.Second
	progressStaleAfter   = 90 * time.Second
	maxLoadCooldown      = 15 * time.Minute
	maxLoadCooldownShift = 4
	oomMonitor           = "OOM"
)

type loadProbe interface {
	Interval() time.Duration
	Overloaded() (bool, error)
	Report(ctx context.Context) (*notify.Message, error)
}

type diskProbe interface {
	Interval() time.Duration
	HasAlerts() bool
	Check(ctx context.Context, notifier notify.Notifier, now time.Time)
}

type unitProbe interface {
	Interval() time.Duration
	HasWatches() bool
	Check(ctx context.Context, notifier notify.Notifier, now time.Time)
}

type auditRun interface {
	Run(ctx context.Context, progress func())
}

type kernelRun interface {
	Run(ctx context.Context, progress func())
}

type rebootRun interface {
	Observe()
	Run(ctx context.Context)
}

type environment struct {
	loadConfig     func(context.Context) (*config.Config, error)
	validateMounts func([]string) error
	validateUnits  func(context.Context, []string) error
	inodeWarnings  func([]config.DiskMountConfig) []string
	newAudit       func(cmdexec.Runner, notify.Notifier, audit.Settings) auditRun
	newKernel      func(cmdexec.Runner, notify.Notifier, kernel.Settings, oom.Settings) kernelRun
	newReboot      func(notify.Notifier, reboot.Settings) rebootRun
	newLoad        func(cmdexec.Runner, config.LoadConfig, []string, string) loadProbe
	newDisk        func(config.DiskConfig, string) diskProbe
	newUnits       func(cmdexec.Runner, config.UnitsConfig, string, string) unitProbe
	notify         func(context.Context, string) error
	now            func() time.Time
	senders        func(*config.Config) []notify.Sender
	runner         cmdexec.Runner
	statePath      string
	housekeeping   time.Duration
	staleAfter     time.Duration
}

func hostEnvironment(runner cmdexec.Runner) *environment {
	return &environment{
		loadConfig:     config.Load,
		validateMounts: load.ValidateMountPoints,
		validateUnits: func(ctx context.Context, units []string) error {
			return load.ValidateWatchedUnits(ctx, runner, units)
		},
		inodeWarnings: load.MountsWithoutInodes,
		newAudit:      defaultAuditMonitor,
		newKernel:     defaultKernelMonitor,
		newReboot:     defaultRebootMonitor,
		newLoad:       defaultLoadMonitor,
		newDisk:       defaultDiskMonitor,
		newUnits:      defaultUnitMonitor,
		notify:        sdNotify,
		now:           time.Now,
		senders:       buildSenders,
		runner:        runner,
		statePath:     audit.DefaultStatePath,
		housekeeping:  housekeepingInterval,
		staleAfter:    progressStaleAfter,
	}
}

func defaultLoadMonitor(runner cmdexec.Runner, settings config.LoadConfig, diskPaths []string, server string) loadProbe {
	return load.NewMonitor(runner, settings, diskPaths, server)
}

func defaultDiskMonitor(settings config.DiskConfig, server string) diskProbe {
	return load.NewDiskMonitor(settings, server)
}

func defaultUnitMonitor(runner cmdexec.Runner, settings config.UnitsConfig, server, statePath string) unitProbe {
	return load.NewUnitMonitor(runner, settings, server, statePath)
}

func defaultAuditMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings audit.Settings) auditRun {
	return audit.NewMonitor(runner, notifier, settings)
}

func defaultKernelMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings kernel.Settings, sink oom.Settings) kernelRun {
	return kernel.NewMonitor(runner, notifier, settings, oom.NewSink(notifier, sink))
}

func defaultRebootMonitor(notifier notify.Notifier, settings reboot.Settings) rebootRun {
	return reboot.NewMonitor(notifier, settings)
}

func runDaemon(ctx context.Context, env *environment) error {
	settings, err := env.loadConfig(ctx)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	dispatcher := notify.NewDispatcher(buildRouting(settings.Routing), env.senders(settings)...)
	dispatcher.EnableRetries()
	slog.Info("sys-monitor started", "version", AppVersion, "server", settings.ServerName, "channels", dispatcher.Names())

	var rebootMonitor rebootRun
	if settings.Reboot.Enabled {
		rebootMonitor = env.newReboot(dispatcher, reboot.Settings{ServerName: settings.ServerName, StatePath: env.statePath})
		rebootMonitor.Observe()
	}

	var alive liveness
	var wg sync.WaitGroup
	loadMonitor := env.newLoad(env.runner, settings.Load, mountPaths(settings.Disk), settings.ServerName)
	diskMonitor := env.newDisk(settings.Disk, settings.ServerName)
	unitMonitor := env.newUnits(env.runner, settings.Units, settings.ServerName, env.statePath)
	auditMonitor := env.newAudit(env.runner, dispatcher, audit.Settings{
		ServerName:   settings.ServerName,
		Whitelist:    settings.Audit.Whitelist,
		RepeatWindow: settings.Audit.RepeatWindow,
	})

	wg.Go(func() {
		dispatcher.RunRetries(ctx)
	})
	if rebootMonitor != nil {
		wg.Go(func() {
			rebootMonitor.Run(ctx)
		})
	}
	wg.Go(func() {
		watchLoad(ctx, loadMonitor, dispatcher, settings.Load.Cooldown, env.housekeeping, env.now, alive.touchLoad)
	})
	if diskMonitor.HasAlerts() {
		wg.Go(func() {
			watchDisk(ctx, diskMonitor, dispatcher, env.now)
		})
	}
	if unitMonitor.HasWatches() {
		wg.Go(func() {
			watchUnits(ctx, unitMonitor, dispatcher, env.now)
		})
	}
	wg.Go(func() {
		auditMonitor.Run(ctx, alive.touchAudit)
	})
	if settings.OOM.Enabled {
		kernelMonitor := env.newKernel(env.runner, dispatcher, kernel.Settings{
			ServerName: settings.ServerName,
			StatePath:  env.statePath,
			Monitor:    oomMonitor,
			Category:   notify.CategoryOOM,
		}, oom.Settings{ServerName: settings.ServerName, Window: settings.OOM.Window})
		alive.requireKernel()
		wg.Go(func() {
			kernelMonitor.Run(ctx, alive.touchKernel)
		})
	}

	ping, err := watchdogInterval()
	if err != nil && !errors.Is(err, errNoWatchdog) {
		slog.Warn("systemd watchdog timeout is unusable, watchdog pings are disabled", "error", err)
	}
	wg.Go(func() {
		runWatchdog(ctx, env.notify, ping, &alive, env.staleAfter)
	})

	if err := env.notify(ctx, "READY=1"); err != nil {
		slog.Warn("systemd could not be notified about readiness", "error", err)
	}

	wg.Wait()
	if err := env.notify(context.WithoutCancel(ctx), "STOPPING=1"); err != nil {
		slog.Warn("systemd could not be notified about the shutdown", "error", err)
	}
	return nil
}

func buildSenders(settings *config.Config) []notify.Sender {
	client := notify.NewHTTPClient()
	senders := make([]notify.Sender, 0, len(settings.Channels))
	for i := range settings.Channels {
		ch := &settings.Channels[i]
		switch ch.Type {
		case config.ChannelTypeTelegram:
			senders = append(senders, notify.NewTelegram(client, ch.Name, ch.Telegram.BotToken, ch.Telegram.ChatID))
		case config.ChannelTypeMatrix:
			senders = append(senders, notify.NewMatrix(client, ch.Name, ch.Matrix.URL, ch.Matrix.RoomID, ch.Matrix.AccessToken))
		case config.ChannelTypeNtfy:
			senders = append(senders, notify.NewNtfy(client, ch.Name, ch.Ntfy.URL, ch.Ntfy.Topic, ch.Ntfy.Token))
		}
	}
	return senders
}

func buildRouting(cfg config.RoutingConfig) notify.Routing {
	routing := notify.Routing{Default: convertRouteRule(cfg.Default)}
	byCategory := make(map[notify.Category]*notify.Route, 7)
	for _, item := range []struct {
		rule     *config.RouteRule
		category notify.Category
	}{
		{category: notify.CategoryAudit, rule: cfg.Audit},
		{category: notify.CategoryLoad, rule: cfg.Load},
		{category: notify.CategoryDisk, rule: cfg.Disk},
		{category: notify.CategoryUnits, rule: cfg.Units},
		{category: notify.CategoryOOM, rule: cfg.OOM},
		{category: notify.CategoryReboot, rule: cfg.Reboot},
		{category: notify.CategoryHealthcheck, rule: cfg.Healthcheck},
	} {
		if converted := convertRouteRule(item.rule); converted != nil {
			byCategory[item.category] = converted
		}
	}
	if len(byCategory) > 0 {
		routing.ByCategory = byCategory
	}
	return routing
}

func convertRouteRule(rule *config.RouteRule) *notify.Route {
	if rule == nil {
		return nil
	}
	out := &notify.Route{
		Channels: rule.Channels,
		Fallback: rule.Fallback,
	}
	if rule.Escalate != nil {
		out.Escalate = &notify.Escalation{
			Channels: rule.Escalate.Channels,
			Window:   rule.Escalate.Window,
			After:    rule.Escalate.After,
		}
	}
	return out
}

type loadAlertGate struct {
	lastAlert time.Time
	base      time.Duration
	streak    int
}

func (g *loadAlertGate) allow(now time.Time) bool {
	if g.base <= 0 || g.lastAlert.IsZero() {
		return true
	}
	elapsed := now.Sub(g.lastAlert)
	return elapsed < 0 || elapsed >= g.delay()
}

func (g *loadAlertGate) delay() time.Duration {
	if g.base <= 0 {
		return 0
	}
	ceiling := max(g.base, maxLoadCooldown)
	delay := g.base
	for range min(max(g.streak-1, 0), maxLoadCooldownShift) {
		if delay > ceiling/2 {
			return ceiling
		}
		delay *= 2
	}
	return min(delay, ceiling)
}

func (g *loadAlertGate) recordSent(now time.Time) {
	if g.base <= 0 {
		return
	}
	g.lastAlert = now
	g.streak++
}

func (g *loadAlertGate) recordHealthy() {
	g.streak = 0
}

func watchLoad(ctx context.Context, monitor loadProbe, dispatcher *notify.Dispatcher, cooldown, housekeeping time.Duration, now func() time.Time, progress func()) {
	ticker := time.NewTicker(monitor.Interval())
	defer ticker.Stop()
	alive := time.NewTicker(housekeeping)
	defer alive.Stop()

	gate := loadAlertGate{base: cooldown}
	for {
		select {
		case <-ctx.Done():
			return
		case <-alive.C:
			progress()
		case <-ticker.C:
			checkLoad(ctx, monitor, dispatcher, &gate, now)
			progress()
		}
	}
}

func checkLoad(ctx context.Context, monitor loadProbe, dispatcher *notify.Dispatcher, gate *loadAlertGate, now func() time.Time) {
	overloaded, err := monitor.Overloaded()
	if err != nil {
		slog.Error("load check failed", "error", err)
		return
	}
	if !overloaded {
		gate.recordHealthy()
		return
	}

	currentTime := now()
	if !gate.allow(currentTime) {
		slog.Debug("high load alert suppressed by cooldown", "delay", gate.delay())
		return
	}

	slog.Warn("high load detected, building the report")
	message, err := monitor.Report(ctx)
	if err != nil {
		slog.Error("high load report failed", "error", err)
		return
	}
	if err := dispatcher.Send(ctx, *message); err != nil {
		slog.Error("high load notification failed", "error", err)
		return
	}
	gate.recordSent(now())
}

func mountPaths(disk config.DiskConfig) []string {
	paths := make([]string, 0, len(disk.Mounts))
	for _, mount := range disk.Mounts {
		paths = append(paths, mount.Path)
	}
	return paths
}

func watchDisk(ctx context.Context, monitor diskProbe, notifier notify.Notifier, now func() time.Time) {
	monitor.Check(ctx, notifier, now())

	ticker := time.NewTicker(monitor.Interval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			monitor.Check(ctx, notifier, now())
		}
	}
}

func watchUnits(ctx context.Context, monitor unitProbe, notifier notify.Notifier, now func() time.Time) {
	monitor.Check(ctx, notifier, now())

	ticker := time.NewTicker(monitor.Interval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			monitor.Check(ctx, notifier, now())
		}
	}
}
