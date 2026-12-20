package ntp

import (
	"context"
	"errors"
	"fmt"

	"github.com/webstudiobond/sys-monitor/internal/dbus"
)

const (
	timedateService = "org.freedesktop.timedate1"
	timedatePath    = "/org/freedesktop/timedate1"

	propertyNTP          = "NTP"
	propertySynchronized = "NTPSynchronized"
)

var (
	connectSystemBus = defaultConnectSystemBus
	dialSystemBus    = dbus.ConnectSystem
)

type busConnection interface {
	BoolProperty(destination, path, iface, name string) (bool, error)
	Close() error
}

// QueryStatus asks the time service of the system whether the clock is synchronized and, only when
// it is not, whether an NTP client is enabled at all. A connection is opened for this one query
// and closed afterwards; the bus may start the time service first, which the deadline of the
// connection takes into account.
func QueryStatus(ctx context.Context) (Status, error) {
	return readStatus(ctx, connectSystemBus)
}

func defaultConnectSystemBus(ctx context.Context) (busConnection, error) {
	conn, err := dialSystemBus(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to the system message bus: %w", err)
	}
	return conn, nil
}

func readStatus(ctx context.Context, connect func(context.Context) (busConnection, error)) (Status, error) {
	conn, err := connect(ctx)
	if err != nil {
		return Status{}, err
	}
	status, readErr := clockStatus(conn)
	return status, errors.Join(readErr, conn.Close())
}

func clockStatus(conn busConnection) (Status, error) {
	synchronized, err := readProperty(conn, propertySynchronized)
	if err != nil || synchronized {
		return Status{Synchronized: synchronized}, err
	}

	enabled, err := readProperty(conn, propertyNTP)
	return Status{NTPEnabled: enabled}, err
}

func readProperty(conn busConnection, name string) (bool, error) {
	value, err := conn.BoolProperty(timedateService, timedatePath, timedateService, name)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", name, err)
	}
	return value, nil
}
