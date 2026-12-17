package audit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

func TestJournalArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		since  time.Time
		name   string
		cursor string
		want   []string
	}{
		{name: "first run", cursor: "", want: []string{linesFlag}},
		{name: "resumed run", cursor: "s=7f;i=2", want: []string{afterCursorFlag + "s=7f;i=2"}},
		{name: "cursor takes precedence over since", cursor: "s=7f;i=2", since: time.Date(2026, 12, 31, 23, 59, 50, 0, time.UTC), want: []string{afterCursorFlag + "s=7f;i=2"}},
		{name: "empty cursor resumes before midnight on new years eve", cursor: "", since: time.Date(2026, 12, 31, 23, 59, 50, 800_000_000, time.UTC), want: []string{"--since=@1798761590"}},
		{name: "empty cursor resumes on new years day", cursor: "", since: time.Date(2027, 1, 1, 0, 0, 10, 0, time.UTC), want: []string{"--since=@1798761610"}},
		{name: "pre-epoch timestamp falls back to live tail", cursor: "", since: time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC), want: []string{linesFlag}},
	}

	shared := []string{"--output=json", "--output-fields=MESSAGE", "--follow", "--no-pager"}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			args := journalArgs(tc.cursor, tc.since)
			want := append(append(slices.Clone(shared), tc.want[0]), sshUnitMatch, sshdUnitMatch)
			if !slices.Equal(args, want) {
				t.Fatalf("unexpected journalctl arguments %q, want %q", args, want)
			}
		})
	}
}

func TestParseEntry(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	tests := []struct {
		name    string
		line    string
		want    entry
		wantErr string
	}{
		{
			name: "text message",
			line: `{"__CURSOR":"s=1;i=2","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"Accepted publickey for root","_BOOT_ID":"b"}`,
			want: entry{cursor: "s=1;i=2", at: at, message: "Accepted publickey for root"},
		},
		{
			name: "binary message",
			line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":[65,66,255]}`,
			want: entry{cursor: "s=1", at: at, message: "AB\xff"},
		},
		{
			name: "oversized message",
			line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":null}`,
			want: entry{cursor: "s=1", at: at},
		},
		{name: "missing cursor", line: `{"__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"x"}`, wantErr: "lacks a cursor"},
		{name: "bad timestamp", line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"now","MESSAGE":"x"}`, wantErr: "lacks a cursor"},
		{name: "broken message", line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1","MESSAGE":[1,"x"]}`, wantErr: "malformed MESSAGE"},
		{name: "not json", line: "not json", wantErr: "malformed journal record"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseEntry([]byte(tc.line))
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case got != tc.want:
				t.Fatalf("expected %+v, got %+v", tc.want, got)
			}
		})
	}
}

func TestDecodeMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		want    string
		raw     json.RawMessage
		wantErr bool
	}{
		{name: "absent", raw: nil},
		{name: "null", raw: json.RawMessage(`null`)},
		{name: "text", raw: json.RawMessage(`"text"`), want: "text"},
		{name: "number", raw: json.RawMessage(`7`), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeMessage(tc.raw)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("expected %q, %v, got %q, %v", tc.want, tc.wantErr, got, err)
			}
		})
	}
}

func TestReadEntries(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	var lines strings.Builder
	lines.WriteString(journalLine(t, "c1", at, "first") + "\n")
	lines.WriteString("broken\n")
	lines.WriteString(journalLine(t, "c2", at, "second") + "\n")

	entries := make(chan entry, 4)
	oversized := make(chan int64, 1)
	readEntries(strings.NewReader(lines.String()), entries, oversized, t.Context().Done())
	close(entries)
	close(oversized)

	var got []entry
	for current := range entries {
		got = append(got, current)
	}
	want := []entry{{cursor: "c1", at: at, message: "first"}, {cursor: "c2", at: at, message: "second"}}
	if !slices.Equal(got, want) {
		t.Fatalf("expected %+v, got %+v", want, got)
	}
	if len(oversized) != 0 {
		t.Fatalf("expected no oversized warnings, got %d", len(oversized))
	}
}

