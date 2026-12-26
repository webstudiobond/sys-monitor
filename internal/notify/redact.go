package notify

import (
	"errors"
	"net/url"
	"strings"
)

const redactedPlaceholder = "[redacted]"

type multiUnwrapper interface {
	Unwrap() []error
}

type maskedError struct {
	err error
	msg string
}

func (e *maskedError) Error() string {
	return e.msg
}

func (e *maskedError) Unwrap() error {
	return e.err
}

type maskedMultiError struct {
	msg  string
	errs []error
}

func (e *maskedMultiError) Error() string {
	return e.msg
}

func (e *maskedMultiError) Unwrap() []error {
	return e.errs
}

func redact(secret string, err error) error {
	_, sanitized := redactError(secret, err)
	return sanitized
}

func redactError(secret string, err error) (bool, error) {
	if err == nil || secret == "" {
		return false, err
	}
	if multi, ok := err.(multiUnwrapper); ok {
		return redactMultiError(secret, err, multi.Unwrap())
	}
	if urlErr, ok := directURLError(err); ok {
		return redactURLError(secret, err, urlErr)
	}
	if inner := errors.Unwrap(err); inner != nil {
		return redactWrappedError(secret, err, inner)
	}
	return redactLeafError(secret, err)
}

func directURLError(err error) (*url.Error, bool) {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return nil, false
	}
	var nested *url.Error
	if errors.As(errors.Unwrap(err), &nested) && nested == urlErr {
		return nil, false
	}
	return urlErr, true
}

func redactURLError(secret string, err error, urlErr *url.Error) (bool, error) {
	innerChanged, inner := redactError(secret, urlErr.Err)
	opChanged := containsSecret(urlErr.Op, secret)
	urlChanged := containsSecret(urlErr.URL, secret)
	if !innerChanged && !opChanged && !urlChanged {
		return false, err
	}
	return true, &url.Error{
		Op:  maskSecret(urlErr.Op, secret),
		URL: maskSecret(urlErr.URL, secret),
		Err: inner,
	}
}

func redactWrappedError(secret string, err, inner error) (bool, error) {
	changed, sanitized := redactError(secret, inner)
	msg := err.Error()
	msgChanged := containsSecret(msg, secret)
	if !changed && !msgChanged {
		return false, err
	}
	return true, &maskedError{err: sanitized, msg: maskSecret(msg, secret)}
}

func redactMultiError(secret string, err error, children []error) (bool, error) {
	sanitized := make([]error, len(children))
	anyChanged := false
	for i, child := range children {
		childChanged, cleanChild := redactError(secret, child)
		sanitized[i] = cleanChild
		if childChanged {
			anyChanged = true
		}
	}
	msg := err.Error()
	msgChanged := containsSecret(msg, secret)
	if !anyChanged && !msgChanged {
		return false, err
	}
	return true, &maskedMultiError{errs: sanitized, msg: maskSecret(msg, secret)}
}

func redactLeafError(secret string, err error) (bool, error) {
	var statusErr *statusError
	if errors.As(err, &statusErr) && containsSecret(statusErr.body, secret) {
		return true, &statusError{
			code:       statusErr.code,
			retryAfter: statusErr.retryAfter,
			body:       maskSecret(statusErr.body, secret),
		}
	}
	msg := err.Error()
	if !containsSecret(msg, secret) {
		return false, err
	}
	return true, errors.New(maskSecret(msg, secret))
}

func containsSecret(text, secret string) bool {
	if strings.Contains(text, secret) {
		return true
	}
	if !strings.Contains(text, "%") && !hasSpaceAndPlus(secret, text) {
		return false
	}
	for i := range len(text) {
		if encodedSpan(text[i:], secret) > 0 {
			return true
		}
	}
	return false
}

func maskSecret(text, secret string) string {
	masked := strings.ReplaceAll(text, secret, redactedPlaceholder)
	if !strings.Contains(masked, "%") && !hasSpaceAndPlus(secret, masked) {
		return masked
	}
	var out strings.Builder
	copied := 0
	for i := 0; i < len(masked); {
		span := encodedSpan(masked[i:], secret)
		if span == 0 {
			i++
			continue
		}
		if out.Cap() == 0 {
			out.Grow(len(masked))
		}
		out.WriteString(masked[copied:i])
		out.WriteString(redactedPlaceholder)
		i += span
		copied = i
	}
	if copied == 0 {
		return masked
	}
	out.WriteString(masked[copied:])
	return out.String()
}

func hasSpaceAndPlus(secret, text string) bool {
	return strings.IndexByte(secret, ' ') >= 0 && strings.IndexByte(text, '+') >= 0
}

func encodedSpan(text, secret string) int {
	pos := 0
	for i := range len(secret) {
		if pos >= len(text) {
			return 0
		}
		ch := text[pos]
		step := 1
		switch {
		case ch == '%' && pos+2 < len(text):
			hi, okHi := unhex(text[pos+1])
			lo, okLo := unhex(text[pos+2])
			if okHi && okLo {
				ch = hi<<4 | lo
				step = 3
			}
		case ch == '+' && secret[i] == ' ':
			ch = ' '
		}
		if ch != secret[i] {
			return 0
		}
		pos += step
	}
	return pos
}

func unhex(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}
