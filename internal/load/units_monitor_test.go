package load

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

type unitRunnerStub struct {
	showOut map[string]string
	showErr map[string]error
	logsOut map[string]string
	logsErr map[string]error
	specs   []*cmdexec.Spec
}

func (r *unitRunnerStub) Run(context.Context, *cmdexec.Spec) error {
	return nil
}

func (r *unitRunnerStub) Output(_ context.Context, spec *cmdexec.Spec) ([]byte, error) {
	r.specs = append(r.specs, spec)
	switch spec.Name {
	case cmdexec.BinSystemctl:
		if len(spec.Args) == 0 {
			return nil, errors.New("unexpected empty systemctl args")
		}
		unit := spec.Args[len(spec.Args)-1]
		if err := r.showErr[unit]; err != nil {
			return nil, err
		}
		return []byte(r.showOut[unit]), nil
	case cmdexec.BinJournalctl:
		if len(spec.Args) == 0 {
			return nil, errors.New("unexpected empty journalctl args")
		}
		match := spec.Args[0]
		if err := r.logsErr[match]; err != nil {
			return nil, err
		}
		return []byte(r.logsOut[match]), nil
	default:
		return nil, errors.New("unexpected command")
	}
}

type cancelingRunner struct {
	*unitRunnerStub
	cancel context.CancelFunc
}

func (r *cancelingRunner) Output(ctx context.Context, spec *cmdexec.Spec) ([]byte, error) {
	r.cancel()
	return r.unitRunnerStub.Output(ctx, spec)
}

