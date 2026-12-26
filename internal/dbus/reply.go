package dbus

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const maxErrorBytes = 256

func settle(reply *message, order binary.ByteOrder, serial uint32) error {
	isReply := reply.kind == methodReturn || reply.kind == errorReply
	switch {
	case !isReply:
		return fmt.Errorf("%w: expected the reply to serial %d, received %s", errMalformed, serial, describe(reply))
	case reply.replySerial != serial:
		return fmt.Errorf("%w: expected the reply to serial %d, received a reply to serial %d",
			errMalformed, serial, reply.replySerial)
	case reply.unixFDs:
		return fmt.Errorf("%w: the reply to serial %d carries file descriptors", errMalformed, serial)
	case reply.kind != errorReply:
		return nil
	case reply.errorName == "":
		return fmt.Errorf("%w: an ERROR reply without ERROR_NAME", errMalformed)
	}
	return &Error{Name: printable.Clip(reply.errorName, maxErrorBytes), Message: replyText(reply, order)}
}

func describe(reply *message) string {
	switch reply.kind {
	case methodCall:
		return "the method call " + printable.Clip(reply.iface+"."+reply.member, maxErrorBytes)
	default:
		return "an invalid message"
	}
}

func replyText(reply *message, order binary.ByteOrder) string {
	if !strings.HasPrefix(reply.signature, "s") {
		return ""
	}
	text, offset, err := readString(order, reply.body, 0)
	if err != nil || (len(reply.signature) == 1 && offset != len(reply.body)) {
		return ""
	}
	return printable.Clip(text, maxErrorBytes)
}

func decodeString(current *message, order binary.ByteOrder) (string, error) {
	if current.signature != "s" {
		return "", fmt.Errorf("%w: signature %q instead of \"s\"", errMalformed, current.signature)
	}
	text, offset, err := readString(order, current.body, 0)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errMalformed, err)
	}
	if offset != len(current.body) {
		return "", fmt.Errorf("%w: %d bytes follow the string in the body", errMalformed, len(current.body)-offset)
	}
	return text, nil
}

func decodeBool(current *message, order binary.ByteOrder) (bool, error) {
	if current.signature != "v" {
		return false, fmt.Errorf("%w: signature %q instead of \"v\"", errMalformed, current.signature)
	}
	kind, offset, err := readSignature(current.body, 0)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errMalformed, err)
	}
	if kind != "b" {
		return false, fmt.Errorf("%w: the variant holds %q instead of a boolean", errMalformed, kind)
	}
	value, offset, err := readUint32(order, current.body, offset)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errMalformed, err)
	}
	if offset != len(current.body) {
		return false, fmt.Errorf("%w: %d bytes follow the boolean in the body", errMalformed, len(current.body)-offset)
	}
	if value > 1 {
		return false, fmt.Errorf("%w: the boolean is %d instead of 0 or 1", errMalformed, value)
	}
	return value == 1, nil
}