func TestReadEntriesStopsWhenCanceled(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	var lines strings.Builder
	for range journalQueueSize * 2 {
		lines.WriteString(journalLine(t, "c1", at, "first") + "\n")
	}

	done := make(chan struct{})
	close(done)
	entries := make(chan entry, journalQueueSize)
	oversized := make(chan int64, 1)
	readEntries(strings.NewReader(lines.String()), entries, oversized, done)

	if got := len(entries); got > journalQueueSize {
		t.Fatalf("expected the reader to stop with the context, got %d buffered entries", got)
	}
}

func TestReadEntriesSkipsOversizedLineAndContinues(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	hugePayload := strings.Repeat("x", journalLineLimit+1024)
	var lines strings.Builder
	lines.WriteString(journalLine(t, "c1", at, "before") + "\n")
	lines.WriteString(journalLine(t, "c-big", at, hugePayload) + "\n")
	lines.WriteString(journalLine(t, "c2", at, "after") + "\n")

	entries := make(chan entry, 4)
	oversized := make(chan int64, 1)
	readEntries(strings.NewReader(lines.String()), entries, oversized, t.Context().Done())
	close(entries)
	close(oversized)

	var got []entry
	for current := range entries {
		got = append(got, current)
	}
	want := []entry{{cursor: "c1", at: at, message: "before"}, {cursor: "c2", at: at, message: "after"}}
	if !slices.Equal(got, want) {
		t.Fatalf("expected %+v, got %+v", want, got)
	}
	size, ok := <-oversized
	if !ok || size <= journalLineLimit {
		t.Fatalf("expected oversized byte count > %d, got %d (ok=%v)", journalLineLimit, size, ok)
	}
}

type readResult struct {
	err  error
	data []byte
}

type scriptedReader struct {
	results []readResult
}

func (r *scriptedReader) Read(p []byte) (int, error) {
	if len(r.results) == 0 {
		return 0, io.EOF
	}
	current := r.results[0]
	r.results = r.results[1:]
	return copy(p, current.data), current.err
}

func TestReadEntriesStopsOnReadError(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	errBrokenJournal := errors.New("journal is unreadable")
	reader := &scriptedReader{results: []readResult{
		{data: []byte(journalLine(t, "c1", at, "first") + "\n")},
		{data: []byte("truncated"), err: errBrokenJournal},
		{data: []byte(journalLine(t, "c2", at, "second") + "\n")},
	}}
	entries := make(chan entry, 4)
	oversized := make(chan int64, 1)

	readEntries(reader, entries, oversized, t.Context().Done())

	if got := len(entries); got != 1 {
		t.Fatalf("expected only the entry before the read error, got %d", got)
	}
	if got := len(reader.results); got != 1 {
		t.Fatalf("expected the reader to stop at the read error, got %d unconsumed results", got)
	}
}

func TestReadLimitedLine(t *testing.T) {
	t.Parallel()

	across := strings.Repeat("a", journalBufferSize+17)
	split := strings.Repeat("a", journalBufferSize-1)
	beyond := strings.Repeat("x", journalLineLimit+journalBufferSize+5)

	tests := []struct {
		name      string
		line      string
		want      string
		wantBytes int64
		tooLong   bool
	}{
		{name: "line across buffer chunks", line: across + "\n", want: across, wantBytes: int64(len(across))},
		{name: "carriage return split from its newline", line: split + "\r\n", want: split, wantBytes: int64(len(split))},
		{name: "line beyond the limit and a buffer chunk", line: beyond + "\n", tooLong: true, wantBytes: int64(len(beyond))},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reader := bufio.NewReaderSize(strings.NewReader(tc.line), journalBufferSize)
			line, err := readLimitedLine(reader, journalLineLimit)
			if err != nil || line.tooLong != tc.tooLong || line.bytes != tc.wantBytes || string(line.data) != tc.want {
				t.Fatalf("expected %d bytes, tooLong=%v, data length %d, got %d bytes, tooLong=%v, data length %d and %v",
					tc.wantBytes, tc.tooLong, len(tc.want), line.bytes, line.tooLong, len(line.data), err)
			}
		})
	}
}

