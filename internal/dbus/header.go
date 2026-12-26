package dbus

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func decodeFields(order binary.ByteOrder, data []byte, current *message) error {
	for offset := 0; offset < len(data); {
		start := alignTo(offset, structAlignment)
		if start >= len(data) {
			if !onlyZeroBytes(data[offset:]) {
				return fmt.Errorf("%w: stray data after the last header field (%d bytes)", errMalformed, len(data)-offset)
			}
			return nil
		}
		next, err := decodeField(order, data, start, current)
		if err != nil {
			return err
		}
		offset = next
	}
	return nil
}

func onlyZeroBytes(data []byte) bool {
	return bytes.Count(data, []byte{0}) == len(data)
}

func decodeField(order binary.ByteOrder, data []byte, offset int, current *message) (int, error) {
	code := data[offset]
	kind, offset, err := readSignature(data, offset+1)
	if err != nil {
		return 0, fmt.Errorf("%w: header field %d: %w", errMalformed, code, err)
	}
	if len(kind) != 1 || !isBasicType(kind[0]) {
		return 0, fmt.Errorf("%w: header field %d holds the type %q instead of one basic type", errMalformed, code, kind)
	}

	var text string
	var number uint32
	switch kind[0] {
	case typeByte:
		number, offset, err = readByte(data, offset)
	case typeBoolean, typeUint32, typeInt32, typeUnixFD:
		number, offset, err = readUint32(order, data, offset)
	case typeInt16, typeUint16:
		offset, err = skipFixed(data, offset, 2)
	case typeInt64, typeUint64, typeDouble:
		offset, err = skipFixed(data, offset, 8)
	case typeString, typeObjectPath:
		text, offset, err = readString(order, data, offset)
	case typeSignature:
		text, offset, err = readSignature(data, offset)
	}
	if err != nil {
		return 0, fmt.Errorf("%w: header field %d: %w", errMalformed, code, err)
	}
	if err := current.store(code, kind[0], text, number); err != nil {
		return 0, err
	}
	return offset, nil
}

func isBasicType(code byte) bool {
	return strings.IndexByte(basicTypes, code) >= 0
}

func (m *message) store(code, kind byte, text string, number uint32) error {
	var err error
	switch code {
	case fieldPath:
		m.path, err = typed(kind, typeObjectPath, text, code)
	case fieldInterface:
		m.iface, err = typed(kind, typeString, text, code)
	case fieldMember:
		m.member, err = typed(kind, typeString, text, code)
	case fieldErrorName:
		m.errorName, err = typed(kind, typeString, text, code)
	case fieldReplySerial:
		m.replySerial, err = counted(kind, number, code)
	case fieldDestination:
		m.destination, err = typed(kind, typeString, text, code)
	case fieldSignature:
		m.signature, err = typed(kind, typeSignature, text, code)
	case fieldUnixFDs:
		m.unixFDs, err = flagged(kind, number, code)
	case fieldSender:
		_, err = typed(kind, typeString, text, code)
	case 0:
		err = fmt.Errorf("%w: the INVALID header field code appears", errMalformed)
	}
	return err
}

func typed(kind, want byte, text string, code byte) (string, error) {
	if kind != want {
		return "", fmt.Errorf("%w: header field %d holds %q instead of %q", errMalformed, code, string(kind), string(want))
	}
	return text, nil
}

func counted(kind byte, number uint32, code byte) (uint32, error) {
	if kind != typeUint32 {
		return 0, fmt.Errorf("%w: header field %d holds %q instead of %q", errMalformed, code, string(kind), string(typeUint32))
	}
	return number, nil
}

func flagged(kind byte, number uint32, code byte) (bool, error) {
	count, err := counted(kind, number, code)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func alignOffset(data []byte, offset, size int) (int, error) {
	offset = alignTo(offset, size)
	if offset+size > len(data) {
		return 0, fmt.Errorf("the %d byte value runs past the end", size)
	}
	return offset, nil
}

func skipFixed(data []byte, offset, size int) (int, error) {
	offset, err := alignOffset(data, offset, size)
	return offset + size, err
}

func readByte(data []byte, offset int) (value uint32, next int, err error) {
	next, err = alignOffset(data, offset, 1)
	if err != nil {
		return 0, 0, err
	}
	return uint32(data[next]), next + 1, nil
}

func readUint32(order binary.ByteOrder, data []byte, offset int) (value uint32, next int, err error) {
	next, err = alignOffset(data, offset, 4)
	if err != nil {
		return 0, 0, err
	}
	return order.Uint32(data[next:]), next + 4, nil
}

func readString(order binary.ByteOrder, data []byte, offset int) (text string, next int, err error) {
	var length uint32
	length, next, err = readUint32(order, data, offset)
	if err != nil {
		return "", 0, err
	}
	if length > maxMessageBytes || int(length) >= len(data)-next {
		return "", 0, errors.New("a string runs past the end")
	}
	end := next + int(length)
	raw := data[next:end]
	if data[end] != 0 || bytes.IndexByte(raw, 0) >= 0 {
		return "", 0, errors.New("a string is not terminated by its only NUL byte")
	}
	return string(raw), end + 1, nil
}

func readSignature(data []byte, offset int) (signature string, next int, err error) {
	if offset >= len(data) {
		return "", 0, errors.New("a signature length runs past the end")
	}
	end := offset + 1 + int(data[offset])
	if end+1 > len(data) {
		return "", 0, errors.New("a signature runs past the end")
	}
	raw := data[offset+1 : end]
	if data[end] != 0 || !containsOnly(raw, signatureTypes) {
		return "", 0, errors.New("a signature is not terminated by NUL or holds unknown type codes")
	}
	return string(raw), end + 1, nil
}

func containsOnly(data []byte, allowed string) bool {
	return slices.IndexFunc(data, func(code byte) bool { return strings.IndexByte(allowed, code) < 0 }) < 0
}