func TestValidateWatchedUnitsChecksLoadState(t *testing.T) {
	t.Parallel()

	healthy := &unitRunnerStub{
		showOut: map[string]string{
			"check-ok-a.service": "LoadState=loaded\n",
			"check-ok-b.service": "LoadState=loaded\n",
		},
	}

	if err := validateWatchedUnits(t.Context(), healthy, []string{"check-ok-a.service", "check-ok-b.service"}); err != nil {
		t.Fatalf("expected valid watched units, got %v", err)
	}

	cases := []struct {
		name    string
		unit    string
		showOut string
		showErr error
		wantErr string
	}{
		{name: "not found", unit: "typo.service", showOut: "LoadState=not-found\n", wantErr: "LoadState=not-found"},
		{name: "load error", unit: "broken.service", showOut: "LoadState=error\n", wantErr: "LoadState=error"},
		{name: "empty load state", unit: "empty.service", wantErr: "LoadState="},
		{name: "runner failure", unit: "cmderr.service", showErr: errors.New("dbus timeout"), wantErr: "dbus timeout"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runner := &unitRunnerStub{
				showOut: map[string]string{tc.unit: tc.showOut},
				showErr: map[string]error{tc.unit: tc.showErr},
			}
			err := validateWatchedUnits(t.Context(), runner, []string{tc.unit})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	if err := validateWatchedUnits(t.Context(), nil, []string{"nil-runner.service"}); err == nil {
		t.Fatal("expected nil runner error")
	}
}

func TestValidateWatchedUnitsChecksPlatform(t *testing.T) {
	prevIsLinux := isLinux
	t.Cleanup(func() { isLinux = prevIsLinux })

	runner := &unitRunnerStub{
		showOut: map[string]string{
			"platform-ok.service":      "ActiveState=active\nLoadState=loaded\n",
			"platform-missing.service": "LoadState=not-found\n",
		},
	}

	if err := ValidateWatchedUnits(t.Context(), nil, nil); err != nil {
		t.Fatalf("expected empty units to skip validation, got %v", err)
	}

	isLinux = func() bool { return false }
	if err := ValidateWatchedUnits(t.Context(), runner, []string{"unverified.service"}); err != nil {
		t.Fatalf("expected validation to skip off Linux, got %v", err)
	}

	isLinux = func() bool { return true }
	if err := ValidateWatchedUnits(t.Context(), runner, []string{"platform-ok.service"}); err != nil {
		t.Fatalf("expected valid unit on Linux, got %v", err)
	}
	if err := ValidateWatchedUnits(t.Context(), runner, []string{"platform-missing.service"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing unit failure on Linux, got %v", err)
	}
}

func TestUnitMonitorAlertsOnceAndPersistsAcrossRestart(t *testing.T) {
	t.Parallel()

	statePath := filepath.Join(t.TempDir(), "state.json")
	savedAt := time.Date(2026, time.July, 10, 9, 0, 0, 0, time.UTC)
	if err := state.Save(statePath, &state.State{Cursor: "cursor-persist", SavedAt: savedAt}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	runner := &unitRunnerStub{
		showOut: map[string]string{
			"job-fail.service": strings.Join([]string{
				"LoadState=loaded",
				"ActiveState=failed",
				"SubState=failed",
				"Result=exit-code",
				"ExecMainStatus=1",
				"InvocationID=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"StateChangeTimestamp=Wed 2026-07-10 09:05:00 UTC",
			}, "\n"),
			"healthy-app.service": "LoadState=loaded\nActiveState=active\nSubState=running\nResult=success\nExecMainStatus=0\n",
		},
		logsOut: map[string]string{
			"_SYSTEMD_INVOCATION_ID=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": "[backup-error] stack=wp-alpha\x1b[31m err=boom\n\nerror: execute backup: wp-alpha\n",
		},
	}

	cfg := config.UnitsConfig{
		CheckInterval: 45 * time.Second,
		Watch:         []string{"job-fail.service", "healthy-app.service"},
	}
	monitor := NewUnitMonitor(runner, cfg, "srv.example.com", statePath)
	if monitor.Interval() != 45*time.Second || !monitor.HasWatches() {
		t.Fatalf("unexpected monitor metadata: interval=%s hasWatches=%v", monitor.Interval(), monitor.HasWatches())
	}

	sink := &recordedNotifier{}
	now := time.Date(2026, time.July, 10, 9, 6, 0, 0, time.UTC)
	monitor.Check(t.Context(), sink, now)
	if len(sink.msgs) != 1 {
		t.Fatalf("expected 1 alert on initial failure, got %d", len(sink.msgs))
	}

	msg := sink.msgs[0]
	if msg.Category != notify.CategoryUnits || msg.Title != "🚨 Unit Failed: srv.example.com" {
		t.Fatalf("unexpected alert header: %+v", msg)
	}
	for _, want := range []string{
		"Unit: job-fail.service",
		"State: failed (failed)",
		"Result: exit-code, exit code 1",
		"Failed At: Wed 2026-07-10 09:05:00 UTC",
		`[backup-error] stack=wp-alpha\x1b[31m err=boom`,
		"error: execute backup: wp-alpha",
	} {
		if !strings.Contains(msg.Body, want) {
			t.Fatalf("expected %q in body:\n%s", want, msg.Body)
		}
	}

	monitor.Check(t.Context(), sink, now.Add(time.Minute))
	restarted := NewUnitMonitor(runner, cfg, "srv.example.com", statePath)
	restarted.Check(t.Context(), sink, now.Add(2*time.Minute))
	if len(sink.msgs) != 1 {
		t.Fatalf("expected duplicate failure suppression in memory and across restart, got %d", len(sink.msgs))
	}

	persisted, err := state.Load(statePath)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if persisted.Cursor != "cursor-persist" || !persisted.SavedAt.Equal(savedAt) ||
		persisted.FailedUnits["job-fail.service"] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("unexpected persisted state: %+v", persisted)
	}
}

func TestUnitMonitorClearsStateOnRecoveryAndAlertsNewFailure(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		unit string
	}{
		{unit: "recover-job.service"},
	} {
		statePath := filepath.Join(t.TempDir(), "state.json")
		savedAt := time.Date(2026, time.July, 10, 9, 0, 0, 0, time.UTC)
		if err := state.Save(statePath, &state.State{
			Cursor:      "cursor-recover",
			SavedAt:     savedAt,
			FailedUnits: map[string]string{tc.unit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		}); err != nil {
			t.Fatalf("seed state: %v", err)
		}

		runner := &unitRunnerStub{
			showOut: map[string]string{
				tc.unit: "LoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\n",
			},
			logsOut: map[string]string{
				"_SYSTEMD_INVOCATION_ID=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb": "second failure line\n",
			},
		}

		cfg := config.UnitsConfig{CheckInterval: time.Minute, Watch: []string{tc.unit}}
		monitor := NewUnitMonitor(runner, cfg, "srv.example.net", statePath)
		sink := &recordedNotifier{}
		now := time.Date(2026, time.July, 10, 9, 10, 0, 0, time.UTC)

		monitor.Check(t.Context(), sink, now)
		if len(sink.msgs) != 0 {
			t.Fatalf("expected no alert on recovery, got %+v", sink.msgs)
		}
		recovered, err := state.Load(statePath)
		if err != nil {
			t.Fatalf("load recovered state: %v", err)
		}
		if len(recovered.FailedUnits) != 0 || recovered.Cursor != "cursor-recover" {
			t.Fatalf("expected failed unit entry to clear on recovery while preserving cursor, got %+v", recovered)
		}

		runner.showOut[tc.unit] = "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=2\nInvocationID=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"
		monitor.Check(t.Context(), sink, now.Add(time.Minute))
		if len(sink.msgs) != 1 || !strings.Contains(sink.msgs[0].Body, "second failure line") {
			t.Fatalf("expected new invocation after recovery to trigger alert, got %+v", sink.msgs)
		}
	}
}

func TestUnitMonitorHandlesEdgeCasesAndErrors(t *testing.T) {
	t.Parallel()

	emptyMonitor := NewUnitMonitor(&unitRunnerStub{}, config.UnitsConfig{}, "srv.example.com", "")
	if emptyMonitor.HasWatches() {
		t.Fatal("expected HasWatches to be false when watch list is empty")
	}

	longLine := strings.Repeat("x", maxUnitLineBytes+40)
	var longLog strings.Builder
	for range 10 {
		longLog.WriteString(longLine)
		longLog.WriteByte('\n')
	}

	runner := &unitRunnerStub{
		showOut: map[string]string{
			"no-id.service":     "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=timeout\nInvocationID=00000000000000000000000000000000\nStateChangeTimestamp=2026-07-10\n",
			"bad-id.service":    "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=signal\nInvocationID=not-hex!\n",
			"nolog.service":     "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nInvocationID=11111111111111111111111111111111\n",
			"truncated.service": "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nInvocationID=22222222222222222222222222222222\n",
		},
		showErr: map[string]error{
			"probe-err.service": errors.New("systemctl unavailable"),
		},
		logsErr: map[string]error{
			"_SYSTEMD_INVOCATION_ID=11111111111111111111111111111111": errors.New("journal unreadable"),
		},
		logsOut: map[string]string{
			"_SYSTEMD_INVOCATION_ID=22222222222222222222222222222222": longLog.String(),
		},
	}

	cfg := config.UnitsConfig{
		CheckInterval: time.Minute,
		Watch:         []string{"probe-err.service", "no-id.service", "bad-id.service", "nolog.service", "truncated.service"},
	}
	monitor := NewUnitMonitor(runner, cfg, "srv.example.com", "")
	sink := &recordedNotifier{err: errors.New("channel offline")}
	now := time.Date(2026, time.July, 10, 10, 0, 0, 0, time.UTC)

	monitor.Check(t.Context(), sink, now)
	if len(monitor.reported) != 0 {
		t.Fatalf("expected failed Send not to record failures, got %+v", monitor.reported)
	}

	sink.err = nil
	runner.specs = nil
	monitor.Check(t.Context(), sink, now.Add(time.Minute))
	if len(sink.msgs) != 4 {
		t.Fatalf("expected 4 alerts after delivery recovery, got %d", len(sink.msgs))
	}
	for _, spec := range runner.specs {
		if spec.Name == cmdexec.BinJournalctl && (strings.Contains(spec.Args[0], "00000000") || strings.Contains(spec.Args[0], "not-hex")) {
			t.Fatalf("invalid or all-zero invocation ID must not query journalctl: %v", spec.Args)
		}
	}

	truncatedBody := sink.msgs[3].Body
	if len(truncatedBody) > maxUnitLogBytes+200 {
		t.Fatalf("expected sanitized logs to stay bounded, got body length %d", len(truncatedBody))
	}
}

func TestUnitMonitorCheckSkipsEmptyWatchListAndMissingRunner(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		runner cmdexec.Runner
		watch  []string
	}{
		{name: "empty watch list", runner: &unitRunnerStub{}},
		{name: "missing runner", watch: []string{"uninspected.service"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			monitor := NewUnitMonitor(tc.runner, config.UnitsConfig{Watch: tc.watch}, "srv.example.org", filepath.Join(t.TempDir(), "state.json"))
			monitor.Check(t.Context(), &recordedNotifier{}, time.Date(2026, time.July, 10, 9, 0, 0, 0, time.UTC))

			if monitor.loaded {
				t.Fatal("expected the check to stop before touching the state")
			}
			if runner, ok := tc.runner.(*unitRunnerStub); ok && len(runner.specs) != 0 {
				t.Fatalf("expected no unit inspection, got %+v", runner.specs)
			}
		})
	}
}

func TestUnitMonitorCheckStopsWhenContextIsCanceled(t *testing.T) {
	t.Parallel()

	statePath := filepath.Join(t.TempDir(), "state.json")
	runner := &unitRunnerStub{
		showOut: map[string]string{
			"first.service":  "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nInvocationID=dddddddddddddddddddddddddddddddd\n",
			"second.service": "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nInvocationID=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee\n",
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	monitor := NewUnitMonitor(&cancelingRunner{unitRunnerStub: runner, cancel: cancel}, config.UnitsConfig{
		Watch: []string{"first.service", "second.service"},
	}, "srv.example.org", statePath)
	sink := &recordedNotifier{}

	monitor.Check(ctx, sink, time.Date(2026, time.July, 10, 9, 0, 0, 0, time.UTC))

	if len(sink.msgs) != 1 || !strings.Contains(sink.msgs[0].Body, "Unit: first.service") {
		t.Fatalf("expected only the first unit to be inspected before the cancellation, got %+v", sink.msgs)
	}
	inspected := 0
	for _, spec := range runner.specs {
		if spec.Name == cmdexec.BinSystemctl {
			inspected++
		}
	}
	if inspected != 1 {
		t.Fatalf("expected the canceled check to inspect a single unit, got %d systemctl calls", inspected)
	}
	saved, err := state.Load(statePath)
	if err != nil || saved.FailedUnits["first.service"] != "dddddddddddddddddddddddddddddddd" {
		t.Fatalf("expected the inspected unit to be persisted despite the cancellation, got %+v, %v", saved, err)
	}
}

func TestUnitMonitorRetriesPersistingStateAfterFailure(t *testing.T) {
	t.Parallel()

	validPath := filepath.Join(t.TempDir(), "state.json")
	runner := &unitRunnerStub{
		showOut: map[string]string{
			"retry.service": "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nInvocationID=dddddddddddddddddddddddddddddddd\n",
		},
	}
	monitor := NewUnitMonitor(runner, config.UnitsConfig{Watch: []string{"retry.service"}}, "srv.example.org", blockedStatePath(t))
	sink := &recordedNotifier{}
	now := time.Date(2026, time.July, 10, 9, 0, 0, 0, time.UTC)

	monitor.Check(t.Context(), sink, now)
	if len(sink.msgs) != 1 || !monitor.dirty {
		t.Fatalf("expected monitoring to continue with the failed persistence keeping the monitor dirty, got %+v, dirty=%v", sink.msgs, monitor.dirty)
	}

	monitor.statePath = validPath
	monitor.Check(t.Context(), sink, now.Add(time.Minute))
	if len(sink.msgs) != 1 || monitor.dirty {
		t.Fatalf("expected the pending state to be retried without a new alert, got %+v, dirty=%v", sink.msgs, monitor.dirty)
	}
	saved, err := state.Load(validPath)
	if err != nil || saved.FailedUnits["retry.service"] != "dddddddddddddddddddddddddddddddd" {
		t.Fatalf("expected the retried state to be persisted, got %+v, %v", saved, err)
	}
}

func TestIsValidInvocationID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		id   string
		want bool
	}{
		{name: "thirty two hex digits", id: "0123456789abcdef0123456789abcdef", want: true},
		{name: "uppercase hex digits", id: "0123456789ABCDEF", want: true},
		{name: "shortest valid length", id: "0000000000000001", want: true},
		{name: "longest valid length", id: strings.Repeat("f", maxInvocationIDLen), want: true},
		{name: "too short", id: "0123456789abcde"},
		{name: "too long", id: strings.Repeat("a", maxInvocationIDLen+1)},
		{name: "all zeros", id: "0000000000000000"},
		{name: "absent identifier", id: ""},
		{name: "letter outside the hexadecimal range", id: "0123456789abcdeg"},
		{name: "separator inside the identifier", id: "0123456789abcde-"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := isValidInvocationID(tc.id); got != tc.want {
				t.Fatalf("isValidInvocationID(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}

func TestUnitMonitorRetriesTransientLoadAndPersist(t *testing.T) {
	logs := useRecordedLog(t)

	watch := []string{"transient-a.service", "transient-b.service"}
	runner := &unitRunnerStub{
		showOut: map[string]string{
			watch[0]: "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nInvocationID=12121212121212121212121212121212\n",
			watch[1]: "LoadState=loaded\nActiveState=active\nSubState=running\nResult=success\n",
		},
	}
	monitor := NewUnitMonitor(runner, config.UnitsConfig{
		Watch: watch,
	}, "srv.example.org", filepath.Join(t.TempDir(), "state.json"))

	saved := state.State{
		FailedUnits: map[string]string{
			watch[0]:            "99999999999999999999999999999999",
			watch[1]:            "34343434343434343434343434343434",
			"unwatched.service": "56565656565656565656565656565656",
		},
	}
	loadErr := errors.New("temporary read failure")
	persistErr := errors.New("temporary write failure")
	monitor.load = func(string) (state.State, error) {
		return saved, loadErr
	}
	monitor.persist = func(_ string, mutate func(*state.State)) error {
		if persistErr != nil {
			return persistErr
		}
		mutate(&saved)
		return nil
	}

	sink := &recordedNotifier{}
	now := time.Date(2026, time.July, 10, 11, 0, 0, 0, time.UTC)
	monitor.Check(t.Context(), sink, now)
	monitor.Check(t.Context(), sink, now.Add(time.Minute))
	if monitor.loaded || !monitor.dirty || len(sink.msgs) != 1 {
		t.Fatalf("expected unloaded dirty state after single alert, got loaded=%v dirty=%v msgs=%d", monitor.loaded, monitor.dirty, len(sink.msgs))
	}
	if got := strings.Count(logs.String(), "watched unit state could not be loaded"); got != 1 {
		t.Fatalf("expected a single warn log for repeated load errors, got %d in %q", got, logs.String())
	}
	if got := strings.Count(logs.String(), "watched unit state cannot be saved"); got != 1 {
		t.Fatalf("expected a single error log for repeated save errors, got %d in %q", got, logs.String())
	}

	loadErr = nil
	persistErr = nil
	runner.showOut[watch[1]] = "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nInvocationID=34343434343434343434343434343434\n"
	monitor.Check(t.Context(), sink, now.Add(2*time.Minute))
	if !monitor.loaded || monitor.dirty {
		t.Fatalf("expected monitor to load and clear dirty state, got loaded=%v dirty=%v", monitor.loaded, monitor.dirty)
	}
	if len(sink.msgs) != 1 {
		t.Fatalf("expected saved failure key to suppress duplicate alert for %s, got %+v", watch[1], sink.msgs)
	}
	if len(saved.FailedUnits) != 2 ||
		saved.FailedUnits[watch[0]] != "12121212121212121212121212121212" ||
		saved.FailedUnits[watch[1]] != "34343434343434343434343434343434" {
		t.Fatalf("expected flushed state to union observed and saved failures, got %+v", saved.FailedUnits)
	}
	if !strings.Contains(logs.String(), "watched unit state saved after previous write failure") {
		t.Fatalf("expected recovery info log after save succeeds, got %q", logs.String())
	}
}
