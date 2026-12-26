package dbus

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestEncodeMethodCallLaysOutTheWireFormat(t *testing.T) {
	t.Parallel()

	hello, err := encodeMethodCall(1, busDestination, busObjectPath, busInterface, "Hello", "", nil)
	if err != nil {
		t.Fatalf("encode the Hello call: %v", err)
	}
	wantHello := "6c01000100000000010000006d000000" +
		"01016f00150000002f6f72672f667265656465736b746f702f44427573000000" +
		"02017300140000006f72672e667265656465736b746f702e4442757300000000" +
		"030173000500000048656c6c6f000000" +
		"06017300140000006f72672e667265656465736b746f702e4442757300000000"
	if got := hex.EncodeToString(hello); got != wantHello {
		t.Fatalf("expected the Hello message\n%s\ngot\n%s", wantHello, got)
	}
	refHello := buildMessage(methodCall, []testField{
		textField(fieldPath, typeObjectPath, busObjectPath),
		textField(fieldInterface, typeString, busInterface),
		textField(fieldMember, typeString, "Hello"),
		textField(fieldDestination, typeString, busDestination),
	}, nil, binary.LittleEndian)
	if !slices.Equal(hello, refHello) {
		t.Fatalf("expected the Hello message to match the reference encoder\n%x\ngot\n%x", refHello, hello)
	}
}

func TestEncodeStringsAlignsEveryValue(t *testing.T) {
	t.Parallel()

	body, err := encodeStrings("com.example.timekeeper", "Synchronized")
	if err != nil {
		t.Fatalf("encode the strings: %v", err)
	}
	want := "16000000636f6d2e6578616d706c652e74696d656b65657065720000" +
		"0c00000053796e6368726f6e697a656400"
	if got := hex.EncodeToString(body); got != want {
		t.Fatalf("expected the two aligned strings\n%s\ngot\n%s", want, got)
	}
	body, err = encodeStrings("ab")
	if err != nil || len(body) != 7 || !slices.Equal(body, []byte{2, 0, 0, 0, 'a', 'b', 0}) {
		t.Fatalf("expected a single string without padding, got %x, %v", body, err)
	}
	if body, err = encodeStrings(); err != nil || len(body) != 0 {
		t.Fatalf("expected no bytes without values, got %x, %v", body, err)
	}
	if _, err = encodeStrings("bad\x00value"); !errors.Is(err, errMalformed) {
		t.Fatalf("expected embedded NUL in encodeStrings to be rejected, got %v", err)
	}
	if _, err = encodeMethodCall(1, "com.example.alpha", "/com/example/alpha\x00bad", "com.example.alpha", "Poke", "", nil); !errors.Is(err, errMalformed) {
		t.Fatalf("expected embedded NUL in encodeMethodCall to be rejected, got %v", err)
	}
}

