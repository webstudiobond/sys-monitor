package notify

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

var errConnectionReset = errors.New("connection reset by peer")

type sliceBackedError struct {
	msg  string
	tags []string
}

func (e sliceBackedError) Error() string {
	return e.msg
}

func TestRedactMasksEveryOccurrenceOfTheSecret(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf(`Post "https://telegram.example.org/bot%s/sendMessage": %w`, fakeBotToken, errConnectionReset)
	wrapped := fmt.Errorf("send: %w", redact(fakeBotToken, err))

	want := `send: Post "https://telegram.example.org/bot[redacted]/sendMessage": connection reset by peer`
	if got := wrapped.Error(); got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
	assertSecretMasked(t, wrapped, fakeBotToken)
}

func TestRedactPreservesTheErrorChainWithoutLeakingSecret(t *testing.T) {
	t.Parallel()

	cause := &url.Error{Op: "Post", URL: "https://telegram.example.org/bot" + fakeBotToken + "/sendMessage", Err: errConnectionReset}
	err := redact(fakeBotToken, fmt.Errorf("send: %w", cause))

	if !errors.Is(err, errConnectionReset) {
		t.Fatalf("expected the cause to stay reachable, got %v", err)
	}
	link, ok := errors.AsType[*url.Error](err)
	if !ok {
		t.Fatalf("expected the url error to stay reachable, got %v", err)
	}
	if link == cause {
		t.Fatal("expected the url error to be cloned without the raw secret")
	}
	if !strings.Contains(link.URL, redactedPlaceholder) {
		t.Fatalf("expected the url to be masked, got %q", link.URL)
	}
	assertSecretMasked(t, err, fakeBotToken)
}

func TestRedactSanitizesMultiUnwrapAndRetryableErrors(t *testing.T) {
	t.Parallel()

	cause := &url.Error{Op: "Put", URL: "https://telegram.example.org/bot" + fakeBotToken + "/sendMessage", Err: errConnectionReset}
	err := redact(fakeBotToken, retryable(fmt.Errorf("request failed: %w", cause)))

	if !errors.Is(err, errRetryable) {
		t.Fatalf("expected errRetryable to remain reachable, got %v", err)
	}
	if !errors.Is(err, errConnectionReset) {
		t.Fatalf("expected errConnectionReset to remain reachable, got %v", err)
	}
	link, ok := errors.AsType[*url.Error](err)
	if !ok {
		t.Fatalf("expected *url.Error to remain reachable, got %v", err)
	}
	if !strings.Contains(link.URL, redactedPlaceholder) {
		t.Fatalf("expected the url to be masked, got %q", link.URL)
	}
	assertSecretMasked(t, err, fakeBotToken)
}

func TestRedactSanitizesStatusError(t *testing.T) {
	t.Parallel()

	raw := &statusError{code: 403, body: "invalid token " + fakeBotToken}
	err := redact(fakeBotToken, retryable(raw))

	statusErr, ok := errors.AsType[*statusError](err)
	if !ok {
		t.Fatalf("expected *statusError to remain reachable, got %v", err)
	}
	if statusErr == raw || statusErr.code != 403 {
		t.Fatalf("expected cloned sanitized statusError, got %+v", statusErr)
	}
	assertSecretMasked(t, err, fakeBotToken)
}