func TestTrimLineEnding(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		chunk      string
		prev       string
		want       string
		droppedCR  int
		hasNewline bool
	}{
		{name: "incomplete line", chunk: "partial", want: "partial"},
		{name: "newline", chunk: "entry\n", hasNewline: true, want: "entry"},
		{name: "carriage return and newline", chunk: "record\r\n", hasNewline: true, want: "record"},
		{name: "newline after a split carriage return", chunk: "\n", prev: "chunk\r", hasNewline: true, droppedCR: 1},
		{name: "newline after a complete chunk", chunk: "\n", prev: "chunk", hasNewline: true},
		{name: "newline without a previous chunk", chunk: "\n", hasNewline: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, droppedCR := trimLineEnding([]byte(tc.chunk), tc.hasNewline, []byte(tc.prev))
			if string(got) != tc.want || droppedCR != tc.droppedCR {
				t.Fatalf("expected %q without %d carriage returns, got %q and %d", tc.want, tc.droppedCR, got, droppedCR)
			}
		})
	}
}

func TestNotifyOversized(t *testing.T) {
	t.Parallel()

	notifyOversized(nil, journalLineLimit+1)

	oversized := make(chan int64, 1)
	notifyOversized(oversized, journalLineLimit+1)
	notifyOversized(oversized, journalLineLimit+2)

	if got := len(oversized); got != 1 {
		t.Fatalf("expected a single buffered warning, got %d", got)
	}
	if size := <-oversized; size != journalLineLimit+1 {
		t.Fatalf("expected the first warning to be kept, got %d", size)
	}
}

type blockingWriterRunner struct{}

func (blockingWriterRunner) Run(_ context.Context, spec *cmdexec.Spec) error {
	line := `{"__CURSOR":"s=flood;i=1","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"flood"}`
	for {
		if _, err := fmt.Fprintln(spec.Stdout, line); err != nil {
			return err
		}
	}
}

func (blockingWriterRunner) Output(context.Context, *cmdexec.Spec) ([]byte, error) {
	return nil, errors.New("not implemented")
}

func TestOpenJournalCloseUnblocksBlockedWriter(t *testing.T) {
	t.Parallel()

	stream := openJournal(t.Context(), blockingWriterRunner{}, "", time.Time{})

	deadline := time.Now().Add(2 * time.Second)
	for len(stream.entries) < journalQueueSize && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(stream.entries) < journalQueueSize {
		stream.close()
		t.Fatalf("expected entries channel to fill to %d, got %d", journalQueueSize, len(stream.entries))
	}

	closed := make(chan struct{})
	go func() {
		stream.close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream.close() to unblock writer")
	}

	select {
	case err := <-stream.exit:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("expected ErrClosedPipe from unblocked writer, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream.exit")
	}
}

type failingCloseReader struct {
	*io.PipeReader
	calls *atomic.Int32
	err   error
}

func (r *failingCloseReader) Close() error {
	r.calls.Add(1)
	return errors.Join(r.PipeReader.Close(), r.err)
}

func TestOpenJournalHandlesReaderCloseError(t *testing.T) {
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

	stream := openJournal(t.Context(), blockingWriterRunner{}, "", time.Time{})
	stream.close()

	select {
	case err := <-stream.exit:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("expected ErrClosedPipe from closed pipe, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream.exit")
	}
	if closeCalls.Load() < 2 {
		t.Fatalf("expected both stream.close and reader goroutine to invoke Close, got %d", closeCalls.Load())
	}
}
