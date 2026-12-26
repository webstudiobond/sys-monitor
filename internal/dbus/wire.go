package dbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	maxMessageBytes = 16 << 10

	maxSignatureBytes = 255

	headerBytes     = 16
	protocolVersion = 1
	structAlignment = 8
)

const (
	invalidMessage = iota
	methodCall
	methodReturn
	errorReply
	signalMessage
)

const (
	fieldPath        = 1
	fieldInterface   = 2
	fieldMember      = 3
	fieldErrorName   = 4
	fieldReplySerial = 5
	fieldDestination = 6
	fieldSender      = 7
	fieldSignature   = 8
	fieldUnixFDs     = 9
)

const (
	typeByte       = 'y'
	typeBoolean    = 'b'
	typeInt16      = 'n'
	typeUint16     = 'q'
	typeInt32      = 'i'
	typeUint32     = 'u'
	typeInt64      = 'x'
	typeUint64     = 't'
	typeDouble     = 'd'
	typeString     = 's'
	typeObjectPath = 'o'
	typeSignature  = 'g'
	typeVariant    = 'v'
	typeUnixFD     = 'h'
)

var errMalformed = errors.New("malformed message")

var errTooLarge = errors.New("a value of the call exceeds the limit of the protocol")

var basicTypes = "ybnqiuxtdsogh"

var signatureTypes = basicTypes + "va(){}"

type message struct {
	path        string
	iface       string
	member      string
	destination string
	signature   string
	errorName   string
	body        []byte
	kind        byte
	serial      uint32
	replySerial uint32
	unixFDs     bool
}

func (m *message) ignorable() bool {
	return m.kind >= signalMessage
}

func encodeMethodCall(serial uint32, destination, path, iface, member, signature string, body []byte) ([]byte, error) {
	header := []struct {
		text string
		code byte
		kind byte
	}{
		{path, fieldPath, typeObjectPath},
		{iface, fieldInterface, typeString},
		{member, fieldMember, typeString},
		{destination, fieldDestination, typeString},
	}
	fields := make([]byte, 0, 144)
	for _, item := range header {
		fields = alignSlice(fields)
		appended, err := appendString(append(fields, item.code, 1, item.kind, 0), item.text)
		if err != nil {
			return nil, err
		}
		fields = appended
	}
	if signature != "" {
		appended, err := appendSignatureField(fields, signature)
		if err != nil {
			return nil, err
		}
		fields = appended
	}

	bodyLength := len(body)
	fieldsLength := len(fields)
	if bodyLength > maxMessageBytes || fieldsLength > maxMessageBytes || headerBytes+alignTo(fieldsLength, structAlignment)+bodyLength > maxMessageBytes {
		return nil, fmt.Errorf("%w: the call to %s.%s has a %d byte header and a %d byte body, the limit is %d",
			errTooLarge, iface, member, fieldsLength, bodyLength, maxMessageBytes)
	}
	frame := make([]byte, headerBytes, headerBytes+fieldsLength+bodyLength+structAlignment-1)
	frame[0] = 'l'
	frame[1] = methodCall
	frame[3] = protocolVersion
	binary.LittleEndian.PutUint32(frame[4:], uint32(bodyLength))
	binary.LittleEndian.PutUint32(frame[8:], serial)
	binary.LittleEndian.PutUint32(frame[12:], uint32(fieldsLength))
	frame = alignSlice(append(frame, fields...))
	return append(frame, body...), nil
}

func appendSignatureField(fields []byte, signature string) ([]byte, error) {
	length := len(signature)
	if length > maxSignatureBytes {
		return nil, fmt.Errorf("%w: a %d byte signature exceeds the limit of %d bytes", errTooLarge, length, maxSignatureBytes)
	}
	fields = alignSlice(fields)
	fields = append(fields, fieldSignature, 1, typeSignature, 0, byte(length))
	fields = append(fields, signature...)
	return append(fields, 0), nil
}

