package ntp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/webstudiobond/sys-monitor/internal/dbus"
)

var (
	errBusDown    = errors.New("the fake bus is closed for maintenance")
	errUnreadable = errors.New("the fake service refuses to answer")
	errUnclosable = errors.New("the fake connection cannot be closed")
)

func TestReadStatusReadsBothPropertiesWhenTheClockIsNotSynchronized(t *testing.T) {
	t.Parallel()

	conn := &fakeConnection{properties: map[string]bool{propertyNTP: true}}
	status, err := readStatus(t.Context(), connectedTo(conn, nil))

	if err != nil || status != (Status{NTPEnabled: true}) {
		t.Fatalf("expected an unsynchronized clock with an NTP client, got %+v, %v", status, err)
	}
	if want := []string{propertySynchronized, propertyNTP}; !slices.Equal(conn.requested, want) {
		t.Fatalf("expected the properties %q to be read in this order, got %q", want, conn.requested)
	}
	if conn.closed != 1 {
		t.Fatalf("expected the connection to be closed once, got %d", conn.closed)
	}
}

func TestReadStatusReadsOnePropertyWhenTheClockIsSynchronized(t *testing.T) {
	t.Parallel()

	conn := &fakeConnection{properties: map[string]bool{propertySynchronized: true}}
	status, err := readStatus(t.Context(), connectedTo(conn, nil))

	if err != nil || status != (Status{Synchronized: true}) {
		t.Fatalf("expected a synchronized clock, got %+v, %v", status, err)
	}
	if want := []string{propertySynchronized}; !slices.Equal(conn.requested, want) {
		t.Fatalf("expected only %q to be read, got %q", want, conn.requested)
	}
	if conn.closed != 1 {
		t.Fatalf("expected the connection to be closed once, got %d", conn.closed)
	}
}

func TestReadStatusReportsFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		conn    *fakeConnection
		wantIs  error
		connect func(context.Context) (busConnection, error)
		name    string
		want    Status
	}{
		{
			name:    "the bus cannot be reached",
			wantIs:  errBusDown,
			connect: connectedTo(nil, errBusDown),
		},
		{
			name:   "the synchronized property cannot be read",
			conn:   &fakeConnection{failures: map[string]error{propertySynchronized: errUnreadable}},
			wantIs: errUnreadable,
		},
		{
			name:   "the NTP property cannot be read",
			conn:   &fakeConnection{failures: map[string]error{propertyNTP: errUnreadable}},
			wantIs: errUnreadable,
		},
		{
			name:   "the connection cannot be closed",
			conn:   &fakeConnection{properties: map[string]bool{propertySynchronized: true}, closeErr: errUnclosable},
			wantIs: errUnclosable,
			want:   Status{Synchronized: true},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			connect := tc.connect
			if connect == nil {
				connect = connectedTo(tc.conn, nil)
			}
			status, err := readStatus(t.Context(), connect)
			if !errors.Is(err, tc.wantIs) {
				t.Fatalf("expected the failure %v to surface, got %v", tc.wantIs, err)
			}
			if status != tc.want {
				t.Fatalf("expected the status %+v beside the failure, got %+v", tc.want, status)
			}
			if tc.conn != nil && tc.conn.closed != 1 {
				t.Fatalf("expected the connection to be closed once, got %d", tc.conn.closed)
			}
		})
	}
}

func TestQueryStatusReadsTheSystemBus(t *testing.T) {
	conn := &fakeConnection{properties: map[string]bool{propertyNTP: true}}
	previous := connectSystemBus
	connectSystemBus = connectedTo(conn, nil)
	t.Cleanup(func() {
		connectSystemBus = previous
	})

	status, err := QueryStatus(t.Context())

	if err != nil || status != (Status{NTPEnabled: true}) || conn.closed != 1 {
		t.Fatalf("expected the status to be read over the system bus, got %+v, %v, closed %d", status, err, conn.closed)
	}
}

func TestDefaultConnectSystemBus(t *testing.T) {
	previous := dialSystemBus
	t.Cleanup(func() {
		dialSystemBus = previous
	})

	dialSystemBus = func(context.Context) (*dbus.Conn, error) {
		return nil, errBusDown
	}
	conn, err := defaultConnectSystemBus(t.Context())
	if conn != nil || !errors.Is(err, errBusDown) || !strings.Contains(err.Error(), "connect to the system message bus") {
		t.Fatalf("expected wrapped connection error, got conn=%+v err=%v", conn, err)
	}

	dialSystemBus = func(context.Context) (*dbus.Conn, error) {
		return &dbus.Conn{}, nil
	}
	conn, err = defaultConnectSystemBus(t.Context())
	if err != nil || conn == nil {
		t.Fatalf("expected connected bus handle, got conn=%+v err=%v", conn, err)
	}
}
