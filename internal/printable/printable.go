// Package printable makes untrusted system text safe to forward: terminal control sequences,
// malformed bytes, and bidi controls become visible escapes instead of being interpreted by the
// reader's terminal or chat client.
package printable

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Text returns text with every non-printable rune replaced by a visible escape such as \x1b or
// \u202e.
func Text(text string) string {
	escaped, _ := Cut(text, 0)
	return escaped
}

// Clip returns Text(text) cut to at most limit bytes without splitting a rune or an escape
// sequence; a non-positive limit keeps the whole escaped text.
func Clip(text string, limit int) string {
	clipped, _ := Cut(text, limit)
	return clipped
}

// Cut returns Text(text) cut to at most limit bytes without splitting a rune or an escape
// sequence, and reports whether any trailing text was omitted; a non-positive limit keeps the
// whole escaped text.
func Cut(text string, limit int) (string, bool) {
	var clean strings.Builder
	if limit > 0 && limit < len(text) {
		clean.Grow(limit)
	} else {
		clean.Grow(len(text))
	}
	for index := 0; index < len(text); {
		char, size := utf8.DecodeRuneInString(text[index:])
		chunk, ok := escapeNonPrintable(char, text[index], size)
		if !ok {
			chunk = text[index : index+size]
		}
		if limit > 0 && clean.Len()+len(chunk) > limit {
			return clean.String(), true
		}
		clean.WriteString(chunk)
		index += size
	}
	return clean.String(), false
}

func escapeNonPrintable(char rune, raw byte, size int) (string, bool) {
	switch {
	case char == utf8.RuneError && size == 1, !unicode.IsPrint(char) && char < utf8.RuneSelf:
		return fmt.Sprintf(`\x%02x`, raw), true
	case !unicode.IsPrint(char):
		return formatRuneEscape(char), true
	default:
		return "", false
	}
}

func formatRuneEscape(char rune) string {
	if char <= 0xFFFF {
		return fmt.Sprintf(`\u%04x`, char)
	}
	return fmt.Sprintf(`\U%08x`, char)
}