func appendString(data []byte, value string) ([]byte, error) {
	if strings.IndexByte(value, 0) >= 0 {
		return nil, fmt.Errorf("%w: a string holds a NUL byte", errMalformed)
	}
	length := len(value)
	if length > maxMessageBytes {
		return nil, fmt.Errorf("%w: a %d byte string exceeds the limit of %d bytes", errTooLarge, length, maxMessageBytes)
	}
	data = binary.LittleEndian.AppendUint32(data, uint32(length))
	data = append(data, value...)
	return append(data, 0), nil
}

func alignSlice(data []byte) []byte {
	for len(data)%structAlignment != 0 {
		data = append(data, 0)
	}
	return data
}

func encodeStrings(values ...string) ([]byte, error) {
	body := make([]byte, 0, len(values)*8)
	for _, value := range values {
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
		appended, err := appendString(body, value)
		if err != nil {
			return nil, err
		}
		body = appended
	}
	return body, nil
}

func byteOrder(flag byte) (binary.ByteOrder, error) {
	switch flag {
	case 'l':
		return binary.LittleEndian, nil
	case 'B':
		return binary.BigEndian, nil
	default:
		return nil, fmt.Errorf("%w: unknown byte order 0x%02x", errMalformed, flag)
	}
}

func alignTo(value, alignment int) int {
	return (value + alignment - 1) &^ (alignment - 1)
}

func frameLength(prefix []byte) (int, error) {
	order, err := byteOrder(prefix[0])
	if err != nil {
		return 0, err
	}
	padded := (uint64(order.Uint32(prefix[12:])) + structAlignment - 1) &^ (structAlignment - 1)
	total := uint64(headerBytes) + padded + uint64(order.Uint32(prefix[4:]))
	if total > maxMessageBytes {
		return 0, fmt.Errorf("%w: %d bytes exceed the limit of %d", errMalformed, total, maxMessageBytes)
	}
	return int(total), nil
}

func readMessage(reader io.Reader) (*message, binary.ByteOrder, error) {
	prefix := make([]byte, headerBytes)
	if _, err := io.ReadFull(reader, prefix); err != nil {
		return nil, nil, fmt.Errorf("read the message header: %w", err)
	}
	length, err := frameLength(prefix)
	if err != nil {
		return nil, nil, err
	}

	frame := make([]byte, headerBytes, length)
	copy(frame, prefix)
	if _, err := io.ReadFull(reader, frame[headerBytes:length]); err != nil {
		return nil, nil, fmt.Errorf("read a message of %d bytes: %w", length, err)
	}
	return decodeMessage(frame[:length])
}

func decodeMessage(frame []byte) (*message, binary.ByteOrder, error) {
	if len(frame) < headerBytes {
		return nil, nil, fmt.Errorf("%w: %d bytes instead of the %d byte header", errMalformed, len(frame), headerBytes)
	}
	order, err := byteOrder(frame[0])
	if err != nil {
		return nil, nil, err
	}
	if frame[3] != protocolVersion {
		return nil, nil, fmt.Errorf("%w: protocol version %d", errMalformed, frame[3])
	}
	current := &message{kind: frame[1], serial: order.Uint32(frame[8:])}
	if current.serial == 0 {
		return nil, nil, fmt.Errorf("%w: serial 0", errMalformed)
	}

	fields := order.Uint32(frame[12:])
	body := order.Uint32(frame[4:])
	if fields > maxMessageBytes || body > maxMessageBytes {
		return nil, nil, fmt.Errorf("%w: header of %d bytes and body of %d bytes exceed the %d byte limit",
			errMalformed, fields, body, maxMessageBytes)
	}
	fieldsLength := int(fields)
	bodyLength := int(body)
	bodyStart := headerBytes + alignTo(fieldsLength, structAlignment)
	if bodyStart > len(frame) || bodyStart+bodyLength != len(frame) {
		return nil, nil, fmt.Errorf("%w: header of %d bytes and body of %d bytes do not add up to the %d byte frame",
			errMalformed, bodyStart, bodyLength, len(frame))
	}
	if err := decodeFields(order, frame[headerBytes:headerBytes+fieldsLength], current); err != nil {
		return nil, nil, err
	}
	current.body = frame[bodyStart:]
	if current.signature == "" && bodyLength > 0 {
		return nil, nil, fmt.Errorf("%w: a body of %d bytes without a signature", errMalformed, bodyLength)
	}
	return current, order, nil
}
