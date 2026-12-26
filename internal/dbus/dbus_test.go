package dbus

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHandshakeAuthenticatesAsTheEffectiveUserAndSaysHello(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	conn, stop := connectToBus(t, bus)
	if err := conn.Close(); err != nil {
		t.Fatalf("expected a clean close, got %v", err)
	}
	stop()

	leading, authLine, last, _ := bus.state()
	if leading != 0x00 || authLine != "AUTH EXTERNAL 31303030" {
		t.Fatalf("expected a NUL byte and EXTERNAL authentication as uid 1000, got 0x%02x and %q", leading, authLine)
	}
	if last.destination != busDestination || last.path != busObjectPath || last.iface != busInterface ||
		last.member != "Hello" || last.signature != "" || len(last.body) != 0 || last.serial != 1 {
		t.Fatalf("expected the Hello call on the bus object, got %+v", &last)
	}
}

func TestHandshakeAuthenticatesAsAnotherUser(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	client, stop := startBus(t, bus)
	if _, err := handshake(t.Context(), client, 0, time.Minute); err != nil {
		stop()
		t.Fatalf("connect to the fake bus as root: %v", err)
	}
	stop()

	if _, authLine, _, _ := bus.state(); authLine != "AUTH EXTERNAL 30" {
		t.Fatalf("expected the hexadecimal uid 0, got %q", authLine)
	}
}

func TestConnectReportsAnUnreachableSocket(t *testing.T) {
	t.Parallel()

	socket := filepath.Join(t.TempDir(), "absent.sock")
	conn, err := connect(t.Context(), socket, 1000, time.Second)
	if err == nil || !strings.Contains(err.Error(), "connect "+socket) {
		t.Fatalf("expected the unreachable socket to surface, got %v", err)
	}
	if conn != nil {
		t.Fatalf("expected no connection, got %+v", conn)
	}
	if SystemSocket != "/run/dbus/system_bus_socket" {
		t.Fatalf("expected the well-known system bus socket, got %q", SystemSocket)
	}
}

func TestHandshakeRejectsFailedAuthentication(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		auth    string
		wantErr string
		hangUp  bool
	}{
		{name: "a rejection", auth: "REJECTED EXTERNAL ANONYMOUS", wantErr: `rejected EXTERNAL authentication with "REJECTED EXTERNAL ANONYMOUS"`},
		{name: "an error", auth: "ERROR Not supported on this OS", wantErr: `rejected EXTERNAL authentication with "ERROR Not supported on this OS"`},
		{name: "control characters", auth: "\x1b[31mREJECTED", wantErr: `rejected EXTERNAL authentication with "\\x1b[31mREJECTED"`},
		{name: "a line beyond the limit", auth: strings.Repeat("x", maxAuthLineBytes+20), wantErr: "authentication line longer than 512 bytes"},
		{name: "no reply", wantErr: "read the authentication reply: EOF", hangUp: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bus := newFakeBus()
			bus.auth, bus.hangUp = tc.auth, tc.hangUp
			client, _ := startBus(t, bus)

			conn, err := handshake(t.Context(), client, 1000, time.Minute)
			assertErrorContains(t, err, tc.wantErr)
			if conn != nil {
				t.Fatalf("expected no connection after a failed authentication, got %+v", conn)
			}
		})
	}
}

func TestHandshakeRejectsABrokenRegistration(t *testing.T) {
	t.Parallel()

	order := binary.LittleEndian
	tests := []struct {
		hook    func(call *message) ([]byte, busAction)
		wantIs  error
		name    string
		wantErr string
	}{
		{
			name: "a well-known name instead of a unique one",
			hook: func(call *message) ([]byte, busAction) {
				return buildMessage(methodReturn, replyFields(call.serial, "s"), buildStrings(order, "com.example.bus"), order), busFrame
			},
			wantErr: `register on the system bus: the bus assigned the unexpected name "com.example.bus"`,
		},
		{
			name: "an error reply",
			hook: func(call *message) ([]byte, busAction) {
				return unavailableReply(call.serial, "denied by the fake policy"), busFrame
			},
			wantErr: "register on the system bus: com.example.Unavailable: denied by the fake policy",
		},
		{
			name: "a reply of the wrong shape",
			hook: func(call *message) ([]byte, busAction) {
				return buildMessage(methodReturn, replyFields(call.serial, "u"), appendUint32(nil, order, 7), order), busFrame
			},
			wantErr: `register on the system bus: malformed message: signature "u" instead of "s"`,
		},
		{
			name:    "no reply",
			hook:    func(*message) ([]byte, busAction) { return nil, busHangUp },
			wantErr: "register on the system bus: receive the reply to " + busInterface + ".Hello: read the message header: ",
		},
		{
			name:    "a reply that never comes",
			hook:    func(*message) ([]byte, busAction) { return nil, busHold },
			wantErr: "register on the system bus: receive the reply to " + busInterface + ".Hello: read the message header: ",
			wantIs:  os.ErrDeadlineExceeded,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bus := newFakeBus()
			bus.hello = tc.hook
			client, _ := startBus(t, bus)

			conn, err := handshake(t.Context(), client, 1000, 250*time.Millisecond)
			assertErrorContains(t, err, tc.wantErr)
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("expected the deadline to be reported, got %v", err)
			}
			if conn != nil {
				t.Fatalf("expected no connection after a broken registration, got %+v", conn)
			}
		})
	}
}