func TestEncodeMethodCallMatchesTheReferenceEncoder(t *testing.T) {
	t.Parallel()

	order := binary.LittleEndian
	body, err := encodeStrings("com.example.ticker", "Adjusted")
	if err != nil {
		t.Fatalf("encode the strings: %v", err)
	}
	fields := []testField{
		textField(fieldPath, typeObjectPath, "/com/example/alarms"),
		textField(fieldInterface, typeString, "com.example.timekeeper"),
		textField(fieldMember, typeString, "Get"),
		textField(fieldDestination, typeString, "com.example.alarms"),
		textField(fieldSignature, typeSignature, "ss"),
	}
	want := buildMessage(methodCall, fields, body, order)
	binary.LittleEndian.PutUint32(want[8:12], 7)

	got, err := encodeMethodCall(7, "com.example.alarms", "/com/example/alarms", "com.example.timekeeper", "Get", "ss", body)
	if err != nil {
		t.Fatalf("encode the call: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("expected the reference layout\n%x\ngot\n%x", want, got)
	}
	if len(got) != 173 || binary.LittleEndian.Uint32(got[4:8]) != 37 || binary.LittleEndian.Uint32(got[12:16]) != 120 {
		t.Fatalf("expected a 173 byte call with a 120 byte header and a 37 byte body, got %d bytes, header %d, body %d",
			len(got), binary.LittleEndian.Uint32(got[12:16]), binary.LittleEndian.Uint32(got[4:8]))
	}
	if !slices.Equal(got[128:136], []byte{fieldSignature, 1, typeSignature, 0, 2, 's', 's', 0}) {
		t.Fatalf("expected the signature field right before the body, got %x", got[128:136])
	}

	singleBody, err := encodeStrings("com.example.ticker")
	if err != nil {
		t.Fatalf("encode the string: %v", err)
	}
	singleFields := []testField{
		textField(fieldPath, typeObjectPath, "/com/example/alarms"),
		textField(fieldInterface, typeString, "com.example.timekeeper"),
		textField(fieldMember, typeString, "Get"),
		textField(fieldDestination, typeString, "com.example.alarms"),
		textField(fieldSignature, typeSignature, "s"),
	}
	wantSingle := buildMessage(methodCall, singleFields, singleBody, order)
	binary.LittleEndian.PutUint32(wantSingle[8:12], 8)
	gotSingle, err := encodeMethodCall(8, "com.example.alarms", "/com/example/alarms", "com.example.timekeeper", "Get", "s", singleBody)
	if err != nil {
		t.Fatalf("encode the single-string call: %v", err)
	}
	if !slices.Equal(gotSingle, wantSingle) || binary.LittleEndian.Uint32(gotSingle[12:16]) != 119 {
		t.Fatalf("expected an unpadded 119 byte header matching the reference encoder, got header %d", binary.LittleEndian.Uint32(gotSingle[12:16]))
	}
}

func TestEncodeMethodCallRejectsValuesBeyondTheLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		path      string
		signature string
		wantErr   string
		body      []byte
	}{
		{
			name:    "a string beyond the message limit",
			path:    "/" + strings.Repeat("p", maxMessageBytes),
			wantErr: "a 16385 byte string exceeds the limit of 16384 bytes",
		},
		{
			name:    "a header beyond the message limit",
			path:    "/" + strings.Repeat("p", 8180) + "/" + strings.Repeat("q", 8180),
			wantErr: "the call to com.example.alpha.Poke has a 16450 byte header and a 0 byte body, the limit is 16384",
		},
		{
			name:      "a signature beyond the protocol limit",
			signature: strings.Repeat("s", maxSignatureBytes+1),
			wantErr:   "a 256 byte signature exceeds the limit of 255 bytes",
		},
		{
			name:    "a body beyond the message limit",
			wantErr: "the call to com.example.alpha.Poke has a 90 byte header and a 16385 byte body, the limit is 16384",
			body:    make([]byte, maxMessageBytes+1),
		},
		{
			name:    "a combined header and body beyond the message limit",
			wantErr: "the call to com.example.alpha.Poke has a 90 byte header and a 16352 byte body, the limit is 16384",
			body:    make([]byte, maxMessageBytes-32),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			frame, err := encodeMethodCall(1, "com.example.alpha", tc.path, "com.example.alpha", "Poke", tc.signature, tc.body)
			assertErrorContains(t, err, tc.wantErr)
			if !errors.Is(err, errTooLarge) || frame != nil {
				t.Fatalf("expected the call to be refused as too large, got %d bytes, %v", len(frame), err)
			}
		})
	}
}

func TestEncodeMethodCallAcceptsABodyUpToTheLimit(t *testing.T) {
	t.Parallel()

	body := make([]byte, maxMessageBytes-128)
	frame, err := encodeMethodCall(1, "com.example.beta", "/com/example/beta", "com.example.beta", "Nudge", "", body)
	if err != nil || len(frame) != maxMessageBytes || !slices.Equal(frame[len(frame)-len(body):], body) {
		t.Fatalf("expected the body to be encoded in full, got %d bytes, %v", len(frame), err)
	}
}