func TestRedactMasksURLEscapedSecret(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		mask string
		text string
		want string
	}{
		{
			name: "uppercase QueryEscape",
			mask: fakeBotToken,
			text: "query token=" + url.QueryEscape(fakeBotToken) + " failed",
			want: "query token=[redacted] failed",
		},
		{
			name: "lowercase percent encoding",
			mask: fakeBotToken,
			text: "query token=" + strings.ReplaceAll(url.QueryEscape(fakeBotToken), "%3A", "%3a") + " failed",
			want: "query token=[redacted] failed",
		},
		{
			name: "PathEscape with colon and slash",
			mask: "100:alpha/beta",
			text: "path=/bot" + url.PathEscape("100:alpha/beta") + "/sendMessage",
			want: "path=/bot[redacted]/sendMessage",
		},
		{
			name: "raw secret containing percent",
			mask: "tk%25secret",
			text: "raw=tk%25secret failed",
			want: "raw=[redacted] failed",
		},
		{
			name: "encoded secret containing percent",
			mask: "tk%25secret",
			text: "encoded=" + url.QueryEscape("tk%25secret") + " failed",
			want: "encoded=[redacted] failed",
		},
		{
			name: "space encoded as plus",
			mask: "tk space",
			text: "plus=tk+space failed",
			want: "plus=[redacted] failed",
		},
		{
			name: "multiple encoded occurrences",
			mask: "100:x/y",
			text: "first=100%3ax%2fy second=100%3Ax%2Fy",
			want: "first=[redacted] second=[redacted]",
		},
		{
			name: "invalid percent sequence passes through",
			mask: "101:x/y",
			text: "unrelated=%zz value",
			want: "unrelated=%zz value",
		},
		{
			name: "truncated encoded prefix passes through",
			mask: "102:x/y",
			text: "tail=102%3a",
			want: "tail=102%3a",
		},
		{
			name: "raw secret with unrelated percent in message",
			mask: "103:x/y",
			text: "raw=103:x/y loss=50%20ok",
			want: "raw=[redacted] loss=50%20ok",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := redact(tc.mask, errors.New(tc.text))
			if got := err.Error(); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestRedactHandlesNestedURLErrorAndNonComparableLeaf(t *testing.T) {
	t.Parallel()

	leafWithSecret := sliceBackedError{tags: []string{"net"}, msg: "token=" + fakeBotToken}
	innerWithSecret := &url.Error{Op: "Get", URL: "https://telegram.example.org/bot" + fakeBotToken, Err: leafWithSecret}
	outerWithSecret := &url.Error{Op: "Head", URL: "https://telegram.example.org/bot" + fakeBotToken, Err: innerWithSecret}
	assertSecretMasked(t, redact(fakeBotToken, outerWithSecret), fakeBotToken)

	leafClean := sliceBackedError{tags: []string{"net"}, msg: "network down"}
	innerClean := &url.Error{Op: "Get", URL: "https://telegram.example.org/bot" + fakeBotToken, Err: leafClean}
	outerClean := &url.Error{Op: "Head", URL: "https://telegram.example.org/bot" + fakeBotToken, Err: innerClean}

	err := redact(fakeBotToken, outerClean)
	assertSecretMasked(t, err, fakeBotToken)
	if _, ok := errors.AsType[sliceBackedError](err); !ok {
		t.Fatal("expected clean non-comparable leaf error type to remain reachable")
	}
}

func TestRedactPassesThroughWithoutWork(t *testing.T) {
	t.Parallel()

	if got := redact(fakeBotToken, nil); got != nil {
		t.Fatalf("expected a nil error to stay nil, got %v", got)
	}
	if got := redact("", errConnectionReset); !errors.Is(got, errConnectionReset) {
		t.Fatalf("expected an error without a secret to stay as it is, got %v", got)
	}
	unmodified := redact(fakeBotToken, retryable(errConnectionReset))
	if !errors.Is(unmodified, errRetryable) || !errors.Is(unmodified, errConnectionReset) {
		t.Fatalf("expected unrelated multi-error to pass through, got %v", unmodified)
	}
}

func TestRedactKeepsURLErrorWithoutSecretAsIs(t *testing.T) {
	t.Parallel()

	cause := &url.Error{Op: "Post", URL: "https://notify.example.com/alerts", Err: errConnectionReset}
	got, ok := errors.AsType[*url.Error](redact(fakeBotToken, cause))
	if !ok || got != cause {
		t.Fatalf("expected the url error without the secret to stay untouched, got %#v", got)
	}
}

func TestRedactKeepsUnrelatedTextIntact(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("unexpected status 403: %w", errConnectionReset)
	if got := redact(fakeBotToken, err); got.Error() != err.Error() {
		t.Fatalf("expected %q, got %q", err.Error(), got.Error())
	}
}
