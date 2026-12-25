package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
		{name: "sixty seconds", raw: "60000000", want: 20 * time.Second},
		{name: "two seconds", raw: "2000000", want: 2 * time.Second / 3},
		{name: "below the minimum", raw: "1500000", wantErr: `WATCHDOG_USEC "1500000" is below the supported minimum of 2s`},
		{name: "capped", raw: "9223372036854775807", want: maximumWatchdogTime / 3},
		{name: "not a number", raw: "soon", wantErr: `malformed WATCHDOG_USEC "soon"`},
		{name: "zero", raw: "0", wantErr: `malformed WATCHDOG_USEC "0"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WATCHDOG_USEC", tc.raw)
			t.Setenv("WATCHDOG_PID", "")

			got, err := watchdogInterval()
			assertOutcome(t, got, err, tc.want, tc.wantErr)
		})
	}
}

func TestWatchdogIntervalChecksWatchdogPID(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "60000000")

	tests := []struct {
		name    string
		raw     string
		wantErr string
		want    time.Duration
	}{
		{name: "own process", raw: strconv.Itoa(os.Getpid()), want: 20 * time.Second},
		{name: "another process", raw: "1", wantErr: "no watchdog timeout"},
		{name: "not a number", raw: "systemd", wantErr: `malformed WATCHDOG_PID "systemd"`},
		{name: "zero", raw: "0", wantErr: `malformed WATCHDOG_PID "0"`},
		{name: "negative", raw: "-1", wantErr: `malformed WATCHDOG_PID "-1"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WATCHDOG_PID", tc.raw)

			got, err := watchdogInterval()
			assertOutcome(t, got, err, tc.want, tc.wantErr)
		})
	}
}

func TestWatchdogIsOptional(t *testing.T) {
	t.Setenv("WATCHDOG_USEC", "")
	t.Setenv("WATCHDOG_PID", "1")

	if _, err := watchdogInterval(); !errors.Is(err, errNoWatchdog) {
		t.Fatalf("expected the optional watchdog error, got %v", err)
	}
}

func TestNotifySocketPath(t *testing.T) {
	longest := "/" + strings.Repeat("n", maxNotifySocketPath-1)
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "unset"},
		{name: "filesystem socket", raw: "/run/user/0/notify", want: "/run/user/0/notify"},
		{name: "abstract socket", raw: "@org.freedesktop.systemd1", want: "@org.freedesktop.systemd1"},
		{name: "longest socket", raw: longest, want: longest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NOTIFY_SOCKET", tc.raw)

			got, err := notifySocketPath()
			assertOutcome(t, got, err, tc.want, "")
		})
	}
}

func TestNotifySocketPathRejectsMalformedSockets(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "relative path", raw: "relative/notify"},
		{name: "line break", raw: "/run/\nnotify"},
		{name: "carriage return", raw: "/run/\rnotify"},
		{name: "tab", raw: "/run/\tnotify"},
		{name: "escape sequence", raw: "/run/\x1b[31mnotify"},
		{name: "root directory", raw: "/"},
		{name: "empty abstract name", raw: "@"},
		{name: "vsock address", raw: "vsock:2:1"},
		{name: "parent segment", raw: "/run/../run/notify"},
		{name: "current segment", raw: "/run/./notify"},
		{name: "double slash", raw: "/run//notify"},
		{name: "trailing slash", raw: "/run/notify/"},
		{name: "too long", raw: "/" + strings.Repeat("n", maxNotifySocketPath)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NOTIFY_SOCKET", tc.raw)

			_, err := notifySocketPath()
			if err == nil || !strings.Contains(err.Error(), "malformed NOTIFY_SOCKET") {
				t.Fatalf("expected the malformed socket to be rejected, got %v", err)
			}
		})
	}
}

type fakeNotifySocket struct {
	deadline    time.Time
	origin      string
	writeErr    error
	closeErr    error
	deadlineErr error
	written     strings.Builder
	closed      bool
}

func (s *fakeNotifySocket) Write(data []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	return s.written.Write(data)
}