func TestByteOrderAcceptsBothEndiannesses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want    binary.ByteOrder
		name    string
		wantErr string
		flag    byte
	}{
		{want: binary.LittleEndian, name: "little endian", flag: 'l'},
		{want: binary.BigEndian, name: "big endian flag", flag: 'B'},
		{name: "anything else", wantErr: "malformed message: unknown byte order 0x78", flag: 'x'},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := byteOrder(tc.flag)
			if tc.wantErr != "" {
				assertErrorContains(t, err, tc.wantErr)
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("expected %v, got %v, %v", tc.want, got, err)
			}
		})
	}
}

func TestIgnorableLeavesOnlyCallsAndReplies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		kind byte
		want bool
	}{
		{name: "an invalid type", kind: invalidMessage},
		{name: "an incoming call", kind: methodCall},
		{name: "a method return", kind: methodReturn},
		{name: "an error", kind: errorReply},
		{name: "a signal", kind: signalMessage, want: true},
		{name: "a type added by a newer protocol", kind: signalMessage + 1, want: true},
		{name: "the largest type", kind: 255, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := (&message{kind: tc.kind}).ignorable(); got != tc.want {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestAlignToRoundsUpToTheAlignment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		value     int
		alignment int
		want      int
	}{
		{value: 0, alignment: 8, want: 0},
		{value: 1, alignment: 8, want: 8},
		{value: 8, alignment: 8, want: 8},
		{value: 45, alignment: 8, want: 48},
		{value: 5, alignment: 4, want: 8},
	}

	for _, tc := range tests {
		if got := alignTo(tc.value, tc.alignment); got != tc.want {
			t.Fatalf("alignTo(%d, %d): expected %d, got %d", tc.value, tc.alignment, tc.want, got)
		}
	}
}

func TestFrameLengthEnforcesTheLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wantErr string
		want    int
		body    uint32
		fields  uint32
	}{
		{name: "a message without fields and body", want: headerBytes},
		{name: "fields padded to the struct alignment", want: headerBytes + structAlignment, fields: 1},
		{name: "the largest message", want: maxMessageBytes, body: maxMessageBytes - headerBytes},
		{name: "one byte beyond the limit", wantErr: "16385 bytes exceed the limit of 16384", body: maxMessageBytes - headerBytes + 1},
		{name: "a header beyond the limit", wantErr: "16400 bytes exceed the limit of 16384", fields: maxMessageBytes},
	}

	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		for _, tc := range tests {
			t.Run(tc.name+" "+order.String(), func(t *testing.T) {
				t.Parallel()

				got, err := frameLength(buildPrefix(order, tc.body, 1, tc.fields))
				if tc.wantErr != "" {
					assertErrorContains(t, err, tc.wantErr)
					return
				}
				if err != nil || got != tc.want {
					t.Fatalf("expected %d, got %d, %v", tc.want, got, err)
				}
			})
		}
	}
}

func TestDecodeMessageReadsBothByteOrders(t *testing.T) {
	t.Parallel()

	for name, order := range map[string]binary.ByteOrder{"little endian": binary.LittleEndian, "big endian": binary.BigEndian} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			body := buildVariant(order, 1)
			path := "/com/example/clock"
			frame := buildMessage(methodReturn, replyFields(9, "v", valueField(fieldUnixFDs, 3),
				textField(fieldPath, typeObjectPath, path)), body, order)

			got, gotOrder, err := decodeMessage(frame)
			if err != nil {
				t.Fatalf("decode the reply: %v", err)
			}
			if gotOrder != order || got.kind != methodReturn || got.serial != 1 || got.replySerial != 9 ||
				got.signature != "v" || !got.unixFDs || got.path != path || got.destination != ":1.7" ||
				!slices.Equal(got.body, body) {
				t.Fatalf("expected the reply to serial 9 with a boolean variant, got %+v", got)
			}
		})
	}
}

