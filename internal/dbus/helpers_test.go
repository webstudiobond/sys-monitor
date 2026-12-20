package dbus

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type busAction uint8

const (
	busDefault busAction = iota
	busFrame
	busHangUp
	busHold
)

type testField struct {
	text   string
	number uint32
	code   byte
	kind   byte
}

func textField(code, kind byte, text string) testField {
	return testField{text: text, code: code, kind: kind}
}

func valueField(code byte, number uint32) testField {
	return testField{number: number, code: code, kind: typeUint32}
}

func orderFlag(order binary.ByteOrder) byte {
	if order == binary.BigEndian {
		return 'B'
	}
	return 'l'
}

func padFrame(frame []byte) []byte {
	for len(frame)%structAlignment != 0 {
		frame = append(frame, 0)
	}
	return frame
}

func appendUint32(data []byte, order binary.ByteOrder, value uint32) []byte {
	var number [4]byte
	order.PutUint32(number[:], value)
	return append(data, number[:]...)
}

func shortLength(length int) uint32 {
	if length < 0 || length > maxMessageBytes {
		panic("the reference encoder handles only values within the message limit")
	}
	return uint32(length)
}

func byteLength(length int) byte {
	if length < 0 || length > maxSignatureBytes {
		panic("the reference encoder handles only signatures within the protocol limit")
	}
	return byte(length)
}

func buildMessage(kind byte, fields []testField, body []byte, order binary.ByteOrder) []byte {
	frame := []byte{orderFlag(order), kind, 0, protocolVersion}
	frame = appendUint32(frame, order, shortLength(len(body)))
	frame = appendUint32(frame, order, 1)
	lengthAt := len(frame)
	frame = appendUint32(frame, order, 0)

	for _, item := range fields {
		frame = padFrame(frame)
		frame = append(frame, item.code, 1, item.kind, 0)
		switch item.kind {
		case typeBoolean, typeInt32, typeUint32:
			frame = appendUint32(frame, order, item.number)
		case typeString, typeObjectPath:
			frame = appendUint32(frame, order, shortLength(len(item.text)))
			frame = append(frame, item.text...)
			frame = append(frame, 0)
		case typeSignature:
			frame = append(frame, byteLength(len(item.text)))
			frame = append(frame, item.text...)
			frame = append(frame, 0)
		}
	}
	order.PutUint32(frame[lengthAt:], shortLength(len(frame)-headerBytes))
	return append(padFrame(frame), body...)
}

func buildStrings(order binary.ByteOrder, values ...string) []byte {
	body := make([]byte, 0, len(values)*8)
	for _, value := range values {
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
		body = appendUint32(body, order, shortLength(len(value)))
		body = append(body, value...)
		body = append(body, 0)
	}
	return body
}

func buildVariant(order binary.ByteOrder, value uint32) []byte {
	body := []byte{1, typeBoolean, 0, 0}
	return appendUint32(body, order, value)
}

func buildPrefix(order binary.ByteOrder, bodyLength, serial, fieldsLength uint32) []byte {
	prefix := []byte{orderFlag(order), methodReturn, 0, protocolVersion}
	prefix = appendUint32(prefix, order, bodyLength)
	prefix = appendUint32(prefix, order, serial)
	return appendUint32(prefix, order, fieldsLength)
}

func unknownOrderFrame(order binary.ByteOrder) []byte {
	frame := buildPrefix(order, 0, 1, 0)
	frame[0] = 'x'
	return frame
}

func rawField(code, kind byte, alignment int, value []byte) []byte {
	field := []byte{code, 1, kind, 0}
	for len(field)%alignment != 0 {
		field = append(field, 0)
	}
	field = append(field, value...)
	return padFrame(field)
}

func replyFields(serial uint32, signature string, extra ...testField) []testField {
	return append([]testField{
		valueField(fieldReplySerial, serial),
		textField(fieldSender, typeString, ":1.12"),
		textField(fieldDestination, typeString, ":1.7"),
		textField(fieldSignature, typeSignature, signature),
	}, extra...)
}

func signalFrame(order binary.ByteOrder, argument string) []byte {
	fields := []testField{
		textField(fieldPath, typeObjectPath, busObjectPath),
		textField(fieldInterface, typeString, busInterface),
		textField(fieldMember, typeString, "NameAcquired"),
		textField(fieldSender, typeString, busDestination),
		textField(fieldSignature, typeSignature, "s"),
	}
	return buildMessage(signalMessage, fields, buildStrings(order, argument), order)
}

func variantReply(serial uint32, order binary.ByteOrder, value uint32) []byte {
	return buildMessage(methodReturn, replyFields(serial, "v"), buildVariant(order, value), order)
}

func unavailableReply(serial uint32, explanation string) []byte {
	fields := replyFields(serial, "s", textField(fieldErrorName, typeString, "com.example.Unavailable"))
	var body []byte
	if explanation != "" {
		body = buildStrings(binary.LittleEndian, explanation)
	}
	return buildMessage(errorReply, fields, body, binary.LittleEndian)
}

