package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/audit"
	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/ntp"
	"github.com/webstudiobond/sys-monitor/internal/reboot"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const (
	lowEntropyToken = "1:A"
	testServerName  = "srv"
)

var errChannelDown = errors.New("notification channel is down")

var errSocketClosed = errors.New("notify socket is closed")

func testConfig() *config.Config {
	return &config.Config{
		ServerName: testServerName,
		Load:       testSettings(),
		Disk: config.DiskConfig{
			CheckInterval:     5 * time.Minute,
			Cooldown:          6 * time.Hour,
			EscalationStepPct: 5,
			Mounts:            []config.DiskMountConfig{{Path: "/"}},
			ReadOnly:          config.ReadOnlyConfig{Enabled: true, CheckInterval: 30 * time.Second},
		},
		Audit:  config.AuditConfig{RepeatWindow: 10 * time.Minute, Whitelist: []config.WhitelistRule{{User: "deploy"}}},
		OOM:    config.OOMConfig{Enabled: true, Window: 15 * time.Minute},
		Reboot: config.RebootConfig{Enabled: true},
		Storage: config.StorageConfig{
			Enabled:  true,
			Burst:    30 * time.Second,
			Cooldown: time.Hour,
		},
		Channels: []config.ChannelConfig{
			{
				Name: "ntfy-main",
				Type: config.ChannelTypeNtfy,
				Ntfy: config.NtfyConfig{URL: "https://ntfy.example.net", Topic: "alerts_example"},
			},
		},
	}
}

func failedConfigLoad(context.Context) (*config.Config, error) {
	return nil, errors.New("configuration is missing")
}

type fakeLoadProbe struct {
	overloadErr error
	reportErr   error
	server      string
	diskPaths   []string
	checks      atomic.Int32
	interval    time.Duration
	overloaded  bool
	reports     atomic.Int32
	settings    config.LoadConfig
}

type fakeDiskProbe struct {
	server    string
	mounts    []config.DiskMountConfig
	interval  time.Duration
	checks    atomic.Int32
	alertOn   bool
	hasAlerts bool
}

type fakeUnitProbe struct {
	server     string
	statePath  string
	watch      []string
	interval   time.Duration
	checks     atomic.Int32
	alertOn    bool
	hasWatches bool
}

type fakeModeProbe struct {
	server    string
	statePath string
	settings  config.DiskConfig
	interval  time.Duration
	checks    atomic.Int32
	alertOn   bool
	active    bool
}

type fakeNTPProbe struct {
	server   string
	settings config.NTPConfig
	interval time.Duration
	checks   atomic.Int32
	alertOn  bool
}

type fakePendingRebootProbe struct {
	server    string
	statePath string
	settings  config.RebootRequiredConfig
	interval  time.Duration
	checks    atomic.Int32
	alertOn   bool
}

func (p *fakePendingRebootProbe) Interval() time.Duration {
	return p.interval
}

func (p *fakePendingRebootProbe) Check(ctx context.Context, notifier notify.Notifier, _ time.Time) {
	p.checks.Add(1)
	if !p.alertOn || notifier == nil {
		return
	}
	if err := notifier.Send(ctx, notify.Message{Category: notify.CategoryReboot, Title: "🔁 Reboot Required: " + p.server, Body: "Installed Kernel: 7.0.0-56-generic"}); err != nil {
		return
	}
}

func (p *fakeNTPProbe) Interval() time.Duration {
	return p.interval
}

func (p *fakeNTPProbe) Check(ctx context.Context, notifier notify.Notifier, _ time.Time) {
	p.checks.Add(1)
	if !p.alertOn || notifier == nil {
		return
	}
	if err := notifier.Send(ctx, notify.Message{Category: notify.CategoryNTP, Title: "🕐 Clock Unsynchronized: " + p.server, Body: "NTP Client: enabled, not synchronized"}); err != nil {
		return
	}
}

func (p *fakeModeProbe) Interval() time.Duration {
	return p.interval
}

func (p *fakeModeProbe) Active() bool {
	return p.active
}

func (p *fakeModeProbe) Check(ctx context.Context, notifier notify.Notifier, _ time.Time) {
	p.checks.Add(1)
	if !p.alertOn || notifier == nil {
		return
	}
	if err := notifier.Send(ctx, notify.Message{Category: notify.CategoryStorage, Title: "🔒 Read-Only Filesystem: " + p.server, Body: "Mount: /srv/backup"}); err != nil {
		return
	}
}

func (p *fakeUnitProbe) Interval() time.Duration {
	return p.interval
}

func (p *fakeUnitProbe) HasWatches() bool {
	return p.hasWatches
}