func TestDecodeMessageRejectsBrokenFrames(t *testing.T) {
	t.Parallel()

	order := binary.LittleEndian
	otherVersion := buildPrefix(order, 0, 1, 0)
	otherVersion[3] = 2
	bodyWithoutSignature := buildMessage(methodReturn, []testField{valueField(fieldReplySerial, 2)},
		buildVariant(order, 1), order)

	tests := []struct {
		name    string
		wantErr string
		frame   []byte
	}{
		{name: "shorter than the header", wantErr: "15 bytes instead of the 16 byte header", frame: make([]byte, 15)},
		{name: "an unknown byte order", wantErr: "unknown byte order 0x78", frame: unknownOrderFrame(order)},
		{name: "another protocol version", wantErr: "protocol version 2", frame: otherVersion},
		{name: "the serial zero", wantErr: "serial 0", frame: buildPrefix(order, 0, 0, 0)},
		{
			name:    "a header beyond the message limit",
			wantErr: "exceed the 16384 byte limit",
			frame:   buildPrefix(order, 0, 1, maxMessageBytes+1),
		},
		{
			name:    "a body beyond the message limit",
			wantErr: "exceed the 16384 byte limit",
			frame:   buildPrefix(order, maxMessageBytes+1, 1, 0),
		},
		{
			name:    "a malformed header field",
			wantErr: "the INVALID header field code appears",
			frame:   append(buildPrefix(order, 0, 1, 8), 0, 1, typeByte, 0, 7, 0, 0, 0),
		},
		{
			name:    "a header beyond the frame",
			wantErr: "header of 80 bytes and body of 0 bytes do not add up to the 16 byte frame",
			frame:   buildPrefix(order, 0, 1, 64),
		},
		{
			name:    "a body beyond the frame",
			wantErr: "header of 16 bytes and body of 4 bytes do not add up to the 18 byte frame",
			frame:   append(buildPrefix(order, 4, 1, 0), 0, 0),
		},
		{name: "a body without its signature", wantErr: "a body of 8 bytes without a signature", frame: bodyWithoutSignature},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := decodeMessage(tc.frame)
			assertErrorContains(t, err, tc.wantErr)
			if !errors.Is(err, errMalformed) {
				t.Fatalf("expected a malformed message, got %v", err)
			}
		})
	}
}

func TestReadMessageStopsAtTheFrame(t *testing.T) {
	t.Parallel()

	order := binary.BigEndian
	body := buildVariant(order, 1)
	first := buildMessage(methodReturn, replyFields(3, "v"), body, order)
	second := buildMessage(errorReply, replyFields(4, "s", textField(fieldErrorName, typeString, "com.example.Late")),
		buildStrings(order, "late"), order)
	stream := bytes.NewReader(slices.Concat(first, second))

	got, gotOrder, err := readMessage(stream)
	if err != nil || gotOrder != order || got.replySerial != 3 || !slices.Equal(got.body, body) {
		t.Fatalf("expected the first message of the stream, got %+v, %v", got, err)
	}
	got, _, err = readMessage(stream)
	if err != nil || got.kind != errorReply || got.replySerial != 4 || got.errorName != "com.example.Late" {
		t.Fatalf("expected the second message of the stream, got %+v, %v", got, err)
	}
	_, _, err = readMessage(stream)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected the end of the stream, got %v", err)
	}

	_, _, err = readMessage(bytes.NewReader(first[:len(first)-3]))
	assertErrorContains(t, err, "unexpected EOF")
	_, _, err = readMessage(bytes.NewReader([]byte("short")))
	assertErrorContains(t, err, "read the message header: unexpected EOF")
	_, _, err = readMessage(bytes.NewReader(unknownOrderFrame(order)))
	assertErrorContains(t, err, "unknown byte order")
}