func TestHandshakeEndsWhenTheContextIsCancelled(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	bus.hello = func(*message) ([]byte, busAction) { return nil, busHold }
	client, _ := startBus(t, bus)

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(40*time.Millisecond, cancel)
	conn, err := handshake(ctx, client, 1000, time.Minute)
	assertErrorContains(t, err, "closed")
	if conn != nil {
		t.Fatalf("expected no connection after the cancellation, got %+v", conn)
	}
}

func TestBoolPropertyReadsTheProperty(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value bool
	}{
		{name: "set", value: true},
		{name: "clear"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			property := "Synchronized"
			bus := newFakeBus()
			bus.properties[property] = tc.value
			conn, stop := connectToBus(t, bus)

			got, err := readProperty(conn, bus, property)
			if err != nil || got != tc.value {
				t.Fatalf("expected %v, got %v, %v", tc.value, got, err)
			}
			if closeErr := conn.Close(); closeErr != nil {
				t.Fatalf("expected a clean close, got %v", closeErr)
			}
			stop()

			_, _, last, requests := bus.state()
			if len(requests) != 2 || requests[1] != "Get" {
				t.Fatalf("expected Hello followed by Get, got %q", requests)
			}
			if last.destination != bus.destination || last.path != bus.path || last.iface != propertiesInterface ||
				last.signature != "ss" || last.serial != 2 {
				t.Fatalf("expected the Properties.Get call on the service object, got %+v", &last)
			}
			want, err := encodeStrings(bus.iface, property)
			if err != nil || !bytes.Equal(last.body, want) {
				t.Fatalf("expected the arguments %x, got %x, %v", want, last.body, err)
			}
		})
	}
}

func TestBoolPropertyRejectsAStringBeyondTheLimit(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	conn, stop := connectToBus(t, bus)

	_, err := readProperty(conn, bus, strings.Repeat("p", maxMessageBytes+1))
	stop()

	assertErrorContains(t, err, ": a 16385 byte string exceeds the limit of 16384 bytes")
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("expected the call to be refused as too large, got %v", err)
	}
}

func TestBoolPropertyAcceptsBigEndianReplies(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	bus.order = binary.BigEndian
	bus.properties["Ready"] = true
	conn, stop := connectToBus(t, bus)

	got, err := readProperty(conn, bus, "Ready")
	stop()

	if err != nil || !got {
		t.Fatalf("expected the big endian reply to be read, got %v, %v", got, err)
	}
}

func TestBoolPropertyAcceptsZeroUnixFDsHeader(t *testing.T) {
	t.Parallel()

	order := binary.LittleEndian
	bus := newFakeBus()
	bus.get = func(call *message) ([]byte, busAction) {
		return buildMessage(methodReturn, replyFields(call.serial, "v", valueField(fieldUnixFDs, 0)), buildVariant(order, 1), order), busFrame
	}
	conn, stop := connectToBus(t, bus)

	got, err := readProperty(conn, bus, "Synced")
	stop()

	if err != nil || !got {
		t.Fatalf("expected a reply with UNIX_FDS=0 to succeed, got %v, %v", got, err)
	}
}

func TestBoolPropertySurfacesAnErrorReply(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		explanation string
		want        string
	}{
		{
			name:        "with an explanation",
			explanation: "the fake service is offline",
			want:        "get com.example.clock.Running: com.example.Unavailable: the fake service is offline",
		},
		{
			name:        "with control characters in the explanation",
			explanation: "\x1b[31moffline",
			want:        `get com.example.clock.Running: com.example.Unavailable: \x1b[31moffline`,
		},
		{name: "without an explanation", want: "get com.example.clock.Running: com.example.Unavailable"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bus := newFakeBus()
			bus.get = func(call *message) ([]byte, busAction) {
				return unavailableReply(call.serial, tc.explanation), busFrame
			}
			conn, stop := connectToBus(t, bus)

			_, err := readProperty(conn, bus, "Running")
			stop()

			reply, ok := errors.AsType[*Error](err)
			if !ok || reply.Name != "com.example.Unavailable" {
				t.Fatalf("expected the error reply of the service to surface, got %v", err)
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, err)
			}
		})
	}
}