func (p *fakeUnitProbe) Check(ctx context.Context, notifier notify.Notifier, _ time.Time) {
	p.checks.Add(1)
	if !p.alertOn || notifier == nil {
		return
	}
	if err := notifier.Send(ctx, notify.Message{Category: notify.CategoryUnits, Title: "🚨 Unit Failed: " + p.server, Body: "Unit: bro-full.service"}); err != nil {
		return
	}
}

func (p *fakeDiskProbe) Interval() time.Duration {
	return p.interval
}

func (p *fakeDiskProbe) HasAlerts() bool {
	return p.hasAlerts
}

func (p *fakeDiskProbe) Check(ctx context.Context, notifier notify.Notifier, _ time.Time) {
	p.checks.Add(1)
	if !p.alertOn || notifier == nil {
		return
	}
	if err := notifier.Send(ctx, notify.Message{Category: notify.CategoryDisk, Title: "💾 Low Disk Space: " + p.server, Body: "Usage: 90%"}); err != nil {
		return
	}
}

func (p *fakeLoadProbe) Interval() time.Duration {
	return p.interval
}

func (p *fakeLoadProbe) Overloaded() (bool, error) {
	p.checks.Add(1)
	return p.overloaded, p.overloadErr
}

func (p *fakeLoadProbe) Report(context.Context) (*notify.Message, error) {
	p.reports.Add(1)
	if p.reportErr != nil {
		return nil, p.reportErr
	}
	return &notify.Message{Title: "💥 High Load: " + p.server, Body: "Load Avg: 9.00, 8.00, 7.00"}, nil
}

func testSettings() config.LoadConfig {
	return config.LoadConfig{CheckInterval: 25 * time.Second, Cooldown: time.Minute, Threshold: 4.5}
}

type fakeAuditRun struct {
	started  chan struct{}
	notifier notify.Notifier
	settings audit.Settings
	progress bool
}

func (a *fakeAuditRun) Run(ctx context.Context, progress func()) {
	if a.progress {
		progress()
	}
	close(a.started)
	<-ctx.Done()
}

type heldAuditRun struct {
	release chan struct{}
}

func (a *heldAuditRun) Run(ctx context.Context, progress func()) {
	progress()
	<-ctx.Done()
	<-a.release
}

func auditFactory(run auditRun) func(cmdexec.Runner, notify.Notifier, audit.Settings) auditRun {
	return func(cmdexec.Runner, notify.Notifier, audit.Settings) auditRun { return run }
}

type fakeKernelRun struct {
	started   chan struct{}
	notifier  notify.Notifier
	consumers kernelConsumers
	settings  kernel.Settings
	progress  bool
}

func (k *fakeKernelRun) Run(ctx context.Context, progress func()) {
	if k.progress {
		progress()
	}
	close(k.started)
	<-ctx.Done()
}

type fakeRebootRun struct {
	started   chan struct{}
	monitors  chan struct{}
	notifier  notify.Notifier
	settings  reboot.Settings
	observed  atomic.Bool
	premature atomic.Bool
}

func (r *fakeRebootRun) Observe() {
	r.observed.Store(true)
	select {
	case <-r.monitors:
		r.premature.Store(true)
	default:
	}
}

func (r *fakeRebootRun) Run(ctx context.Context) {
	close(r.started)
	<-ctx.Done()
}

func noWatchdog() (time.Duration, error) {
	return 0, errNoWatchdog
}

func fastWatchdog() (time.Duration, error) {
	return 5 * time.Millisecond, nil
}

type streamRunner struct {
	lines    []string
	sessions atomic.Int32
}

