package dbus

import (
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSettleAcceptsTheMatchingReply(t *testing.T) {
	t.Parallel()

	reply := &message{kind: methodReturn, replySerial: 4, serial: 12}
	if err := settle(reply, binary.LittleEndian, 4); err != nil {
		t.Fatalf("expected the reply to serial 4 to pass, got %v", err)
	}
}

func TestSettleRejectsForeignMessages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		reply   *message
		name    string
		wantErr string
	}{
		{
			name:    "a call from the bus",
			reply:   &message{kind: methodCall, iface: "com.example.bus", member: "Ping", replySerial: 4},
			wantErr: "received the method call com.example.bus.Ping",
		},
		{
			name:    "the invalid type",
			reply:   &message{kind: invalidMessage, replySerial: 4},
			wantErr: "received an invalid message",
		},
		{
			name:    "a reply to another serial",
			reply:   &message{kind: methodReturn, replySerial: 5},
			wantErr: "expected the reply to serial 4, received a reply to serial 5",
		},
		{
			name:    "a reply without a serial",
			reply:   &message{kind: errorReply},
			wantErr: "expected the reply to serial 4, received a reply to serial 0",
		},
		{
			name:    "a reply with file descriptors",
			reply:   &message{kind: methodReturn, replySerial: 4, unixFDs: true},
			wantErr: "the reply to serial 4 carries file descriptors",
		},
		{
			name:    "an error without a name",
			reply:   &message{kind: errorReply, replySerial: 4},
			wantErr: "an ERROR reply without ERROR_NAME",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := settle(tc.reply, binary.LittleEndian, 4)
			assertErrorContains(t, err, tc.wantErr)
			if !errors.Is(err, errMalformed) {
				t.Fatalf("expected a malformed message, got %v", err)
			}
		})
	}
}

