package notify

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestMatrixSendsFormattedMessage(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()

	sender := NewMatrix(recorder.client(), "mx-ops", "https://matrix.example.com/", "!room:matrix.example.com", fakeMatrixToken)
	if sender.Name() != "mx-ops" {
		t.Fatalf("expected custom channel name mx-ops, got %q", sender.Name())
	}
	msg := Message{Title: "🔐 SSH Login: srv", Body: "User: root\nIP: 192.0.2.10"}
	if err := sender.Send(t.Context(), msg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	requests := recorder.recorded()
	if len(requests) != 1 {
		t.Fatalf("expected a single request, got %d", len(requests))
	}

	req := requests[0]
	prefix := "/_matrix/client/v3/rooms/%21room:matrix.example.com/send/m.room.message/"
	if req.method != http.MethodPut || !strings.HasPrefix(req.path, prefix) || len(req.path) == len(prefix) {
		t.Fatalf("expected a transactional room event request, got %s %s", req.method, req.path)
	}
	if req.auth != "Bearer "+fakeMatrixToken || !strings.HasPrefix(req.contentType, "application/json") {
		t.Fatalf("unexpected headers: auth %q, content type %q", req.auth, req.contentType)
	}

	var payload matrixText
	decodeJSON(t, req.body, &payload)
	if payload.MsgType != "m.text" || payload.Format != "org.matrix.custom.html" {
		t.Fatalf("unexpected event envelope: %+v", payload)
	}
	if payload.Body != "🔐 SSH Login: srv\n\nUser: root\nIP: 192.0.2.10" {
		t.Fatalf("unexpected plain body %q", payload.Body)
	}
	if payload.FormattedBody != "<strong>🔐 SSH Login: srv</strong><br><br>User: root<br>IP: 192.0.2.10" {
		t.Fatalf("unexpected formatted body %q", payload.FormattedBody)
	}
}

func TestMatrixEscapesHTMLInFormattedMessage(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()

	sender := NewMatrix(recorder.client(), "", "https://matrix.example.com/", "!room:matrix.example.com", fakeMatrixToken)
	msg := Message{Title: "💾 Disk: db<two>|", Body: "Used: 3 > 1\nTemp: 41 °C & hot"}
	if err := sender.Send(t.Context(), msg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	requests := recorder.recorded()
	var payload matrixText
	decodeJSON(t, requests[0].body, &payload)
	if payload.Body != "💾 Disk: db<two>|\n\nUsed: 3 > 1\nTemp: 41 °C & hot" {
		t.Fatalf("unexpected plain body %q", payload.Body)
	}
	want := "<strong>💾 Disk: db&lt;two&gt;|</strong><br><br>Used: 3 &gt; 1<br>Temp: 41 °C &amp; hot"
	if payload.FormattedBody != want {
		t.Fatalf("expected escaped HTML %q, got %q", want, payload.FormattedBody)
	}
}

func TestMatrixMasksEchoedAccessTokenInErrors(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusUnauthorized)
	recorder.replies = []string{"bad token " + fakeMatrixToken}

	sender := NewMatrix(recorder.client(), "", "https://matrix-redact.example.org", "!room:matrix-redact.example.org", fakeMatrixToken)
	err := sender.Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil {
		t.Fatal("expected unauthorized error")
	}
	assertSecretMasked(t, err, fakeMatrixToken)
}

func TestMatrixReusesTxnIDAcrossRetries(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusOK)
	sender := NewMatrix(recorder.client(), "mx-retry", "https://matrix-retry.example.org", "!retry:matrix-retry.example.org", fakeMatrixToken)

	if err := sender.Send(t.Context(), Message{Title: "Alert", Body: "body"}); err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}

	requests := recorder.recorded()
	if len(requests) != 3 {
		t.Fatalf("expected 3 attempts, got %d", len(requests))
	}
	prefix := "/_matrix/client/v3/rooms/%21retry:matrix-retry.example.org/send/m.room.message/mx-retry_"
	if !strings.HasPrefix(requests[0].path, prefix) || len(requests[0].path) == len(prefix) {
		t.Fatalf("expected scoped txnId prefix %q, got %q", prefix, requests[0].path)
	}
	if requests[1].path != requests[0].path || requests[2].path != requests[0].path {
		t.Fatalf("expected identical txnId across retries, got %q, %q, %q", requests[0].path, requests[1].path, requests[2].path)
	}
}

