package notify

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func newFakeTelegram(recorder *requestRecorder) *Telegram {
	return newTelegram(recorder.client(), "", "https://telegram.example.org", fakeBotToken, "-100123")
}

func newTelegramRecorder(statuses ...int) *requestRecorder {
	if len(statuses) == 0 {
		statuses = []int{http.StatusOK}
	}
	recorder := newRecorder(statuses...)
	replies := make([]string, len(statuses))
	for i, status := range statuses {
		if status >= http.StatusOK && status < http.StatusMultipleChoices {
			replies[i] = `{"ok":true}`
		}
	}
	recorder.replies = replies
	return recorder
}

func TestNewTelegramUsesSecureBotAPI(t *testing.T) {
	t.Parallel()

	tg := NewTelegram(nil, "tg-ops", fakeBotToken, "-100123")
	base, err := url.Parse(tg.apiBase)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.Path != "" || tg.Name() != "tg-ops" {
		t.Fatalf("expected the default sender to talk to a bare https host, got %+v, %v", base, err)
	}
	if got := NewTelegram(nil, "", fakeBotToken, "-100123").Name(); got != "telegram" {
		t.Fatalf("expected default name telegram, got %q", got)
	}
}

func TestTelegramSendsHTMLMessage(t *testing.T) {
	t.Parallel()

	recorder := newTelegramRecorder(http.StatusOK)

	msg := Message{
		Title: "💥 High Load: srv<one>&",
		Body:  "Load: 1 < 2\nCPU: 90% & rising",
	}
	if err := newFakeTelegram(recorder).Send(t.Context(), msg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	requests := recorder.recorded()
	if len(requests) != 1 {
		t.Fatalf("expected a single request, got %d", len(requests))
	}

	req := requests[0]
	if req.method != http.MethodPost || req.path != "/bot"+fakeBotToken+"/sendMessage" {
		t.Fatalf("unexpected request line: %s %s", req.method, req.path)
	}
	if !strings.HasPrefix(req.contentType, "application/json") {
		t.Fatalf("expected a JSON request, got %q", req.contentType)
	}

	var payload telegramText
	decodeJSON(t, req.body, &payload)
	if payload.ChatID != "-100123" || payload.ParseMode != "HTML" {
		t.Fatalf("unexpected payload envelope: %+v", payload)
	}
	want := "<b>💥 High Load: srv&lt;one&gt;&amp;</b>\n\nLoad: 1 &lt; 2\nCPU: 90% &amp; rising"
	if payload.Text != want {
		t.Fatalf("expected escaped HTML %q, got %q", want, payload.Text)
	}
}

func TestTelegramTruncatesLongBodyOnRuneBoundary(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		title string
		body  string
	}{
		{
			name:  "short title with cyrillic body",
			title: "T",
			body:  strings.Repeat("ж", telegramMaxUTF16+100),
		},
		{
			name:  "long emoji title leaves budget for body",
			title: strings.Repeat("💥", telegramMaxTitleUTF16),
			body:  strings.Repeat("🚀", telegramMaxUTF16),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			recorder := newTelegramRecorder(http.StatusOK)
			if err := newFakeTelegram(recorder).Send(t.Context(), Message{Title: tc.title, Body: tc.body}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			requests := recorder.recorded()
			var payload telegramText
			decodeJSON(t, requests[0].body, &payload)

			rawTitle, text, found := strings.Cut(payload.Text, "</b>\n\n")
			if !found {
				t.Fatalf("expected the title to precede the body, got %q", payload.Text)
			}
			title := strings.TrimPrefix(rawTitle, "<b>")
			if !utf8.ValidString(title) || !utf8.ValidString(text) || strings.ContainsRune(text, utf8.RuneError) {
				t.Fatal("expected the truncated output to stay valid UTF-8")
			}
			if gotTitleUnits := len(utf16.Encode([]rune(title))); gotTitleUnits > telegramMaxTitleUTF16 {
				t.Fatalf("expected title <= %d UTF-16 units, got %d", telegramMaxTitleUTF16, gotTitleUnits)
			}
			totalUnits := len(utf16.Encode([]rune(title + "\n\n" + text)))
			if totalUnits > telegramMaxUTF16 {
				t.Fatalf("expected total decoded text <= %d UTF-16 units, got %d", telegramMaxUTF16, totalUnits)
			}
			if !strings.HasSuffix(text, telegramTruncatedSuffix) {
				t.Fatalf("expected a truncation marker, got %q", text[max(len(text)-24, 0):])
			}
		})
	}
}