func TestSettleTurnsAnErrorReplyIntoAnError(t *testing.T) {
	t.Parallel()

	order := binary.LittleEndian
	tests := []struct {
		reply *message
		name  string
		want  string
	}{
		{
			name: "with an explanation",
			reply: &message{kind: errorReply, replySerial: 2, errorName: "com.example.Gone", signature: "s",
				body: buildStrings(order, "the fake service is away")},
			want: "com.example.Gone: the fake service is away",
		},
		{
			name:  "without an explanation",
			reply: &message{kind: errorReply, replySerial: 2, errorName: "com.example.Busy"},
			want:  "com.example.Busy",
		},
		{
			name: "with an explanation that fails to decode",
			reply: &message{kind: errorReply, replySerial: 2, errorName: "com.example.Stale", signature: "s",
				body: []byte{0}},
			want: "com.example.Stale",
		},
		{
			name: "with a long explanation and control characters",
			reply: &message{kind: errorReply, replySerial: 2, errorName: "com.example.Lost", signature: "s",
				body: buildStrings(order, "\x1b[31m"+strings.Repeat("x", maxErrorBytes))},
			want: `com.example.Lost: \x1b[31m` + strings.Repeat("x", maxErrorBytes-8),
		},
		{
			name:  "with a long name and control characters",
			reply: &message{kind: errorReply, replySerial: 2, errorName: "\x1b[32m" + strings.Repeat("n", maxErrorBytes)},
			want:  `\x1b[32m` + strings.Repeat("n", maxErrorBytes-8),
		},
		{
			name: "with multiple arguments starting with a string",
			reply: &message{kind: errorReply, replySerial: 2, errorName: "com.example.Multi", signature: "su",
				body: appendUint32(padFrame(buildStrings(order, "first detail")), order, 42)},
			want: "com.example.Multi: first detail",
		},
		{
			name: "with trailing bytes on a single string error",
			reply: &message{kind: errorReply, replySerial: 2, errorName: "com.example.Trailing", signature: "s",
				body: append(buildStrings(order, "extra"), 0)},
			want: "com.example.Trailing",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := settle(tc.reply, order, 2)
			reply, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("expected the error reply to surface as an Error, got %v", err)
			}
			if got := reply.Error(); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestDecodeStringReadsASingleString(t *testing.T) {
	t.Parallel()

	little := binary.LittleEndian
	tests := []struct {
		current *message
		order   binary.ByteOrder
		name    string
		want    string
		wantErr string
	}{
		{
			name:    "a string",
			current: &message{signature: "s", body: buildStrings(little, "ready")},
			order:   little,
			want:    "ready",
		},
		{
			name:    "a big endian string",
			current: &message{signature: "s", body: buildStrings(binary.BigEndian, "set")},
			order:   binary.BigEndian,
			want:    "set",
		},
		{
			name:    "an empty string",
			current: &message{signature: "s", body: buildStrings(little, "")},
			order:   little,
		},
		{name: "another signature", current: &message{signature: "u"}, wantErr: `signature "u" instead of "s"`},
		{
			name:    "bytes after the string",
			current: &message{signature: "s", body: append(buildStrings(little, "ok"), 0)},
			order:   little,
			wantErr: "1 bytes follow the string in the body",
		},
		{
			name:    "a string without NUL",
			current: &message{signature: "s", body: []byte{2, 0, 0, 0, 'o', 'k', 1}},
			order:   little,
			wantErr: "a string is not terminated by its only NUL byte",
		},
		{
			name:    "a string beyond the body",
			current: &message{signature: "s", body: []byte{9, 0, 0, 0, 'o', 'k', 0}},
			order:   little,
			wantErr: "a string runs past the end",
		},
		{
			name:    "no body",
			current: &message{signature: "s"},
			order:   little,
			wantErr: "the 4 byte value runs past the end",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeString(tc.current, tc.order)
			if tc.wantErr != "" {
				assertErrorContains(t, err, tc.wantErr)
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("expected %q, got %q, %v", tc.want, got, err)
			}
		})
	}
}

func TestDecodeBoolReadsABooleanVariant(t *testing.T) {
	t.Parallel()

	little := binary.LittleEndian
	tests := []struct {
		current *message
		order   binary.ByteOrder
		name    string
		wantErr string
		want    bool
	}{
		{
			name:    "true",
			current: &message{signature: "v", body: buildVariant(little, 1)},
			order:   little,
			want:    true,
		},
		{
			name:    "false",
			current: &message{signature: "v", body: buildVariant(little, 0)},
			order:   little,
		},
		{
			name:    "a big endian boolean",
			current: &message{signature: "v", body: buildVariant(binary.BigEndian, 1)},
			order:   binary.BigEndian,
			want:    true,
		},
		{
			name:    "a bare boolean instead of a variant",
			current: &message{signature: "b", body: buildVariant(little, 1)[4:]},
			wantErr: `signature "b" instead of "v"`,
		},
		{
			name: "a variant holding a string",
			current: &message{signature: "v", body: slices.Concat([]byte{1, typeString, 0, 0},
				buildStrings(little, "yes"))},
			wantErr: `the variant holds "s" instead of a boolean`,
		},
		{
			name:    "a boolean beyond one",
			current: &message{signature: "v", body: buildVariant(little, 2)},
			order:   little,
			wantErr: "the boolean is 2 instead of 0 or 1",
		},
		{
			name:    "bytes after the boolean",
			current: &message{signature: "v", body: append(buildVariant(little, 1), 0)},
			order:   little,
			wantErr: "1 bytes follow the boolean in the body",
		},
		{
			name:    "a truncated boolean",
			current: &message{signature: "v", body: []byte{1, typeBoolean, 0}},
			order:   little,
			wantErr: "the 4 byte value runs past the end",
		},
		{
			name:    "no body",
			current: &message{signature: "v"},
			order:   little,
			wantErr: "a signature length runs past the end",
		},
		{
			name:    "a variant with an unknown type",
			current: &message{signature: "v", body: []byte{1, 'z', 0}},
			order:   little,
			wantErr: "a signature is not terminated by NUL or holds unknown type codes",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeBool(tc.current, tc.order)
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

func TestDescribeNamesTheUnexpectedMessage(t *testing.T) {
	t.Parallel()

	if got := describe(&message{kind: methodCall, iface: "com.example.timer", member: "Pong"}); got != "the method call com.example.timer.Pong" {
		t.Fatalf("expected the method call to be named, got %q", got)
	}
	if got := describe(&message{kind: methodCall, iface: "\x1b[33m" + strings.Repeat("i", maxErrorBytes), member: "Bang"}); got != `the method call \x1b[33m`+strings.Repeat("i", maxErrorBytes-8) {
		t.Fatalf("expected the method call name to be escaped and clipped, got %q", got)
	}
	if got := describe(&message{kind: invalidMessage}); got != "an invalid message" {
		t.Fatalf("expected an invalid message to be named, got %q", got)
	}
}