func TestMatrixScopesTxnIDByChannelName(t *testing.T) {
	t.Parallel()

	recAlpha := newRecorder()
	recBeta := newRecorder()
	alpha := NewMatrix(recAlpha.client(), "mx-alpha", "https://matrix-scope.example.net", "!alpha:matrix-scope.example.net", fakeMatrixToken)
	beta := NewMatrix(recBeta.client(), "mx-beta", "https://matrix-scope.example.net", "!beta:matrix-scope.example.net", fakeMatrixToken)

	msg := Message{ID: "evt-1", Title: "T", Body: "B"}
	if err := alpha.Send(t.Context(), msg); err != nil {
		t.Fatalf("alpha send 1: %v", err)
	}
	if err := beta.Send(t.Context(), msg); err != nil {
		t.Fatalf("beta send: %v", err)
	}
	if err := alpha.Send(t.Context(), msg); err != nil {
		t.Fatalf("alpha send 2: %v", err)
	}

	alphaReqs := recAlpha.recorded()
	betaReqs := recBeta.recorded()
	if len(alphaReqs) != 2 || len(betaReqs) != 1 {
		t.Fatalf("unexpected request counts alpha=%d beta=%d", len(alphaReqs), len(betaReqs))
	}
	if !strings.HasSuffix(alphaReqs[0].path, "/mx-alpha_evt-1") || alphaReqs[1].path != alphaReqs[0].path {
		t.Fatalf("expected alpha requests to reuse mx-alpha_evt-1, got %q, %q", alphaReqs[0].path, alphaReqs[1].path)
	}
	if !strings.HasSuffix(betaReqs[0].path, "/mx-beta_evt-1") {
		t.Fatalf("expected beta request to use mx-beta_evt-1, got %q", betaReqs[0].path)
	}
}

func TestMatrixRejectsUnparsableEndpoint(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()
	sender := NewMatrix(recorder.client(), "mx-unparsable", "https://matrix-unparsable.example.com/%zz", "!room:matrix-unparsable.example.com", fakeMatrixToken)

	err := sender.Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "create matrix event request") || !strings.Contains(err.Error(), `invalid URL escape "%zz"`) {
		t.Fatalf("expected the unparsable endpoint to surface, got %v", err)
	}
	if requests := recorder.recorded(); len(requests) != 0 {
		t.Fatalf("expected no request for an unparsable endpoint, got %+v", requests)
	}
}

func TestMatrixCoercesInvalidUTF8InMessage(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()
	sender := NewMatrix(recorder.client(), "", "https://matrix-utf8.example.com", "!room:matrix-utf8.example.com", fakeMatrixToken)

	if err := sender.Send(t.Context(), Message{Title: "broken \xff title", Body: "body \xfe"}); err != nil {
		t.Fatalf("expected invalid UTF-8 to be coerced instead of failing the send, got %v", err)
	}

	var payload matrixText
	decodeJSON(t, recorder.recorded()[0].body, &payload)
	if payload.Body != "broken � title\n\nbody �" {
		t.Fatalf("expected replacement runes in the plain body, got %q", payload.Body)
	}
}

func TestMatrixSurfacesMarshalFailure(t *testing.T) {
	previous := marshalJSON
	t.Cleanup(func() { marshalJSON = previous })
	marshalJSON = func(any) ([]byte, error) {
		return nil, errors.New("matrix payload encode error")
	}

	recorder := newRecorder()
	sender := NewMatrix(recorder.client(), "mx-marshal", "https://matrix-marshal.example.net", "!room:matrix-marshal.example.net", fakeMatrixToken)

	err := sender.Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "marshal matrix message") {
		t.Fatalf("expected marshal failure to surface, got %v", err)
	}
	if requests := recorder.recorded(); len(requests) != 0 {
		t.Fatalf("expected no request on marshal failure, got %+v", requests)
	}
}