func (r *streamRunner) Run(ctx context.Context, spec *cmdexec.Spec) error {
	r.sessions.Add(1)
	for _, line := range r.lines {
		if _, err := fmt.Fprintln(spec.Stdout, line); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func (r *streamRunner) Output(context.Context, *cmdexec.Spec) ([]byte, error) {
	return nil, errors.New("the kernel monitor never captures journal output")
}

func journalJSON(t *testing.T, cursor string, at time.Time, message string) string {
	t.Helper()

	return `{"__CURSOR":` + strconv.Quote(cursor) + `,"__REALTIME_TIMESTAMP":"` + strconv.FormatInt(at.UnixMicro(), 10) + `","MESSAGE":` + strconv.Quote(message) + `}`
}

type loadedUnitsRunner struct{}

func (loadedUnitsRunner) Run(context.Context, *cmdexec.Spec) error {
	return nil
}

func (loadedUnitsRunner) Output(context.Context, *cmdexec.Spec) ([]byte, error) {
	return []byte("LoadState=loaded\n"), nil
}

type recordingSender struct {
	sent     chan notify.Message
	failures atomic.Int32
}

func newRecordingSender() *recordingSender {
	return &recordingSender{sent: make(chan notify.Message, 16)}
}

func (s *recordingSender) Name() string {
	return "recording"
}

func (s *recordingSender) Send(_ context.Context, message notify.Message) error {
	if s.failures.Load() > 0 {
		s.failures.Add(-1)
		return errChannelDown
	}
	s.sent <- message
	return nil
}

func (s *recordingSender) await(t *testing.T) notify.Message {
	t.Helper()

	select {
	case message := <-s.sent:
		return message
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a notification")
		return notify.Message{}
	}
}

func (s *recordingSender) expectSilence(t *testing.T) {
	t.Helper()

	select {
	case message := <-s.sent:
		t.Fatalf("expected no notification, got %q", message.Title)
	case <-time.After(100 * time.Millisecond):
	}
}

type contextSender struct {
	onSend func(context.Context, notify.Message) error
}

func (*contextSender) Name() string {
	return "context"
}

func (s *contextSender) Send(ctx context.Context, message notify.Message) error {
	return s.onSend(ctx, message)
}

type notifyRecorder struct {
	err    error
	seen   chan string
	states []string
	mu     sync.Mutex
}

func newNotifyRecorder() *notifyRecorder {
	return &notifyRecorder{seen: make(chan string, 16)}
}

func (r *notifyRecorder) notify(_ context.Context, current string) error {
	r.mu.Lock()
	r.states = append(r.states, current)
	r.mu.Unlock()

	select {
	case r.seen <- current:
	default:
	}
	return r.err
}

func (r *notifyRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.states...)
}

func (r *notifyRecorder) await(t *testing.T, want string) {
	t.Helper()

	deadline := time.After(5 * time.Second)
	for {
		select {
		case current := <-r.seen:
			if current == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for the %q notification, got %v", want, r.recorded())
		}
	}
}

type testRig struct {
	env     *environment
	load    *fakeLoadProbe
	disk    *fakeDiskProbe
	units   *fakeUnitProbe
	modes   *fakeModeProbe
	ntp     *fakeNTPProbe
	pending *fakePendingRebootProbe
	audit   *fakeAuditRun
	kernel  *fakeKernelRun
	reboot  *fakeRebootRun
	notify  *notifyRecorder
	sender  *recordingSender
}

func newTestRig(t *testing.T, settings *config.Config) *testRig {
	t.Helper()

	rig := &testRig{
		load:    &fakeLoadProbe{interval: 5 * time.Millisecond},
		disk:    &fakeDiskProbe{interval: 5 * time.Millisecond},
		units:   &fakeUnitProbe{interval: 5 * time.Millisecond},
		modes:   &fakeModeProbe{interval: 5 * time.Millisecond},
		ntp:     &fakeNTPProbe{interval: 5 * time.Millisecond},
		pending: &fakePendingRebootProbe{interval: 5 * time.Millisecond},
		audit:   &fakeAuditRun{started: make(chan struct{}), progress: true},
		kernel:  &fakeKernelRun{started: make(chan struct{}), progress: true},
		notify:  newNotifyRecorder(),
		sender:  newRecordingSender(),
	}
	rig.reboot = &fakeRebootRun{started: make(chan struct{}), monitors: rig.audit.started}
	rig.env = &environment{
		loadConfig: func(context.Context) (*config.Config, error) {
			return settings, nil
		},
		validateMounts: func([]string) error {
			return nil
		},
		hiddenMounts: func([]string) ([]string, error) {
			return nil, nil
		},
		maskedMounts: func([]string) []string {
			return nil
		},
		validateUnits: func(context.Context, []string) error {
			return nil
		},
		inodeWarnings: func([]config.DiskMountConfig) []string {
			return nil
		},
		newAudit: func(_ cmdexec.Runner, notifier notify.Notifier, current audit.Settings) auditRun {
			rig.audit.notifier = notifier
			rig.audit.settings = current
			return rig.audit
		},
		newKernel: func(_ cmdexec.Runner, notifier notify.Notifier, current kernel.Settings, consumers kernelConsumers) kernelRun {
			rig.kernel.notifier = notifier
			rig.kernel.settings = current
			rig.kernel.consumers = consumers
			return rig.kernel
		},
		newReboot: func(notifier notify.Notifier, current reboot.Settings) rebootRun {
			rig.reboot.notifier = notifier
			rig.reboot.settings = current
			return rig.reboot
		},
		newLoad: func(_ cmdexec.Runner, current config.LoadConfig, diskPaths []string, server string) loadProbe {
			rig.load.settings = current
			rig.load.diskPaths = diskPaths
			rig.load.server = server
			return rig.load
		},
		newDisk: func(current config.DiskConfig, server string) diskProbe {
			rig.disk.mounts = current.Mounts
			rig.disk.server = server
			for _, mount := range current.Mounts {
				if mount.AlertsEnabled() {
					rig.disk.hasAlerts = true
					break
				}
			}
			return rig.disk
		},
		newUnits: func(_ cmdexec.Runner, current config.UnitsConfig, server, statePath string) unitProbe {
			rig.units.watch = current.Watch
			rig.units.server = server
			rig.units.statePath = statePath
			rig.units.hasWatches = len(current.Watch) > 0
			return rig.units
		},
		newModes: func(current config.DiskConfig, server, statePath string) modeProbe {
			rig.modes.settings = current
			rig.modes.server = server
			rig.modes.statePath = statePath
			for _, mount := range current.Mounts {
				if !mount.ReadOnly {
					rig.modes.active = true
					break
				}
			}
			rig.modes.active = rig.modes.active && current.ReadOnly.Enabled
			return rig.modes
		},
		newNTP: func(current config.NTPConfig, server string) periodicProbe {
			rig.ntp.settings = current
			rig.ntp.server = server
			return rig.ntp
		},
		newPendingReboot: func(current config.RebootRequiredConfig, server, statePath string) periodicProbe {
			rig.pending.settings = current
			rig.pending.server = server
			rig.pending.statePath = statePath
			return rig.pending
		},
		notify:           rig.notify.notify,
		watchdogInterval: noWatchdog,
		now:              time.Now,
		queryClock: func(context.Context) (ntp.Status, error) {
			return ntp.Status{Synchronized: true}, nil
		},
		senders:      func(*config.Config) []notify.Sender { return []notify.Sender{rig.sender} },
		statePath:    filepath.Join(t.TempDir(), "state.json"),
		housekeeping: 5 * time.Millisecond,
		staleAfter:   time.Minute,
	}
	return rig
}

func (r *testRig) runUntilCanceled(t *testing.T) func(*testing.T) {
	t.Helper()

	return r.runUntilFlagged(t, "--daemon")
}

func (r *testRig) runUntilFlagged(t *testing.T, flag string) func(*testing.T) {
	t.Helper()

	return startLoop(t, "daemon", func(ctx context.Context) {
		if err := run(ctx, []string{flag}, io.Discard, io.Discard, r.env); err != nil {
			t.Errorf("run returned %v", err)
		}
	})
}

func (r *testRig) seedState(t *testing.T, savedAt time.Time) {
	t.Helper()

	if err := state.Save(r.env.statePath, &state.State{SavedAt: savedAt}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func startLoop(t *testing.T, name string, run func(context.Context)) func(*testing.T) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		run(ctx)
		close(done)
	}()
	stop := func(t *testing.T) {
		t.Helper()

		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for the %s to stop", name)
		}
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("timed out waiting for the %s to stop", name)
		}
	})
	return stop
}