func TestBoolPropertyRejectsForeignReplies(t *testing.T) {
	t.Parallel()

	order := binary.LittleEndian
	tests := []struct {
		name    string
		reply   func(serial uint32) []byte
		wantErr string
	}{
		{
			name: "a reply to another serial",
			reply: func(serial uint32) []byte {
				return variantReply(serial+9, order, 1)
			},
			wantErr: "get com.example.clock.Enabled: malformed message: expected the reply to serial 2, received a reply to serial 11",
		},
		{
			name: "an incoming call",
			reply: func(uint32) []byte {
				fields := []testField{
					valueField(fieldReplySerial, 2),
					textField(fieldPath, typeObjectPath, "/com/example/bus"),
					textField(fieldInterface, typeString, "com.example.bus"),
					textField(fieldMember, typeString, "Ping"),
				}
				return buildMessage(methodCall, fields, nil, order)
			},
			wantErr: "received the method call com.example.bus.Ping",
		},
		{
			name:    "a message of an invalid type",
			reply:   func(uint32) []byte { return buildMessage(invalidMessage, nil, nil, order) },
			wantErr: "received an invalid message",
		},
		{
			name: "a reply with file descriptors",
			reply: func(serial uint32) []byte {
				return buildMessage(methodReturn, replyFields(serial, "v", valueField(fieldUnixFDs, 1)), buildVariant(order, 1), order)
			},
			wantErr: "the reply to serial 2 carries file descriptors",
		},
		{
			name: "an error reply without a name",
			reply: func(serial uint32) []byte {
				return buildMessage(errorReply, replyFields(serial, "s"), buildStrings(order, "nameless"), order)
			},
			wantErr: "an ERROR reply without ERROR_NAME",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bus := newFakeBus()
			bus.get = func(call *message) ([]byte, busAction) { return tc.reply(call.serial), busFrame }
			conn, stop := connectToBus(t, bus)

			_, err := readProperty(conn, bus, "Enabled")
			stop()

			assertErrorContains(t, err, tc.wantErr)
			if _, ok := errors.AsType[*Error](err); ok {
				t.Fatalf("expected a protocol failure rather than an error reply, got %v", err)
			}
		})
	}
}

func TestBoolPropertySkipsSignalsBeforeTheReply(t *testing.T) {
	t.Parallel()

	order := binary.LittleEndian
	tests := []struct {
		name    string
		wantErr string
		signals int
	}{
		{name: "one signal", signals: 1},
		{name: "as many signals as the limit allows", signals: maxSkippedMessages},
		{
			name:    "one signal beyond the limit",
			wantErr: "more signals arrived before a reply than the limit allows",
			signals: maxSkippedMessages + 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bus := newFakeBus()
			bus.properties["Active"] = true
			bus.get = func(call *message) ([]byte, busAction) {
				signal := signalFrame(order, bus.destination)
				stream := make([]byte, 0, tc.signals*len(signal)+128)
				for range tc.signals {
					stream = append(stream, signal...)
				}
				return append(stream, variantReply(call.serial, order, 1)...), busFrame
			}
			conn, stop := connectToBus(t, bus)

			got, err := readProperty(conn, bus, "Active")
			stop()

			if tc.wantErr != "" {
				assertErrorContains(t, err, tc.wantErr)
				return
			}
			if err != nil || !got {
				t.Fatalf("expected the reply behind the signals, got %v, %v", got, err)
			}
		})
	}
}

func TestBoolPropertySkipsMessagesOfUnknownTypes(t *testing.T) {
	t.Parallel()

	order := binary.BigEndian
	bus := newFakeBus()
	bus.order = order
	bus.properties["Online"] = true
	bus.get = func(call *message) ([]byte, busAction) {
		return slices.Concat(buildMessage(9, nil, nil, order), variantReply(call.serial, order, 1)), busFrame
	}
	conn, stop := connectToBus(t, bus)

	got, err := readProperty(conn, bus, "Online")
	stop()

	if err != nil || !got {
		t.Fatalf("expected the reply behind a message of an unknown type, got %v, %v", got, err)
	}
}

func TestBoolPropertyEndsAtTheSessionDeadline(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	bus.get = func(*message) ([]byte, busAction) { return nil, busHold }
	client, stop := startBus(t, bus)
	conn, err := handshake(t.Context(), client, 1000, 250*time.Millisecond)
	if err != nil {
		stop()
		t.Fatalf("connect to the fake bus: %v", err)
	}

	_, err = readProperty(conn, bus, "Healthy")
	assertErrorContains(t, err, "i/o timeout")
}

