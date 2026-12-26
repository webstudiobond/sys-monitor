package dbus

import (
	"encoding/binary"
	"errors"
	"slices"
	"testing"
)

func TestDecodeFieldsSkipsUnknownFieldCodesOfEveryBasicType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		value     []byte
		kind      byte
		alignment int
	}{
		{name: "a byte", kind: typeByte, alignment: 1, value: []byte{9}},
		{name: "a boolean", kind: typeBoolean, alignment: 4, value: []byte{1, 0, 0, 0}},
		{name: "an int16", kind: typeInt16, alignment: 2, value: []byte{42, 0}},
		{name: "a uint16", kind: typeUint16, alignment: 2, value: []byte{42, 0}},
		{name: "an int32", kind: typeInt32, alignment: 4, value: []byte{7, 0, 0, 0}},
		{name: "a uint32", kind: typeUint32, alignment: 4, value: []byte{7, 0, 0, 0}},
		{name: "an int64", kind: typeInt64, alignment: 8, value: make([]byte, 8)},
		{name: "a uint64", kind: typeUint64, alignment: 8, value: make([]byte, 8)},
		{name: "a double", kind: typeDouble, alignment: 8, value: make([]byte, 8)},
		{name: "a string", kind: typeString, alignment: 4, value: []byte{3, 0, 0, 0, 'y', 'e', 's', 0}},
		{name: "an object path", kind: typeObjectPath, alignment: 4, value: []byte{1, 0, 0, 0, '/', 0}},
		{name: "a signature", kind: typeSignature, alignment: 1, value: []byte{1, typeUint32, 0}},
		{name: "a unix file descriptor", kind: typeUnixFD, alignment: 4, value: []byte{1, 0, 0, 0}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			unknown := rawField(64, tc.kind, tc.alignment, tc.value)
			known := rawField(fieldReplySerial, typeUint32, 4, []byte{5, 0, 0, 0})
			current := &message{}
			if err := decodeFields(binary.LittleEndian, slices.Concat(unknown, known), current); err != nil {
				t.Fatalf("expected the unknown field to be skipped, got %v", err)
			}
			if current.replySerial != 5 {
				t.Fatalf("expected the field after the unknown one to be read, got %+v", current)
			}
		})
	}

	trailingFD := rawField(64, typeUnixFD, 4, []byte{7, 0, 0, 0})
	if err := decodeFields(binary.LittleEndian, trailingFD, &message{}); err != nil {
		t.Fatalf("expected a trailing unknown unix file descriptor field to decode cleanly, got %v", err)
	}
}

func TestDecodeFieldRejectsMalformedFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wantErr string
		data    []byte
	}{
		{
			name:    "a composite type",
			wantErr: `header field 64 holds the type "av" instead of one basic type`,
			data:    []byte{64, 2, 'a', 'v', 0, 0, 0, 0},
		},
		{
			name:    "a variant type",
			wantErr: `header field 64 holds the type "v" instead of one basic type`,
			data:    []byte{64, 1, typeVariant, 0, 1, typeByte, 0, 9},
		},
		{
			name:    "a unix file descriptor beyond the field",
			wantErr: "header field 65: the 4 byte value runs past the end",
			data:    []byte{65, 1, typeUnixFD, 0},
		},
		{
			name:    "a string length that overflows",
			wantErr: "header field 64: a string runs past the end",
			data:    []byte{64, 1, typeString, 0, 0xff, 0xff, 0xff, 0xff, 0},
		},
		{
			name:    "the INVALID field code",
			wantErr: "the INVALID header field code appears",
			data:    []byte{0, 1, typeByte, 0, 7, 0, 0, 0},
		},
		{
			name:    "a missing signature",
			wantErr: "header field 64: a signature length runs past the end",
			data:    []byte{64},
		},
		{
			name:    "a signature beyond the field",
			wantErr: "header field 64: a signature runs past the end",
			data:    []byte{64, 5, typeUint32},
		},
		{
			name:    "a signature with an unknown type code",
			wantErr: "header field 64: a signature is not terminated by NUL or holds unknown type codes",
			data:    []byte{64, 1, 'z', 0, 0, 0, 0, 0},
		},
		{
			name:    "a signature without NUL",
			wantErr: "header field 64: a signature is not terminated by NUL or holds unknown type codes",
			data:    []byte{64, 1, typeUint32, 1, 0, 0, 0, 0},
		},
		{
			name:    "a byte beyond the field",
			wantErr: "header field 64: the 1 byte value runs past the end",
			data:    []byte{64, 1, typeByte, 0},
		},
		{
			name:    "a uint16 beyond the field",
			wantErr: "header field 64: the 2 byte value runs past the end",
			data:    []byte{64, 1, typeUint16, 0},
		},
		{
			name:    "a uint32 beyond the field",
			wantErr: "header field 64: the 4 byte value runs past the end",
			data:    []byte{64, 1, typeUint32, 0},
		},
		{
			name:    "a uint64 beyond the field",
			wantErr: "header field 64: the 8 byte value runs past the end",
			data:    []byte{64, 1, typeUint64, 0},
		},
		{
			name:    "a string length beyond the field",
			wantErr: "header field 64: the 4 byte value runs past the end",
			data:    []byte{64, 1, typeString, 0, 1},
		},
		{
			name:    "a string beyond the field",
			wantErr: "header field 64: a string runs past the end",
			data:    []byte{64, 1, typeString, 0, 5, 0, 0, 0, 'h', 'i', 0},
		},
		{
			name:    "a string with an embedded NUL",
			wantErr: "header field 64: a string is not terminated by its only NUL byte",
			data:    []byte{64, 1, typeString, 0, 3, 0, 0, 0, 'h', 0, 'i', 0},
		},
		{
			name:    "a string without NUL",
			wantErr: "header field 64: a string is not terminated by its only NUL byte",
			data:    []byte{64, 1, typeString, 0, 2, 0, 0, 0, 'h', 'i', 1},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := decodeFields(binary.LittleEndian, tc.data, &message{})
			assertErrorContains(t, err, tc.wantErr)
			if !errors.Is(err, errMalformed) {
				t.Fatalf("expected a malformed message, got %v", err)
			}
		})
	}
}

