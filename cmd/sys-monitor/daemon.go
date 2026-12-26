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
	"github.com/webstudiobond/sys-monitor/internal/ntp"
	"github.com/webstudiobond/sys-monitor/internal/oom"
	"github.com/webstudiobond/sys-monitor/internal/reboot"
	"github.com/webstudiobond/sys-monitor/internal/storage"
)

const (
	housekeepingInterval = 10 * time.Second
	progressStaleAfter   = 90 * time.Second
)

type loadProbe interface {
	Interval() time.Duration
	Overloaded() (bool, error)
	Report(ctx context.Context) (*notify.Message, error)
}

type periodicProbe interface {
	Interval() time.Duration
	Check(ctx context.Context, notifier notify.Notifier, now time.Time)
}

type diskProbe interface {
	periodicProbe
	HasAlerts() bool
}

type unitProbe interface {
	periodicProbe
	HasWatches() bool
}

type modeProbe interface {
	periodicProbe
	Active() bool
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

type kernelConsumers struct {
	Storage *storage.Settings
	OOM     *oom.Settings
}

func (c kernelConsumers) enabled() bool {
	return c.OOM != nil || c.Storage != nil
}

type environment struct {
	loadConfig       func(context.Context) (*config.Config, error)
	validateMounts   func([]string) error
	hiddenMounts     func([]string) ([]string, error)
	maskedMounts     func([]string) []string
	validateUnits    func(context.Context, []string) error
	inodeWarnings    func([]config.DiskMountConfig) []string
	newAudit         func(cmdexec.Runner, notify.Notifier, audit.Settings) auditRun
	newKernel        func(cmdexec.Runner, notify.Notifier, kernel.Settings, kernelConsumers) kernelRun
	newReboot        func(notify.Notifier, reboot.Settings) rebootRun
	newLoad          func(cmdexec.Runner, config.LoadConfig, []string, string) loadProbe
	newDisk          func(config.DiskConfig, string) diskProbe
	newUnits         func(cmdexec.Runner, config.UnitsConfig, string, string) unitProbe
	newModes         func(config.DiskConfig, string, string) modeProbe
	newNTP           func(config.NTPConfig, string) periodicProbe
	newPendingReboot func(config.RebootRequiredConfig, string, string) periodicProbe
	notify           func(context.Context, string) error
	watchdogInterval func() (time.Duration, error)
	now              func() time.Time
	queryClock       func(context.Context) (ntp.Status, error)
	senders          func(*config.Config) []notify.Sender
	runner           cmdexec.Runner
	statePath        string
	housekeeping     time.Duration
	staleAfter       time.Duration
}

func hostEnvironment(runner cmdexec.Runner) *environment {
	return &environment{
		loadConfig:     config.Load,
		validateMounts: load.ValidateMountPoints,
		hiddenMounts:   load.HiddenMountPoints,
		maskedMounts:   load.MaskedMountPaths,
		validateUnits: func(ctx context.Context, units []string) error {
			return load.ValidateWatchedUnits(ctx, runner, units)
		},
		inodeWarnings:    load.MountsWithoutInodes,
		newAudit:         defaultAuditMonitor,
		newKernel:        defaultKernelMonitor,
		newReboot:        defaultRebootMonitor,
		newLoad:          defaultLoadMonitor,
		newDisk:          defaultDiskMonitor,
		newUnits:         defaultUnitMonitor,
		newModes:         defaultMountModes,
		newNTP:           defaultNTPMonitor,
		newPendingReboot: defaultPendingRebootMonitor,
		notify:           sdNotify,
		watchdogInterval: watchdogInterval,
		now:              time.Now,
		queryClock:       ntp.QueryStatus,
		senders:          buildSenders,
		runner:           runner,
		statePath:        audit.DefaultStatePath,
		housekeeping:     housekeepingInterval,
		staleAfter:       progressStaleAfter,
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

func defaultMountModes(settings config.DiskConfig, server, statePath string) modeProbe {
	return load.NewMountModes(settings, server, statePath)
}

func defaultNTPMonitor(settings config.NTPConfig, server string) periodicProbe {
	return ntp.NewMonitor(ntp.Settings{
		ServerName:    server,
		CheckInterval: settings.CheckInterval,
		Grace:         settings.Grace,
		Cooldown:      settings.Cooldown,
	})
}

func defaultPendingRebootMonitor(settings config.RebootRequiredConfig, server, statePath string) periodicProbe {
	return reboot.NewPendingMonitor(reboot.PendingSettings{
		ServerName:    server,
		StatePath:     statePath,
		CheckInterval: settings.CheckInterval,
		Grace:         settings.Grace,
		Cooldown:      settings.Cooldown,
	})
}

func defaultAuditMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings audit.Settings) auditRun {
	return audit.NewMonitor(runner, notifier, settings)
}

func defaultKernelMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings kernel.Settings, consumers kernelConsumers) kernelRun {
	var sinks []kernel.Sink
	if consumers.OOM != nil {
		sinks = append(sinks, oom.NewSink(notifier, *consumers.OOM))
	}
	if consumers.Storage != nil {
		sinks = append(sinks, storage.NewSink(notifier, *consumers.Storage))
	}
	return kernel.NewMonitor(runner, notifier, settings, sinks...)
}

func kernelConsumersFor(settings *config.Config) kernelConsumers {
	var consumers kernelConsumers
	if settings.OOM.Enabled {
		consumers.OOM = &oom.Settings{ServerName: settings.ServerName, Window: settings.OOM.Window}
	}
	if settings.Storage.Enabled {
		consumers.Storage = &storage.Settings{
			ServerName: settings.ServerName,
			Burst:      settings.Storage.Burst,
			Cooldown:   settings.Storage.Cooldown,
		}
	}
	return consumers
}

func defaultRebootMonitor(notifier notify.Notifier, settings reboot.Settings) rebootRun {
	return reboot.NewMonitor(notifier, settings)
}

func runDaemon(ctx context.Context, env *environment) error {
	settings, err := env.loadConfig(ctx)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	dispatcher := notify.NewDispatcher(buildRouting(&settings.Routing), env.senders(settings)...)
	dispatcher.EnableRetries()
	slog.Info("sys-monitor started", "version", AppVersion, "server", settings.ServerName, "channels", dispatcher.Names())

	var rebootMonitor rebootRun
	if settings.Reboot.Enabled {
		rebootMonitor = env.newReboot(dispatcher, reboot.Settings{ServerName: settings.ServerName, StatePath: env.statePath})
		rebootMonitor.Observe()
	}

	var alive liveness
	var wg sync.WaitGroup
	disk, hidden := visibleDisk(settings.Disk, env)
	loadMonitor := env.newLoad(env.runner, settings.Load, mountPaths(disk), settings.ServerName)
	diskMonitor := env.newDisk(disk, settings.ServerName)
	unitMonitor := env.newUnits(env.runner, settings.Units, settings.ServerName, env.statePath)
	modeMonitor := env.newModes(disk, settings.ServerName, env.statePath)
	auditMonitor := env.newAudit(env.runner, dispatcher, audit.Settings{
		ServerName:   settings.ServerName,
		StatePath:    env.statePath,
		Whitelist:    settings.Audit.Whitelist,
		RepeatWindow: settings.Audit.RepeatWindow,
	})

	wg.Go(func() {
		dispatcher.RunRetries(ctx)
	})
	if len(hidden) > 0 {
		wg.Go(func() {
			announceHiddenMounts(ctx, dispatcher, settings.ServerName, hidden, env.now, defaultWaitFor)
		})
	}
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
			watchProbe(ctx, diskMonitor, dispatcher, env.now)
		})
	}
	if unitMonitor.HasWatches() {
		wg.Go(func() {
			watchProbe(ctx, unitMonitor, dispatcher, env.now)
		})
	}
	if modeMonitor.Active() {
		wg.Go(func() {
			watchProbe(ctx, modeMonitor, dispatcher, env.now)
		})
	}
	if settings.NTP.Enabled {
		clockMonitor := env.newNTP(settings.NTP, settings.ServerName)
		wg.Go(func() {
			watchProbe(ctx, clockMonitor, dispatcher, env.now)
		})
	}
	if settings.Reboot.Required.Enabled {
		pendingReboot := env.newPendingReboot(settings.Reboot.Required, settings.ServerName, env.statePath)
		wg.Go(func() {
			watchProbe(ctx, pendingReboot, dispatcher, env.now)
		})
	}
	wg.Go(func() {
		auditMonitor.Run(ctx, alive.touchAudit)
	})
	if consumers := kernelConsumersFor(settings); consumers.enabled() {
		kernelMonitor := env.newKernel(env.runner, dispatcher, kernel.Settings{
			ServerName: settings.ServerName,
			StatePath:  env.statePath,
		}, consumers)
		alive.requireKernel()
		wg.Go(func() {
			kernelMonitor.Run(ctx, alive.touchKernel)
		})
	}

	ping, err := env.watchdogInterval()
	if err != nil && !errors.Is(err, errNoWatchdog) {
		slog.Warn("systemd watchdog is unusable, watchdog pings are disabled", "error", err)
	}
	wg.Go(func() {
		runWatchdog(ctx, env.notify, ping, &alive, env.staleAfter)
	})

	if err := env.notify(ctx, "READY=1"); err != nil {
		slog.Warn("systemd could not be notified about readiness", "error", err)
	}

	<-ctx.Done()
	notifyStopping(ctx, notifyTimeout, env.notify)
	wg.Wait()
	return nil
}

func watchProbe(ctx context.Context, probe periodicProbe, notifier notify.Notifier, now func() time.Time) {
	interval := probe.Interval()
	if ctx.Err() != nil || interval <= 0 {
		return
	}
	probe.Check(ctx, notifier, now())

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe.Check(ctx, notifier, now())
		}
	}
}
