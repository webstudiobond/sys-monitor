package main

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWatchdogInterval(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr string
		want    time.Duration
	}{
		{name: "unset", wantErr: "no watchdog timeout"},
		{name: "sixty seconds", raw: "60000000", want: 30 * time.Second},
		{name: "below the floor", raw: "500000", want: minimumPingInterval},
		{name: "capped", raw: "9223372036854775807", want: maximumWatchdogTime / 2},
		{name: "not a number", raw: "soon", wantErr: `malformed WATCHDOG_USEC "soon"`},
		{name: "zero", raw: "0", wantErr: `malformed WATCHDOG_USEC "0"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WATCHDOG_USEC", tc.raw)

			got, err := watchdogInterval()
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case got != tc.want:
				t.Fatalf("expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestWatchdogIsOptional(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "")

	if _, err := watchdogInterval(); !errors.Is(err, errNoWatchdog) {
		t.Fatalf("expected the optional watchdog error, got %v", err)
	}
}

func TestNotifySocketPath(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr string
		want    string
	}{
		{name: "unset"},
		{name: "filesystem socket", raw: "/run/user/0/notify", want: "/run/user/0/notify"},
		{name: "abstract socket", raw: "@org.freedesktop.systemd1", want: "@org.freedesktop.systemd1"},
		{name: "relative path", raw: "relative/notify", wantErr: "malformed NOTIFY_SOCKET"},
		{name: "line break", raw: "/run/\nnotify", wantErr: "malformed NOTIFY_SOCKET"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NOTIFY_SOCKET", tc.raw)

			got, err := notifySocketPath()
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case got != tc.want:
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

type fakeNotifySocket struct {
	writeErr error
	closeErr error
	origin   string
	written  strings.Builder
	closed   bool
}

func (s *fakeNotifySocket) Write(data []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	return s.written.Write(data)
}

func (s *fakeNotifySocket) Close() error {
	s.closed = true
	return s.closeErr
}

var dialedSocket *fakeNotifySocket

func dialTestSocket(_ context.Context, socket string) (notifySocket, error) {
	if dialedSocket == nil {
		return nil, errors.New("no socket is listening")
	}
	dialedSocket.origin = socket
	return dialedSocket, nil
}

func useFakeNotifySocket(t *testing.T) {
	t.Helper()

	previous := dialNotify
	t.Cleanup(func() {
		dialNotify = previous
		dialedSocket = nil
	})
	dialNotify = dialTestSocket
}

func TestSdNotifyIsNoOpOutsideSystemd(t *testing.T) {
	useFakeNotifySocket(t)
	t.Setenv("NOTIFY_SOCKET", "")

	if err := sdNotify(t.Context(), "READY=1"); err != nil || dialedSocket != nil {
		t.Fatalf("expected no socket traffic, got %v and %+v", err, dialedSocket)
	}
}

func TestSdNotifyRejectsMalformedSocket(t *testing.T) {
	useFakeNotifySocket(t)
	t.Setenv("NOTIFY_SOCKET", "relative/notify")

	if err := sdNotify(t.Context(), "READY=1"); err == nil || dialedSocket != nil {
		t.Fatalf("expected the malformed socket to surface before dialing, got %v and %+v", err, dialedSocket)
	}
}

func TestSdNotifySendsStateChanges(t *testing.T) {
	useFakeNotifySocket(t)
	t.Setenv("NOTIFY_SOCKET", "/run/systemd/notify")

	tests := []struct {
		name    string
		wantErr string
		socket  fakeNotifySocket
	}{
		{name: "delivered"},
		{name: "write failure", socket: fakeNotifySocket{writeErr: errSocketClosed}, wantErr: `send "READY=1" to the notify socket`},
		{name: "close failure", socket: fakeNotifySocket{closeErr: errSocketClosed}, wantErr: "to the notify socket"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			current := tc.socket
			dialedSocket = &current

			err := sdNotify(t.Context(), "READY=1")
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case current.written.String() != "READY=1\n":
				t.Fatalf("expected the state change on the socket, got %q", current.written.String())
			}
			if current.origin != "/run/systemd/notify" || !current.closed {
				t.Fatalf("expected the socket to be used and closed, got %+v", current)
			}
		})
	}
}

func TestSdNotifyPropagatesDialFailure(t *testing.T) {
	useFakeNotifySocket(t)
	t.Setenv("NOTIFY_SOCKET", "/run/systemd/notify")

	if err := sdNotify(t.Context(), "READY=1"); err == nil || !strings.Contains(err.Error(), "no socket is listening") {
		t.Fatalf("expected the dial failure to surface, got %v", err)
	}
}

func TestLivenessNeedsFreshProofFromEveryMonitor(t *testing.T) {
	t.Parallel()

	now := time.Now()
	var silent liveness
	if silent.healthy(now, time.Minute) {
		t.Fatal("expected monitors that never reported to count as silent")
	}

	var alive liveness
	alive.touchLoad()
	alive.touchAudit()
	if !alive.healthy(time.Now(), time.Minute) {
		t.Fatal("expected fresh monitors to count as alive")
	}
	if alive.healthy(now.Add(2*time.Minute), time.Minute) {
		t.Fatal("expected stale monitors to count as silent")
	}

	var half liveness
	half.touchLoad()
	if half.healthy(time.Now(), time.Minute) {
		t.Fatal("expected one silent monitor to hold the watchdog back")
	}

	var tracked liveness
	tracked.touchLoad()
	tracked.touchAudit()
	tracked.requireKernel()
	if tracked.healthy(time.Now(), time.Minute) {
		t.Fatal("expected a silent kernel stream to hold the watchdog back once it is required")
	}
	tracked.touchKernel()
	if !tracked.healthy(time.Now(), time.Minute) {
		t.Fatal("expected a fresh kernel stream to count as alive")
	}
	tracked.kernel.Store(0)
	if tracked.healthy(time.Now(), time.Minute) {
		t.Fatal("expected a required kernel stream that never reported to count as silent")
	}
}

func TestRunWatchdogPingsWhileMonitorsProgress(t *testing.T) {
	t.Parallel()

	var alive liveness
	alive.touchLoad()
	alive.touchAudit()
	recorder := newNotifyRecorder()

	startWatchdog(t, 5*time.Millisecond, &alive, recorder.notify)
	recorder.await(t, "WATCHDOG=1")
}

func TestRunWatchdogWithholdsPingsFromSilentMonitors(t *testing.T) {
	t.Parallel()

	recorder := newNotifyRecorder()

	startWatchdog(t, 5*time.Millisecond, &liveness{}, recorder.notify)
	time.Sleep(50 * time.Millisecond)
	if got := recorder.recorded(); len(got) != 0 {
		t.Fatalf("expected no ping for silent monitors, got %v", got)
	}
}

func TestRunWatchdogWithoutIntervalStaysIdle(t *testing.T) {
	t.Parallel()

	recorder := newNotifyRecorder()

	runWatchdog(t.Context(), recorder.notify, 0, &liveness{}, time.Minute)
	if got := recorder.recorded(); len(got) != 0 {
		t.Fatalf("expected an idle watchdog, got %v", got)
	}
}

func TestRunWatchdogSurvivesNotifyFailure(t *testing.T) {
	t.Parallel()

	var alive liveness
	alive.touchLoad()
	alive.touchAudit()
	recorder := newNotifyRecorder()
	recorder.err = errSocketClosed

	startWatchdog(t, 5*time.Millisecond, &alive, recorder.notify)
	recorder.await(t, "WATCHDOG=1")
	recorder.await(t, "WATCHDOG=1")
}

func TestHostEnvironmentUsesTheSystemdSocket(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")

	env := hostEnvironment(nil)
	if err := env.notify(t.Context(), "READY=1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if env.statePath == "" || env.housekeeping != housekeepingInterval || env.staleAfter != progressStaleAfter {
		t.Fatalf("unexpected host defaults: %+v", env)
	}
}

func TestDefaultDialNotify(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing.sock")
	if _, err := defaultDialNotify(t.Context(), missing); err == nil || !strings.Contains(err.Error(), "open notify socket") {
		t.Fatalf("expected dial error for missing socket, got %v", err)
	}

	socketPath := filepath.Join(t.TempDir(), "n.sock")
	listener, err := new(net.ListenConfig).ListenPacket(t.Context(), "unixgram", socketPath)
	if err != nil {
		t.Fatalf("listen unixgram socket: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			t.Errorf("close unixgram socket: %v", closeErr)
		}
	})

	conn, err := defaultDialNotify(t.Context(), socketPath)
	if err != nil {
		t.Fatalf("dial notify socket: %v", err)
	}
	if _, writeErr := conn.Write([]byte("READY=1\n")); writeErr != nil {
		t.Fatalf("write notify message: %v", writeErr)
	}
	if closeErr := conn.Close(); closeErr != nil {
		t.Fatalf("close dialed socket: %v", closeErr)
	}

	if deadlineErr := listener.SetReadDeadline(time.Now().Add(2 * time.Second)); deadlineErr != nil {
		t.Fatalf("set read deadline: %v", deadlineErr)
	}
	buf := make([]byte, 32)
	n, _, err := listener.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read notify message: %v", err)
	}
	if got := string(buf[:n]); got != "READY=1\n" {
		t.Fatalf("expected READY=1 datagram, got %q", got)
	}
}
