package printable

import "testing"

func TestText(t *testing.T) {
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

			if got := Text(tc.raw); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestClip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		text  string
		want  string
		limit int
	}{
		{name: "within the limit", text: "untrimmed", want: "untrimmed", limit: 12},
		{name: "exactly the limit", text: "boundary", want: "boundary", limit: 8},
		{name: "cut between runes", text: "Сообщение", want: "Сообщ", limit: 10},
		{name: "cut inside a two byte rune", text: "Сообщение", want: "Со", limit: 5},
		{name: "cut inside a four byte rune", text: "a😀b", want: "a", limit: 3},
		{name: "cut before a multibyte rune", text: "a😀b", want: "a", limit: 2},
		{name: "non positive limit keeps the text", text: "kept", want: "kept", limit: 0},
		{name: "escapes are cut as written bytes", text: "\x1b[31m", want: `\x1b[3`, limit: 6},
		{name: "escape crossing the limit is omitted", text: "a\x1b", want: "a", limit: 4},
		{name: "an escape longer than the limit is omitted", text: "\u202e", want: "", limit: 4},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := Clip(tc.text, tc.limit); got != tc.want {
				t.Fatalf("Clip(%q, %d) = %q, want %q", tc.text, tc.limit, got, tc.want)
			}
		})
	}
}

func TestCutReportsTruncation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		text      string
		want      string
		limit     int
		truncated bool
	}{
		{name: "exact fit", text: "exact", want: "exact", limit: 5},
		{name: "omits trailing escape", text: "ok\x1b", want: "ok", limit: 5, truncated: true},
		{name: "non positive keeps full text", text: "all\x1b", want: `all\x1b`, limit: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, truncated := Cut(tc.text, tc.limit)
			if got != tc.want || truncated != tc.truncated {
				t.Fatalf("Cut(%q, %d) = (%q, %t), want (%q, %t)", tc.text, tc.limit, got, truncated, tc.want, tc.truncated)
			}
		})
	}
}
