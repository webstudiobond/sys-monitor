package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	minimumPingInterval = time.Second
	maximumWatchdogTime = 6 * time.Hour
)

var errNoWatchdog = errors.New("systemd announced no watchdog timeout")

type notifySocket interface {
	io.Closer
	io.Writer
}

func watchdogInterval() (time.Duration, error) {
	raw := os.Getenv("WATCHDOG_USEC")
	if raw == "" {
		return 0, errNoWatchdog
	}
	micros, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || micros <= 0 {
		return 0, fmt.Errorf("malformed WATCHDOG_USEC %q", raw)
	}
	timeout := min(time.Duration(min(micros, maximumWatchdogTime.Microseconds()))*time.Microsecond, maximumWatchdogTime)
	return max(timeout/2, minimumPingInterval), nil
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
	if strings.ContainsAny(raw, "\n\r") || (raw[0] != '/' && raw[0] != '@') {
		return "", fmt.Errorf("malformed NOTIFY_SOCKET %q", raw)
	}
	return raw, nil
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
	_, writeErr := fmt.Fprintln(connection, state)
	closeErr := connection.Close()
	if writeErr != nil || closeErr != nil {
		return fmt.Errorf("send %q to the notify socket: %w", state, errors.Join(writeErr, closeErr))
	}
	return nil
}

type liveness struct {
	audit          atomic.Int64
	load           atomic.Int64
	kernel         atomic.Int64
	kernelRequired atomic.Bool
}

func (l *liveness) touchAudit() {
	l.audit.Store(time.Now().UnixNano())
}

func (l *liveness) touchLoad() {
	l.load.Store(time.Now().UnixNano())
}

func (l *liveness) touchKernel() {
	l.kernel.Store(time.Now().UnixNano())
}

func (l *liveness) requireKernel() {
	l.kernelRequired.Store(true)
}

func (l *liveness) healthy(now time.Time, staleAfter time.Duration) bool {
	if !advancing(l.load.Load(), now, staleAfter) || !advancing(l.audit.Load(), now, staleAfter) {
		return false
	}
	return !l.kernelRequired.Load() || advancing(l.kernel.Load(), now, staleAfter)
}

func advancing(last int64, now time.Time, staleAfter time.Duration) bool {
	return last != 0 && now.Sub(time.Unix(0, last)) <= staleAfter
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
		case now := <-ticker.C:
			if !alive.healthy(now, staleAfter) {
				slog.Warn("a monitor stopped reporting progress, withholding the watchdog ping")
				continue
			}
			if err := notify(ctx, "WATCHDOG=1"); err != nil {
				slog.Error("watchdog ping failed", "error", err)
			}
		}
	}
}