func TestTelegramRejectsNonOKOrInvalidJSONResponse(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		reply   string
		wantErr string
	}{
		{name: "ok false with description", reply: `{"ok":false,"description":"Bad Request: chat not found"}`, wantErr: "Bad Request: chat not found"},
		{name: "ok false with control characters", reply: "{\"ok\":false,\"description\":\"bad\\u001b[31m\\u202e\"}", wantErr: `bad\x1b[31m\u202e`},
		{name: "ok false empty description", reply: `{"ok":false}`, wantErr: "unknown error"},
		{name: "html proxy page", reply: `<html>502</html>`, wantErr: "decode telegram response"},
		{name: "empty body", reply: ``, wantErr: "decode telegram response"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			recorder := newRecorder(http.StatusOK)
			recorder.replies = []string{tc.reply}

			err := newFakeTelegram(recorder).Send(t.Context(), Message{Title: "T", Body: "b"})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestTelegramAcceptsTheFullMessageEcho(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
	}{
		{name: "cyrillic body near the limit", body: strings.Repeat("ж", telegramMaxUTF16-10)},
		{name: "lines up to the limit", body: strings.Repeat("I/O error, dev dm-0, sector 1\n", 131)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			msg := Message{Title: "🗄 Storage Errors: srv", Body: tc.body}
			recorder := newRecorder(http.StatusOK)
			recorder.replies = []string{telegramMessageEcho(t, msg)}
			if echo := recorder.replies[0]; len(echo) <= maxErrorResponseBody {
				t.Fatalf("expected the echoed message to exceed %d bytes, got %d", maxErrorResponseBody, len(echo))
			}

			if err := newFakeTelegram(recorder).Send(t.Context(), msg); err != nil {
				t.Fatalf("expected the echoed message to validate, got %v", err)
			}
			if requests := recorder.recorded(); len(requests) != 1 {
				t.Fatalf("expected a single request, got %d", len(requests))
			}
		})
	}
}

func TestTelegramReportsAnUnreadableSuccessReply(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusOK)
	recorder.replies = []string{strings.Repeat("x", maxSuccessResponseBody+1)}

	err := newFakeTelegram(recorder).Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "exceeds") || errors.Is(err, errRetryable) {
		t.Fatalf("expected an oversized success reply to fail without a retry, got %v", err)
	}
	if requests := recorder.recorded(); len(requests) != 1 {
		t.Fatalf("expected a single request, got %d", len(requests))
	}
}

func TestTelegramSurfacesRejectedMessage(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusForbidden)

	err := newFakeTelegram(recorder).Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "unexpected status 403") {
		t.Fatalf("expected the rejected message to surface, got %v", err)
	}
}

func TestTelegramKeepsBotTokenOutOfErrors(t *testing.T) {
	t.Parallel()

	cause := errors.New("connection reset by peer")
	sender := newTelegram(&http.Client{Transport: &failingTransport{err: cause}}, "", "https://telegram.example.org", fakeBotToken, "-100123")
	err := sender.Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("expected the transport failure to surface, got %v", err)
	}
	assertSecretMasked(t, err, fakeBotToken)
	var link *url.Error
	if !errors.As(err, &link) || strings.Contains(link.URL, fakeBotToken) {
		t.Fatalf("expected a sanitized *url.Error, got %v", link)
	}
}

func TestTelegramPathEscapesAndRedactsBotTokenWithSlash(t *testing.T) {
	t.Parallel()

	token := "100000002:tok/example"
	recorder := newTelegramRecorder(http.StatusOK)
	sender := newTelegram(recorder.client(), "tg-slash", "https://telegram.example.org/", token, "-100123")
	if err := sender.Send(t.Context(), Message{Title: "T", Body: "b"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := recorder.recorded()[0].path; got != "/bot100000002:tok%2Fexample/sendMessage" {
		t.Fatalf("expected path-escaped token segment, got %q", got)
	}

	failing := newTelegram(&http.Client{Transport: &failingTransport{err: errors.New("network down")}}, "tg-slash", "https://telegram.example.org", token, "-100123")
	err := failing.Send(t.Context(), Message{Title: "T", Body: "b"})
	assertSecretMasked(t, err, token)
	if strings.Contains(err.Error(), url.PathEscape(token)) {
		t.Fatalf("expected escaped token to be redacted, got %v", err)
	}
}

func TestRuneUTF16Units(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		r    rune
		want int
	}{
		{name: "ascii", r: 'a', want: 1},
		{name: "cyrillic", r: 'ж', want: 1},
		{name: "astral emoji", r: '💥', want: 2},
		{name: "negative rune", r: -1, want: 1},
		{name: "surrogate half", r: 0xd800, want: 1},
		{name: "beyond the unicode range", r: utf8.MaxRune + 1, want: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := runeUTF16Units(tc.r); got != tc.want {
				t.Fatalf("runeUTF16Units(%q) = %d, want %d", tc.r, got, tc.want)
			}
		})
	}
}

func TestTruncateUTF16(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		value    string
		want     string
		maxUnits int
	}{
		{name: "zero budget", value: "unbounded", maxUnits: 0, want: ""},
		{name: "negative budget", value: "negative", maxUnits: -1, want: ""},
		{name: "within the budget", value: "abc", maxUnits: 3, want: "abc"},
		{name: "cut between bmp runes", value: "Сообщение", maxUnits: 5, want: "Сообщ"},
		{name: "astral rune does not fit", value: "a💥b", maxUnits: 2, want: "a"},
		{name: "astral rune fits exactly", value: "a💥b", maxUnits: 3, want: "a💥"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := truncateUTF16(tc.value, tc.maxUnits); got != tc.want {
				t.Fatalf("truncateUTF16(%q, %d) = %q, want %q", tc.value, tc.maxUnits, got, tc.want)
			}
		})
	}
}

func TestTelegramSurfacesMarshalFailure(t *testing.T) {
	previous := marshalJSON
	t.Cleanup(func() { marshalJSON = previous })
	marshalJSON = func(any) ([]byte, error) {
		return nil, errors.New("telegram payload encode error")
	}

	recorder := newRecorder(http.StatusOK)
	err := newFakeTelegram(recorder).Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "marshal telegram payload") {
		t.Fatalf("expected marshal failure to surface, got %v", err)
	}
	if requests := recorder.recorded(); len(requests) != 0 {
		t.Fatalf("expected no request on marshal failure, got %+v", requests)
	}
}
