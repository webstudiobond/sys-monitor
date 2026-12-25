package journal

import (
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestArgs(t *testing.T) {
	t.Parallel()

	shared := []string{"--output=json", "--output-fields=MESSAGE", "--follow", "--no-pager"}
	matches := []string{"_SYSTEMD_UNIT=first.service", "_SYSTEMD_UNIT=second.service"}
	since := time.Date(2026, 12, 31, 23, 59, 50, 0, time.UTC)
	tests := []struct {
		name   string
		cursor string
		since  time.Time
		want   string
	}{
		{name: "first run follows the live tail", want: "--lines=0"},
		{name: "saved cursor", cursor: "s=7f;i=2", want: "--after-cursor=s=7f;i=2"},
		{name: "cursor takes precedence over since", cursor: "s=7f;i=2", since: since, want: "--after-cursor=s=7f;i=2"},
		{name: "empty cursor resumes from since", since: time.Date(2026, 12, 31, 23, 59, 50, 800_000_000, time.UTC), want: "--since=@1798761590"},
		{name: "empty cursor resumes on new years day", since: time.Date(2027, 1, 1, 0, 0, 10, 0, time.UTC), want: "--since=@1798761610"},
		{name: "pre-epoch timestamp falls back to the live tail", since: time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC), want: "--lines=0"},
		{name: "cursor with a space falls back to since", cursor: "s=7f i=2", since: since.Add(time.Second), want: "--since=@1798761591"},
		{name: "cursor with a control character falls back to since", cursor: "s=7f;i=2\x1b", since: since.Add(2 * time.Second), want: "--since=@1798761592"},
		{name: "cursor with a non ascii byte falls back to since", cursor: "s=7f;i=2\xff", since: since.Add(3 * time.Second), want: "--since=@1798761593"},
		{name: "cursor beyond the size limit falls back to since", cursor: strings.Repeat("s", maxCursorBytes+1), since: since.Add(4 * time.Second), want: "--since=@1798761594"},
		{name: "cursor of the size limit is used", cursor: strings.Repeat("s", maxCursorBytes), since: since.Add(5 * time.Second), want: "--after-cursor=" + strings.Repeat("s", maxCursorBytes)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			want := slices.Concat(shared, []string{tc.want}, []string{"--"}, matches)
			if got := Args(tc.cursor, tc.since, matches...); !slices.Equal(got, want) {
				t.Fatalf("unexpected journalctl arguments %q, want %q", got, want)
			}
		})
	}
}

func TestArgsSeparatesMatchesFromOptionsOnlyWhenThereAreMatches(t *testing.T) {
	t.Parallel()

	if bare := Args("", time.Time{}); slices.Contains(bare, "--") {
		t.Fatalf("expected no dangling separator without matches, got %q", bare)
	}
	withMatches := Args("", time.Time{}, "--unit=ssh.service")
	separator := slices.Index(withMatches, "--")
	if separator < 0 || separator != len(withMatches)-2 || withMatches[separator+1] != "--unit=ssh.service" {
		t.Fatalf("expected the matches to follow the separator, got %q", withMatches)
	}
}

func TestStreamExposesItsChannels(t *testing.T) {
	t.Parallel()

	stream := Open(t.Context(), blockingWriterRunner{}, nil)

	if stream.Oversized() == nil || stream.Exit() == nil {
		t.Fatal("expected the stream to expose its oversized and exit channels")
	}
	stream.Close()
}

func TestOpenCloseUnblocksBlockedWriter(t *testing.T) {
	t.Parallel()

	stream := Open(t.Context(), blockingWriterRunner{}, nil)

	deadline := time.Now().Add(2 * time.Second)
	for len(stream.Entries()) < queueSize && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(stream.Entries()) < queueSize {
		stream.Close()
		t.Fatalf("expected entries channel to fill to %d, got %d", queueSize, len(stream.Entries()))
	}

	closed := make(chan struct{})
	go func() {
		stream.Close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream.Close() to unblock writer")
	}

	select {
	case err := <-stream.Exit():
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("expected ErrClosedPipe from unblocked writer, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream.Exit()")
	}
}

func TestOpenHandlesReaderCloseError(t *testing.T) {
	var closeCalls atomic.Int32
	previousPipe := newJournalPipe
	newJournalPipe = func() (io.ReadCloser, io.WriteCloser) {
		r, w := io.Pipe()
		return &failingCloseReader{
			PipeReader: r,
			calls:      &closeCalls,
			err:        errors.New("pipe reader close failure"),
		}, w
	}
	t.Cleanup(func() {
		newJournalPipe = previousPipe
	})

	stream := Open(t.Context(), blockingWriterRunner{}, nil)
	stream.Close()

	select {
	case err := <-stream.Exit():
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("expected ErrClosedPipe from closed pipe, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream.Exit()")
	}
	if closeCalls.Load() < 2 {
		t.Fatalf("expected both stream.Close and reader goroutine to invoke Close, got %d", closeCalls.Load())
	}
}
