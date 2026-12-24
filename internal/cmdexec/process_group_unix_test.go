//go:build unix

package cmdexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestIsolateProcessGroup(t *testing.T) {
	t.Parallel()

	cmd, err := buildCommand(t.Context(), &Spec{Name: BinSystemctl})
	if err != nil {
		t.Fatalf("build command: %v", err)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatalf("expected the command to start a process group of its own, got attributes %v", cmd.SysProcAttr)
	}
	if cmd.Cancel == nil {
		t.Fatal("expected canceling the context to kill the process group of the command")
	}
	if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("expected canceling a command that never started to report %v, got %v", os.ErrProcessDone, err)
	}
}

func TestKillProcessGroup(t *testing.T) {
	leader := &os.Process{Pid: 4242}

	tests := []struct {
		process   *os.Process
		stubErr   error
		want      error
		name      string
		wantText  string
		wantCalls int
	}{
		{name: "missing process", want: os.ErrProcessDone},
		{name: "non-positive pid", process: &os.Process{}, want: os.ErrProcessDone},
		{name: "group already gone", process: leader, stubErr: syscall.ESRCH, want: os.ErrProcessDone, wantText: "process already finished", wantCalls: 1},
		{name: "signal refused", process: leader, stubErr: syscall.EPERM, want: syscall.EPERM, wantText: "operation not permitted", wantCalls: 1},
		{name: "signal delivered", process: leader, wantCalls: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &groupRecorder{err: tc.stubErr}
			stubSignalGroup(t, recorder.signal)

			err := killProcessGroup(tc.process)
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			if len(recorder.calls) != tc.wantCalls {
				t.Fatalf("expected %d signals, got %+v", tc.wantCalls, recorder.calls)
			}
			for _, call := range recorder.calls {
				if call.pid != -tc.process.Pid || call.sig != syscall.SIGKILL {
					t.Fatalf("expected SIGKILL to the process group %d, got %+v", -tc.process.Pid, call)
				}
			}
			if tc.wantText != "" && !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("expected %q in the error, got %q", tc.wantText, err)
			}
		})
	}
}

func TestOSRunnerKillsTheProcessGroupOnCancel(t *testing.T) {
	registerProbe(t, probeShell, "sh")

	pid, err := runUntilGrandchild(t, `sleep 30 & printf '%s\n' "$!"; wait`)
	if err == nil || !strings.Contains(err.Error(), "signal: killed") || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled command to report how it was terminated, got %v", err)
	}
	awaitProcessExit(t, pid)
}

func TestOSRunnerGivesUpWhenTheGroupIgnoresCancellation(t *testing.T) {
	registerProbe(t, probeShell, "sh")

	previousDelay, previousTerminate := waitDelay, terminateGroup
	waitDelay, terminateGroup = 100*time.Millisecond, spareGroup
	t.Cleanup(func() { waitDelay, terminateGroup = previousDelay, previousTerminate })

	started := time.Now()
	pid, err := runUntilGrandchild(t, `sleep 30 & printf '%s\n' "$!"; wait`)
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("expected the wait to be bounded, took %s", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "signal: killed") || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the command to be killed once the wait delay expired, got %v", err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("expected the grandchild spared by the cancel function to stay alive, got %v", err)
	}
}

func stubSignalGroup(t *testing.T, signal func(int, syscall.Signal) error) {
	t.Helper()

	previous := signalGroup
	signalGroup = signal
	t.Cleanup(func() { signalGroup = previous })
}

func spareGroup(*os.Process) error { return nil }

type groupSignal struct {
	pid int
	sig syscall.Signal
}

type groupRecorder struct {
	err   error
	calls []groupSignal
}

func (r *groupRecorder) signal(pid int, sig syscall.Signal) error {
	r.calls = append(r.calls, groupSignal{pid: pid, sig: sig})
	return r.err
}

func runUntilGrandchild(t *testing.T, script string) (int, error) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pids := make(chan int, 1)
	outcome := make(chan error, 1)
	go func() {
		outcome <- OSRunner{}.Run(ctx, &Spec{
			Name:   probeShell,
			Args:   []string{"-c", script},
			Stdout: cancelOnPid{cancel: cancel, pids: pids},
		})
	}()

	var pid int
	select {
	case pid = <-pids:
	case err := <-outcome:
		t.Fatalf("the command ended before it reported its grandchild: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the command did not report its grandchild in time")
	}
	t.Cleanup(func() {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("kill the grandchild %d: %v", pid, err)
		}
	})

	select {
	case err := <-outcome:
		return pid, err
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the cancellation")
	}
	return pid, nil
}

type cancelOnPid struct {
	cancel context.CancelFunc
	pids   chan<- int
}

func (w cancelOnPid) Write(p []byte) (int, error) {
	pid, err := strconv.Atoi(strings.TrimSpace(string(p)))
	if err != nil {
		return 0, fmt.Errorf("parse the grandchild pid %q: %w", p, err)
	}
	w.cancel()
	w.pids <- pid
	return len(p), nil
}

func awaitProcessExit(t *testing.T, pid int) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("expected the grandchild %d to die with the process group", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