func assertErrorContains(t *testing.T, err error, want string) {
	t.Helper()

	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected an error containing %q, got %v", want, err)
	}
}

type fakeBus struct {
	order      binary.ByteOrder
	get        func(call *message) ([]byte, busAction)
	hello      func(call *message) ([]byte, busAction)
	properties map[string]bool

	destination string
	iface       string
	path        string
	auth        string
	authLine    string

	requests []string

	last message

	mu      sync.Mutex
	hangUp  bool
	leading byte
}

func newFakeBus() *fakeBus {
	return &fakeBus{
		properties:  map[string]bool{},
		auth:        "OK 1234deadbeefdeadbeefdeadbeefdeadbeef",
		order:       binary.LittleEndian,
		destination: "com.example.clock",
		iface:       "com.example.clock",
		path:        "/com/example/clock",
	}
}

func (b *fakeBus) serve(stream net.Conn) error {
	err := b.session(stream)
	return errors.Join(err, stream.Close())
}

func (b *fakeBus) session(stream net.Conn) error {
	reader := bufio.NewReader(stream)
	leading := make([]byte, 1)
	if _, err := io.ReadFull(reader, leading); err != nil {
		return err
	}
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.leading, b.authLine = leading[0], strings.TrimRight(string(line), "\r\n")
	b.mu.Unlock()

	if b.hangUp {
		return errors.New("the fake bus hangs up before the authentication reply")
	}
	if _, err := io.WriteString(stream, b.auth+"\r\n"); err != nil {
		return err
	}
	if _, err := reader.ReadSlice('\n'); err != nil {
		return err
	}

	for {
		call, _, err := readMessage(reader)
		if err != nil {
			return err
		}
		b.mu.Lock()
		b.requests = append(b.requests, call.member)
		b.last = *call
		b.mu.Unlock()

		reply, action := b.answer(call), busDefault
		hook := b.get
		if call.iface == busInterface {
			hook = b.hello
		}
		if hook != nil {
			reply, action = hook(call)
		}
		switch action {
		case busHold:
			_, err := io.Copy(io.Discard, stream)
			return err
		case busHangUp:
			return errors.New("the fake bus hangs up without a reply")
		case busFrame:
		}
		if _, err := stream.Write(reply); err != nil {
			return err
		}
	}
}

func (b *fakeBus) answer(call *message) []byte {
	switch call.iface {
	case busInterface:
		return buildMessage(methodReturn, replyFields(call.serial, "s"), buildStrings(b.order, ":1.7"), b.order)
	case propertiesInterface:
		return variantReply(call.serial, b.order, b.propertyValue(call))
	}
	fields := replyFields(call.serial, "s", textField(fieldErrorName, typeString, "com.example.UnknownMethod"))
	return buildMessage(errorReply, fields, buildStrings(b.order, "the fake bus knows no such method"), b.order)
}

func (b *fakeBus) propertyValue(call *message) uint32 {
	interfaceLength := int(binary.LittleEndian.Uint32(call.body))
	nameStart := (4 + interfaceLength + 1 + 3) &^ 3
	if b.properties[string(call.body[nameStart+4:len(call.body)-1])] {
		return 1
	}
	return 0
}

func (b *fakeBus) state() (leading byte, authLine string, last message, requests []string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.leading, b.authLine, b.last, b.requests
}

func startBus(t *testing.T, bus *fakeBus) (client net.Conn, stop func()) {
	t.Helper()

	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- bus.serve(server)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := errors.Join(client.Close(), server.Close()); err != nil {
				t.Errorf("close the fake bus: %v", err)
			}
			select {
			case err := <-done:
				t.Logf("the fake bus ended: %v", err)
			case <-time.After(5 * time.Second):
				t.Error("the fake bus did not stop")
			}
		})
	}
	t.Cleanup(stop)
	return client, stop
}

func connectToBus(t *testing.T, bus *fakeBus) (conn *Conn, stop func()) {
	t.Helper()

	client, stop := startBus(t, bus)
	conn, err := handshake(t.Context(), client, 1000, time.Minute)
	if err != nil {
		stop()
		t.Fatalf("connect to the fake bus: %v", err)
	}
	return conn, stop
}

func readProperty(conn *Conn, bus *fakeBus, name string) (bool, error) {
	return conn.BoolProperty(bus.destination, bus.path, bus.iface, name)
}

type faultyConn struct {
	net.Conn
	deadlineErr error
	writeErr    error
	failWriteAt int
	writes      int
}

func (c *faultyConn) SetDeadline(deadline time.Time) error {
	if c.deadlineErr != nil {
		return c.deadlineErr
	}
	return c.Conn.SetDeadline(deadline)
}

func (c *faultyConn) Write(data []byte) (int, error) {
	c.writes++
	if c.writeErr != nil && c.writes == c.failWriteAt {
		return 0, c.writeErr
	}
	return c.Conn.Write(data)
}
