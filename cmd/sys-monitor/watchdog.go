package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	minimumWatchdogTime = 2 * time.Second
	maximumWatchdogTime = 6 * time.Hour
	maxNotifySocketPath = 107
	notifyTimeout       = 5 * time.Second
)

var errNoWatchdog = errors.New("systemd announced no watchdog timeout")

type notifySocket interface {
	io.Closer
	io.Writer
	SetWriteDeadline(time.Time) error
}

func watchdogInterval() (time.Duration, error) {
	raw := os.Getenv("WATCHDOG_USEC")
	if raw == "" {
		return 0, errNoWatchdog
	}
	if owner := os.Getenv("WATCHDOG_PID"); owner != "" {
		pid, err := strconv.Atoi(owner)
		if err != nil || pid <= 0 {
			return 0, fmt.Errorf("malformed WATCHDOG_PID %q", owner)
		}
		if pid != os.Getpid() {
			return 0, errNoWatchdog
		}
	}
	micros, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || micros <= 0 {
		return 0, fmt.Errorf("malformed WATCHDOG_USEC %q", raw)
	}
	if micros < minimumWatchdogTime.Microseconds() {
		return 0, fmt.Errorf("WATCHDOG_USEC %q is below the supported minimum of %s", raw, minimumWatchdogTime)
	}
	timeout := min(time.Duration(min(micros, maximumWatchdogTime.Microseconds()))*time.Microsecond, maximumWatchdogTime)
	return timeout / 3, nil
}

func defaultDialNotify(ctx context.Context, socket string) (notifySocket, error) {
	connection, err := new(net.Dialer).DialContext(ctx, "unixgram", socket)
	if err != nil {
		return nil, fmt.Errorf("open notify socket: %w", err)
	}
	return connection, nil
}

var dialNotify = defaultDialNotify

func notifySocketPath() (string, error) {
	raw := os.Getenv("NOTIFY_SOCKET")
	if raw == "" {
		return "", nil
	}
	if !validNotifySocket(raw) {
		return "", fmt.Errorf("malformed NOTIFY_SOCKET %q", raw)
	}
	return raw, nil
}

func validNotifySocket(socket string) bool {
	if strings.ContainsFunc(socket, unicode.IsControl) || len(socket) > maxNotifySocketPath {
		return false
	}
	switch socket[0] {
	case '/':
		return len(socket) > 1 && filepath.Clean(socket) == socket
	case '@':
		return len(socket) > 1
	default:
		return false
	}
}

func sdNotify(ctx context.Context, state string) error {
	socket, err := notifySocketPath()
	if err != nil || socket == "" {
		return err
	}

	connection, err := dialNotify(ctx, socket)
	if err != nil {
		return err
	}
	writeErr := connection.SetWriteDeadline(notifyDeadline(ctx))
	if writeErr == nil {
		_, writeErr = fmt.Fprintln(connection, state)
	}
	closeErr := connection.Close()
	if writeErr != nil || closeErr != nil {
		return fmt.Errorf("send %q to the notify socket: %w", state, errors.Join(writeErr, closeErr))
	}
	return nil
}

func notifyDeadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(notifyTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		return ctxDeadline
	}
	return deadline
}

var monotonicOrigin = time.Now()

func monotonicNanos() int64 {
	return int64(time.Since(monotonicOrigin)) + 1
}

type liveness struct {
	audit          atomic.Int64
	load           atomic.Int64
	kernel         atomic.Int64
	kernelRequired atomic.Bool
}

func (l *liveness) touchAudit() {
	l.audit.Store(monotonicNanos())
}

func (l *liveness) touchLoad() {
	l.load.Store(monotonicNanos())
}

func (l *liveness) touchKernel() {
	l.kernel.Store(monotonicNanos())
}

func (l *liveness) requireKernel() {
	l.kernelRequired.Store(true)
}

func (l *liveness) healthy(now int64, staleAfter time.Duration) bool {
	if !advancing(l.load.Load(), now, staleAfter) || !advancing(l.audit.Load(), now, staleAfter) {
		return false
	}
	return !l.kernelRequired.Load() || advancing(l.kernel.Load(), now, staleAfter)
}

func advancing(last, now int64, staleAfter time.Duration) bool {
	return last != 0 && time.Duration(now-last) <= staleAfter
}

func runWatchdog(ctx context.Context, notify func(context.Context, string) error, interval time.Duration, alive *liveness, staleAfter time.Duration) {
	if interval <= 0 {
		return
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !alive.healthy(monotonicNanos(), staleAfter) {
				slog.Warn("a monitor stopped reporting progress, withholding the watchdog ping")
				continue
			}
			if err := notify(ctx, "WATCHDOG=1"); err != nil {
				slog.Error("watchdog ping failed", "error", err)
			}
		}
	}
}

func notifyStopping(ctx context.Context, timeout time.Duration, notify func(context.Context, string) error) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := notify(bounded, "STOPPING=1"); err != nil {
		slog.Warn("systemd could not be notified about the shutdown", "error", err)
	}
}