func startLoadLoop(t *testing.T, probe *fakeLoadProbe, sender *recordingSender, cooldown time.Duration, progress func()) {
	t.Helper()

	startLoop(t, "load loop", func(ctx context.Context) {
		watchLoad(ctx, probe, notify.NewDispatcher(notify.Routing{}, sender), cooldown, 5*time.Millisecond, time.Now, progress)
	})
}

func startWatchdog(t *testing.T, interval time.Duration, alive *liveness, notifyState func(context.Context, string) error) {
	t.Helper()

	startLoop(t, "watchdog", func(ctx context.Context) {
		runWatchdog(ctx, notifyState, interval, alive, time.Minute)
	})
}

func awaitChecks(t *testing.T, counts *atomic.Int32, want int32) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for counts.Load() < want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := counts.Load(); got < want {
		t.Fatalf("timed out waiting for %d checks, got %d", want, got)
	}
}

func assertSystemdHandshake(t *testing.T, rig *testRig, stop func(*testing.T)) {
	t.Helper()

	stop(t)
	if got, want := rig.notify.recorded(), []string{"READY=1", "STOPPING=1"}; !slices.Equal(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

func assertOutcome[T comparable](t *testing.T, got T, err error, want T, wantErr string) {
	t.Helper()

	switch {
	case wantErr != "":
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("expected %q, got %v", wantErr, err)
		}
	case err != nil:
		t.Fatalf("unexpected error: %v", err)
	case got != want:
		t.Fatalf("expected %v, got %v", want, got)
	}
}

func captureLogs(t *testing.T) *syncedBuffer {
	t.Helper()

	logs := &syncedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
	})
	return logs
}

type syncedBuffer struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (b *syncedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(data)
}

func (b *syncedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) {
	return 0, errors.New("stderr is closed")
}

func captureOutput(t *testing.T, run func(io.Writer) error) string {
	t.Helper()

	var out strings.Builder
	if err := run(&out); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return out.String()
}
