// Package dbus speaks just enough of the D-Bus wire protocol over the Unix socket of the system
// message bus to read a property of a system service without starting a process for it.
//
// The client opens a connection per request, authenticates as the effective user, calls Hello,
// reads the property, and closes. Every message it deals with is small, so it keeps the protocol
// within hard limits: it reads at most 16 KiB per message and 512 bytes per authentication line,
// skips at most 16 messages that are not the reply, and refuses to send a string, header, or body
// beyond 16 KiB or a signature beyond 255 bytes. Anything else ends the request with an error.
package dbus

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	// SystemSocket is where the system message bus listens for local clients.
	SystemSocket = "/run/dbus/system_bus_socket"

	sessionTimeout     = 20 * time.Second
	maxAuthLineBytes   = 512
	maxSkippedMessages = 16

	busDestination = "org.freedesktop.DBus"
	busObjectPath  = "/org/freedesktop/DBus"
	busInterface   = "org.freedesktop.DBus"

	propertiesInterface = "org.freedesktop.DBus.Properties"
)

var errTooManySignals = errors.New("more signals arrived before a reply than the limit allows")

// Conn is an authenticated connection to the system message bus used by one goroutine at a
// time. One deadline, set when the connection is established, bounds the whole session, so even
// a service that the bus has to activate first cannot keep the caller waiting indefinitely.
type Conn struct {
	reader *bufio.Reader
	stop   func() bool
	conn   net.Conn
	err    error
	serial uint32
	once   sync.Once
}

// Error is a reply of type ERROR from the message bus or from a service.
type Error struct {
	Name    string
	Message string
}

// Error names the failed operation together with the explanation of the bus or the service.
func (e *Error) Error() string {
	if e.Message == "" {
		return e.Name
	}
	return e.Name + ": " + e.Message
}

// ConnectSystem connects to the system message bus, authenticates as the effective user, and
// registers with Hello. The connection closes itself once ctx ends.
func ConnectSystem(ctx context.Context) (*Conn, error) {
	return connect(ctx, SystemSocket, os.Geteuid(), sessionTimeout)
}

func connect(ctx context.Context, socket string, uid int, timeout time.Duration) (*Conn, error) {
	dialer := net.Dialer{Timeout: timeout}
	stream, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", socket, err)
	}
	return handshake(ctx, stream, uid, timeout)
}

func handshake(ctx context.Context, stream net.Conn, uid int, timeout time.Duration) (*Conn, error) {
	conn := &Conn{conn: stream, reader: bufio.NewReaderSize(stream, maxAuthLineBytes+2)}
	conn.stop = context.AfterFunc(ctx, conn.close)
	if err := conn.start(uid, timeout); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return conn, nil
}

func (c *Conn) start(uid int, timeout time.Duration) error {
	if err := c.conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return fmt.Errorf("bound the bus session: %w", err)
	}
	if err := c.authenticate(uid); err != nil {
		return err
	}
	return c.hello()
}

// Close releases the connection; it is safe to call more than once.
func (c *Conn) Close() error {
	c.stop()
	c.close()
	return c.err
}

func (c *Conn) close() {
	c.once.Do(func() { c.err = c.conn.Close() })
}

func (c *Conn) authenticate(uid int) error {
	identity := hex.EncodeToString([]byte(strconv.Itoa(uid)))
	if _, err := c.conn.Write([]byte("\x00AUTH EXTERNAL " + identity + "\r\n")); err != nil {
		return fmt.Errorf("send AUTH EXTERNAL: %w", err)
	}
	line, err := c.readAuthLine()
	if err != nil {
		return err
	}
	if line != "OK" && !strings.HasPrefix(line, "OK ") {
		return fmt.Errorf("the system bus rejected EXTERNAL authentication with %q", line)
	}
	if _, err := c.conn.Write([]byte("BEGIN\r\n")); err != nil {
		return fmt.Errorf("send BEGIN: %w", err)
	}
	return nil
}

func (c *Conn) readAuthLine() (string, error) {
	line, err := c.reader.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", fmt.Errorf("the system bus sent an authentication line longer than %d bytes", maxAuthLineBytes)
	}
	if err != nil {
		return "", fmt.Errorf("read the authentication reply: %w", err)
	}
	return printable.Clip(strings.TrimRight(string(line), "\r\n"), maxAuthLineBytes), nil
}

func (c *Conn) hello() error {
	reply, order, err := c.call(busDestination, busObjectPath, busInterface, "Hello", "", nil)
	if err != nil {
		return fmt.Errorf("register on the system bus: %w", err)
	}
	name, err := decodeString(reply, order)
	if err != nil {
		return fmt.Errorf("register on the system bus: %w", err)
	}
	if !strings.HasPrefix(name, ":") {
		return fmt.Errorf("register on the system bus: the bus assigned the unexpected name %q", printable.Clip(name, maxErrorBytes))
	}
	return nil
}

// BoolProperty returns the boolean property name of the given interface on the object at path of
// the service that owns destination on the system bus.
func (c *Conn) BoolProperty(destination, path, iface, name string) (bool, error) {
	property := iface + "." + name
	body, err := encodeStrings(iface, name)
	if err != nil {
		return false, fmt.Errorf("get %s: %w", property, err)
	}
	reply, order, err := c.call(destination, path, propertiesInterface, "Get", "ss", body)
	if err != nil {
		return false, fmt.Errorf("get %s: %w", property, err)
	}
	value, err := decodeBool(reply, order)
	if err != nil {
		return false, fmt.Errorf("get %s: %w", property, err)
	}
	return value, nil
}

func (c *Conn) call(destination, path, iface, member, signature string, body []byte) (*message, binary.ByteOrder, error) {
	c.serial++
	serial := c.serial
	frame, err := encodeMethodCall(serial, destination, path, iface, member, signature, body)
	if err != nil {
		return nil, nil, fmt.Errorf("encode %s.%s: %w", iface, member, err)
	}
	if _, err := c.conn.Write(frame); err != nil {
		return nil, nil, fmt.Errorf("send %s.%s: %w", iface, member, err)
	}

	for range maxSkippedMessages + 1 {
		reply, order, err := readMessage(c.reader)
		if err != nil {
			return nil, nil, fmt.Errorf("receive the reply to %s.%s: %w", iface, member, err)
		}
		if !reply.ignorable() {
			if err := settle(reply, order, serial); err != nil {
				return nil, nil, err
			}
			return reply, order, nil
		}
	}
	return nil, nil, fmt.Errorf("%w while waiting for the reply to %s.%s", errTooManySignals, iface, member)
}