func TestSessionEndsWhenTheContextIsCancelled(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	bus.get = func(*message) ([]byte, busAction) { return nil, busHold }
	client, stop := startBus(t, bus)

	ctx, cancel := context.WithCancel(t.Context())
	conn, err := handshake(ctx, client, 1000, time.Minute)
	if err != nil {
		cancel()
		stop()
		t.Fatalf("connect to the fake bus: %v", err)
	}
	time.AfterFunc(40*time.Millisecond, cancel)

	_, err = readProperty(conn, bus, "Healthy")
	assertErrorContains(t, err, "closed")
}

func TestCloseIsSafeToRepeat(t *testing.T) {
	t.Parallel()

	conn, stop := connectToBus(t, newFakeBus())
	if err := conn.Close(); err != nil {
		t.Fatalf("expected a clean close, got %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("expected the repeated close to stay clean, got %v", err)
	}

	_, err := conn.BoolProperty(busDestination, busObjectPath, propertiesInterface, "Alive")
	assertErrorContains(t, err, "send "+propertiesInterface+".Get: io: read/write on closed pipe")
	stop()
}

func TestConnectSystemHonorsCancelledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	conn, err := ConnectSystem(ctx)
	if err == nil || conn != nil {
		t.Fatalf("expected ConnectSystem to fail on a cancelled context, got conn=%+v err=%v", conn, err)
	}
}

func TestConnectSocket(t *testing.T) {
	t.Parallel()

	socket := filepath.Join(t.TempDir(), "b.sock")
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatalf("listen on unix socket: %v", err)
	}
	bus := newFakeBus()
	done := make(chan error, 1)
	go func() {
		server, acceptErr := listener.Accept()
		if acceptErr != nil {
			done <- acceptErr
			return
		}
		done <- bus.serve(server)
	}()
	t.Cleanup(func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			t.Errorf("close unix listener: %v", closeErr)
		}
		if serveErr := <-done; serveErr != nil {
			t.Logf("fake bus over unix socket ended: %v", serveErr)
		}
	})

	conn, err := connect(t.Context(), socket, 1000, time.Minute)
	if err != nil {
		t.Fatalf("connect to unix socket: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close unix socket connection: %v", err)
	}
	if _, _, _, requests := bus.state(); !slices.Equal(requests, []string{"Hello"}) {
		t.Fatalf("expected Hello on the unix socket, got %q", requests)
	}
}

func TestHandshakeReportsTransportWriteAndDeadlineErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		deadlineErr error
		writeErr    error
		name        string
		wantErr     string
		failWriteAt int
	}{
		{
			name:        "deadline cannot be set",
			deadlineErr: errors.New("deadline refused"),
			wantErr:     "bound the bus session: deadline refused",
		},
		{
			name:        "AUTH EXTERNAL write fails",
			writeErr:    errors.New("auth pipe broken"),
			failWriteAt: 1,
			wantErr:     "send AUTH EXTERNAL: auth pipe broken",
		},
		{
			name:        "BEGIN write fails",
			writeErr:    errors.New("begin pipe broken"),
			failWriteAt: 2,
			wantErr:     "send BEGIN: begin pipe broken",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			client, _ := startBus(t, newFakeBus())
			wrapped := &faultyConn{
				Conn:        client,
				deadlineErr: tc.deadlineErr,
				writeErr:    tc.writeErr,
				failWriteAt: tc.failWriteAt,
			}
			conn, err := handshake(t.Context(), wrapped, 1000, time.Minute)
			assertErrorContains(t, err, tc.wantErr)
			if conn != nil {
				t.Fatalf("expected no connection after transport error, got %+v", conn)
			}
		})
	}
}

func TestBoolPropertyReportsDecodeAndEncodeErrors(t *testing.T) {
	t.Parallel()

	bus := newFakeBus()
	bus.get = func(call *message) ([]byte, busAction) {
		return variantReply(call.serial, binary.LittleEndian, 2), busFrame
	}
	conn, stop := connectToBus(t, bus)

	_, err := readProperty(conn, bus, "Healthy")
	assertErrorContains(t, err, "the boolean is 2 instead of 0 or 1")

	_, err = conn.BoolProperty(strings.Repeat("d", maxMessageBytes+1), bus.path, bus.iface, "Ready")
	stop()
	assertErrorContains(t, err, "encode org.freedesktop.DBus.Properties.Get")
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("expected errTooLarge, got %v", err)
	}
}

func TestErrorNamesTheFailure(t *testing.T) {
	t.Parallel()

	if got := (&Error{Name: "com.example.Offline"}).Error(); got != "com.example.Offline" {
		t.Fatalf("expected the bare name, got %q", got)
	}
	if got := (&Error{Name: "com.example.Absent", Message: "no route"}).Error(); got != "com.example.Absent: no route" {
		t.Fatalf("expected the name with the message, got %q", got)
	}
}