func (s *fakeNotifySocket) SetWriteDeadline(deadline time.Time) error {
	if s.deadlineErr != nil {
		return s.deadlineErr
	}
	s.deadline = deadline
	return nil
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

func TestSdNotifyBoundsEveryWrite(t *testing.T) {
	useFakeNotifySocket(t)
	t.Setenv("NOTIFY_SOCKET", "/run/systemd/notify")

	t.Run("by the socket timeout", func(t *testing.T) {
		current := &fakeNotifySocket{}
		dialedSocket = current

		before := time.Now()
		err := sdNotify(t.Context(), "READY=1")
		after := time.Now()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if current.deadline.Before(before.Add(notifyTimeout)) || current.deadline.After(after.Add(notifyTimeout)) {
			t.Fatalf("expected a write deadline %s from now, got %v", notifyTimeout, current.deadline)
		}
	})

	t.Run("by an earlier context deadline", func(t *testing.T) {
		current := &fakeNotifySocket{}
		dialedSocket = current
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		limit, _ := ctx.Deadline()

		err := sdNotify(ctx, "READY=1")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !current.deadline.Equal(limit) {
			t.Fatalf("expected the context deadline %v to bound the write, got %v", limit, current.deadline)
		}
	})
}

func TestSdNotifyDoesNotWriteWithoutADeadline(t *testing.T) {
	useFakeNotifySocket(t)
	t.Setenv("NOTIFY_SOCKET", "/run/systemd/notify")
	current := &fakeNotifySocket{deadlineErr: errSocketClosed, closeErr: errChannelDown}
	dialedSocket = current

	err := sdNotify(t.Context(), "READY=1")
	if !errors.Is(err, errSocketClosed) || !errors.Is(err, errChannelDown) || current.written.Len() != 0 || !current.closed {
		t.Fatalf("expected the deadline and close failures without a write, got %v and %+v", err, current)
	}
}

func TestLivenessNeedsFreshProofFromEveryMonitor(t *testing.T) {
	t.Parallel()

	var silent liveness
	if silent.healthy(monotonicNanos(), time.Minute) {
		t.Fatal("expected monitors that never reported to count as silent")
	}

	var alive liveness
	alive.touchLoad()
	alive.touchAudit()
	if !alive.healthy(monotonicNanos(), time.Minute) {
		t.Fatal("expected fresh monitors to count as alive")
	}
	if alive.healthy(monotonicNanos()+int64(2*time.Minute), time.Minute) {
		t.Fatal("expected stale monitors to count as silent")
	}

	var half liveness
	half.touchLoad()
	if half.healthy(monotonicNanos(), time.Minute) {
		t.Fatal("expected one silent monitor to hold the watchdog back")
	}

	var tracked liveness
	tracked.touchLoad()
	tracked.touchAudit()
	tracked.requireKernel()
	if tracked.healthy(monotonicNanos(), time.Minute) {
		t.Fatal("expected a silent kernel stream to hold the watchdog back once it is required")
	}
	tracked.touchKernel()
	if !tracked.healthy(monotonicNanos(), time.Minute) {
		t.Fatal("expected a fresh kernel stream to count as alive")
	}
	tracked.kernel.Store(0)
	if tracked.healthy(monotonicNanos(), time.Minute) {
		t.Fatal("expected a required kernel stream that never reported to count as silent")
	}
}

func TestLivenessStampsMonotonicOffsets(t *testing.T) {
	t.Parallel()

	var alive liveness
	alive.touchLoad()
	alive.touchAudit()
	alive.touchKernel()

	stamps := []struct {
		name  string
		value int64
	}{
		{name: "load", value: alive.load.Load()},
		{name: "audit", value: alive.audit.Load()},
		{name: "kernel", value: alive.kernel.Load()},
	}
	for _, stamp := range stamps {
		if stamp.value < 1 || stamp.value >= int64(time.Hour) {
			t.Fatalf("expected the %s stamp to be a monotonic offset below an hour, got %d", stamp.name, stamp.value)
		}
	}
}

func TestNotifyStoppingOutlivesTheDaemonContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	recorder := newNotifyRecorder()

	notifyStopping(ctx, time.Second, recorder.notify)
	if got := recorder.recorded(); !slices.Equal(got, []string{"STOPPING=1"}) {
		t.Fatalf("expected STOPPING=1 to be sent after the daemon context was canceled, got %v", got)
	}
}

func TestNotifyStoppingAbandonsAStuckNotification(t *testing.T) {
	logs := captureLogs(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		notifyStopping(t.Context(), 20*time.Millisecond, func(ctx context.Context, _ string) error {
			<-ctx.Done()
			return ctx.Err()
		})
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("expected the stuck notification to be abandoned")
	}
	if !strings.Contains(logs.String(), "systemd could not be notified about the shutdown") {
		t.Fatalf("expected the abandoned notification to be logged, got %q", logs.String())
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
	t.Setenv("WATCHDOG_USEC", "")

	env := hostEnvironment(nil)
	if err := env.notify(t.Context(), "READY=1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := env.watchdogInterval(); !errors.Is(err, errNoWatchdog) {
		t.Fatalf("expected the systemd watchdog to be wired in, got %v", err)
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
