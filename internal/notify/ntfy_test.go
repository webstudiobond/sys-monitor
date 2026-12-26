package notify

import (
	"mime"
	"net/http"
	"strings"
	"testing"
)

func TestNtfyPublishesMessage(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()

	sender := NewNtfy(recorder.client(), "ntfy-alerts", "https://ntfy.example.net/", "alerts_example", "")
	if sender.Name() != "ntfy-alerts" {
		t.Fatalf("expected custom channel name ntfy-alerts, got %q", sender.Name())
	}
	if err := sender.Send(t.Context(), Message{Title: "🔐 SSH Login: db", Body: "User: root"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	requests := recorder.recorded()
	if len(requests) != 1 {
		t.Fatalf("expected a single request, got %d", len(requests))
	}

	req := requests[0]
	if req.method != http.MethodPost || req.path != "/alerts_example" {
		t.Fatalf("unexpected request line: %s %s", req.method, req.path)
	}
	if !isPrintableASCII(req.title) || !strings.HasPrefix(req.title, "=?utf-8?b?") {
		t.Fatalf("expected RFC 2047 ASCII Title header, got %q", req.title)
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(req.title)
	if err != nil || decoded != "🔐 SSH Login: db" {
		t.Fatalf("expected decoded title %q, got %q (err=%v)", "🔐 SSH Login: db", decoded, err)
	}
	if string(req.body) != "User: root" {
		t.Fatalf("unexpected message payload: %+v", req)
	}
	if req.contentType != "text/plain; charset=utf-8" || req.auth != "" {
		t.Fatalf("expected an anonymous plain text publish, got %+v", req)
	}
}

func TestNtfyEncodesTitleHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		title     string
		wantExact string
	}{
		{name: "printable ascii stays plain", title: "High Load: web-01", wantExact: "High Load: web-01"},
		{name: "emoji title encodes to ascii", title: "💥 High Load: web-01"},
		{name: "long unicode title folds without newlines", title: "⚠ SSH Monitor: " + strings.Repeat("сервер-", 20) + "edge"},
		{name: "control characters encode safely", title: "Alert\r\nInjected: yes"},
	}

	decoder := new(mime.WordDecoder)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := encodeHeader(tc.title)
			if !isPrintableASCII(got) {
				t.Fatalf("expected printable ASCII header without newlines, got %q", got)
			}
			if tc.wantExact != "" && got != tc.wantExact {
				t.Fatalf("expected %q, got %q", tc.wantExact, got)
			}
			decoded, err := decoder.DecodeHeader(got)
			if err != nil || decoded != tc.title {
				t.Fatalf("expected round-trip %q, got %q (err=%v)", tc.title, decoded, err)
			}
		})
	}
}

func isPrintableASCII(text string) bool {
	for index := range len(text) {
		b := text[index]
		if b < 0x20 || b > 0x7e {
			return false
		}
	}
	return true
}

func TestNtfyAuthenticatesWithToken(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()

	sender := NewNtfy(recorder.client(), "", "https://ntfy.example.net", "alerts_example", fakeNtfyToken)
	if err := sender.Send(t.Context(), Message{Title: "T", Body: "b"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := recorder.recorded()[0].auth; got != "Bearer "+fakeNtfyToken {
		t.Fatalf("expected the bearer token, got %q", got)
	}
}

func TestNtfyMasksEchoedTokenInErrors(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusForbidden)
	recorder.replies = []string{"denied token " + fakeNtfyToken}

	sender := NewNtfy(recorder.client(), "", "https://ntfy-redact.example.org", "alerts_example", fakeNtfyToken)
	err := sender.Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil {
		t.Fatal("expected forbidden error")
	}
	assertSecretMasked(t, err, fakeNtfyToken)
}

func TestNtfyRejectsUnparsableEndpoint(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()
	sender := NewNtfy(recorder.client(), "ntfy-unparsable", "https://ntfy-unparsable.example.org/%zz", "alerts_unparsable", fakeNtfyToken)

	err := sender.Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "create ntfy message request") || !strings.Contains(err.Error(), `invalid URL escape "%zz"`) {
		t.Fatalf("expected the unparsable endpoint to surface, got %v", err)
	}
	if requests := recorder.recorded(); len(requests) != 0 {
		t.Fatalf("expected no request for an unparsable endpoint, got %+v", requests)
	}
}

func TestNtfyPathEscapesTopic(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()
	sender := NewNtfy(recorder.client(), "ntfy-topic", "https://ntfy.example.net", "team/ops?v1", "")
	if err := sender.Send(t.Context(), Message{Title: "T", Body: "b"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req := recorder.recorded()[0]
	if req.path != "/team%2Fops%3Fv1" || req.query != "" {
		t.Fatalf("expected topic to stay in one escaped path segment, got path=%q query=%q", req.path, req.query)
	}
}
