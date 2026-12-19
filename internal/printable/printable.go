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
	var clean strings.Builder
	clean.Grow(len(text))
	for index := 0; index < len(text); {
		char, size := utf8.DecodeRuneInString(text[index:])
		if escaped, ok := escapeNonPrintable(char, text[index], size); ok {
			clean.WriteString(escaped)
		} else {
			clean.WriteString(text[index : index+size])
		}
		index += size
	}
	return clean.String()
}

// Clip returns Text(text) cut to at most limit bytes without splitting a rune; a non-positive limit
// keeps the whole escaped text.
func Clip(text string, limit int) string {
	return truncate(Text(text), limit)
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

func truncate(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	end := limit
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}