func TestDecodeFieldsChecksThePaddingAfterTheLastField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wantErr string
		tail    []byte
	}{
		{name: "padding included in the array length", tail: []byte{0}},
		{name: "a stray byte", wantErr: "stray data after the last header field (1 bytes)", tail: []byte{1}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			data := slices.Concat([]byte{64, 1, typeByte, 0, 9}, tc.tail)
			current := &message{}
			err := decodeFields(binary.BigEndian, data, current)
			if tc.wantErr != "" {
				assertErrorContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("expected the padding after the last field to pass, got %v", err)
			}
		})
	}
}

func TestStoreChecksTheTypeOfEveryKnownField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		stored  func(current *message) string
		name    string
		wantErr string
		code    byte
		kind    byte
	}{
		{
			name:   "an object path",
			code:   fieldPath,
			kind:   typeObjectPath,
			stored: func(current *message) string { return current.path },
		},
		{
			name:   "an interface",
			code:   fieldInterface,
			kind:   typeString,
			stored: func(current *message) string { return current.iface },
		},
		{
			name:   "a member",
			code:   fieldMember,
			kind:   typeString,
			stored: func(current *message) string { return current.member },
		},
		{
			name:   "an error name",
			code:   fieldErrorName,
			kind:   typeString,
			stored: func(current *message) string { return current.errorName },
		},
		{
			name:   "a destination",
			code:   fieldDestination,
			kind:   typeString,
			stored: func(current *message) string { return current.destination },
		},
		{
			name:   "a signature",
			code:   fieldSignature,
			kind:   typeSignature,
			stored: func(current *message) string { return current.signature },
		},
		{name: "a path of the wrong type", code: fieldPath, kind: typeString, wantErr: `header field 1 holds "s" instead of "o"`},
		{name: "an interface of the wrong type", code: fieldInterface, kind: typeObjectPath, wantErr: `header field 2 holds "o" instead of "s"`},
		{name: "a member of the wrong type", code: fieldMember, kind: typeObjectPath, wantErr: `header field 3 holds "o" instead of "s"`},
		{name: "an error name of the wrong type", code: fieldErrorName, kind: typeObjectPath, wantErr: `header field 4 holds "o" instead of "s"`},
		{name: "a reply serial of the wrong type", code: fieldReplySerial, kind: typeString, wantErr: `header field 5 holds "s" instead of "u"`},
		{name: "a destination of the wrong type", code: fieldDestination, kind: typeObjectPath, wantErr: `header field 6 holds "o" instead of "s"`},
		{name: "a sender of the wrong type", code: fieldSender, kind: typeObjectPath, wantErr: `header field 7 holds "o" instead of "s"`},
		{name: "a signature of the wrong type", code: fieldSignature, kind: typeString, wantErr: `header field 8 holds "s" instead of "g"`},
		{name: "a file descriptor count of the wrong type", code: fieldUnixFDs, kind: typeUint16, wantErr: `header field 9 holds "q" instead of "u"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			current := &message{}
			err := current.store(tc.code, tc.kind, "value", 7)
			if tc.wantErr != "" {
				assertErrorContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("expected the field of the right type to pass, got %v", err)
			}
			if tc.stored(current) != "value" {
				t.Fatalf("expected the value to be stored, got %+v", current)
			}
		})
	}
}

func TestStoreValidatesTheRemainingFields(t *testing.T) {
	t.Parallel()

	current := &message{}
	if err := current.store(fieldReplySerial, typeUint32, "", 7); err != nil || current.replySerial != 7 {
		t.Fatalf("expected the reply serial to be stored, got %+v, %v", current, err)
	}
	if err := current.store(fieldUnixFDs, typeUint32, "", 1); err != nil || !current.unixFDs {
		t.Fatalf("expected the file descriptors to be flagged, got %+v, %v", current, err)
	}
	if err := current.store(fieldUnixFDs, typeUint32, "", 0); err != nil || current.unixFDs {
		t.Fatalf("expected zero file descriptors to stay clear, got %+v, %v", current, err)
	}
	if err := current.store(fieldSender, typeString, "sender", 0); err != nil {
		t.Fatalf("expected a well-formed sender to pass, got %v", err)
	}
}
