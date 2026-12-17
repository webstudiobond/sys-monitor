package load

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func printableText(text string) string {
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
