package load

import "testing"

func TestPrintableText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: ""},
		{name: "printable text is kept", raw: "php-fpm: pool www € жук 😀", want: "php-fpm: pool www € жук 😀"},
		{name: "terminal escape sequence", raw: "\x1b[31mred\x1b[0m", want: `\x1b[31mred\x1b[0m`},
		{name: "control characters", raw: "a\x00b\x08c\x7f", want: `a\x00b\x08c\x7f`},
		{name: "malformed bytes", raw: "\x80\xff", want: `\x80\xff`},
		{name: "broken multibyte rune", raw: "\xe2\x82", want: `\xe2\x82`},
		{name: "encoded surrogate", raw: "\xed\xa0\x80", want: `\xed\xa0\x80`},
		{name: "replacement character is kept", raw: "\uFFFD", want: "\uFFFD"},
		{name: "bidi override", raw: "a\u202Eb", want: `a\u202eb`},
		{name: "zero width characters", raw: "a\u200b\u200d\ufeffb", want: `a\u200b\u200d\ufeffb`},
		{name: "line and paragraph separators", raw: "a\u2028b\u2029c", want: `a\u2028b\u2029c`},
		{name: "look alike space", raw: "a\u00a0b", want: `a\u00a0b`},
		{name: "next line control", raw: "a\u0085b", want: `a\u0085b`},
		{name: "private use area", raw: "\uE000", want: `\ue000`},
		{name: "unassigned code point", raw: "\u0378", want: `\u0378`},
		{name: "astral private use", raw: "\U000F0000", want: `\U000f0000`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := printableText(tc.raw); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}
