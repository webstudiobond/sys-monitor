package journal

import (
	"bufio"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadEntries(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	var lines strings.Builder
	lines.WriteString(journalLine(t, "c1", at, "first") + "\n")
	lines.WriteString("broken\n")
	lines.WriteString(journalLine(t, "c2", at, "second") + "\n")

	entries := make(chan Entry, 4)
	oversized := make(chan int64, 1)
	readEntries(strings.NewReader(lines.String()), entries, oversized, t.Context().Done())
	close(entries)
	close(oversized)

	var got []Entry
	for current := range entries {
		got = append(got, current)
	}
	want := []Entry{{Cursor: "c1", At: at, Message: "first"}, {Cursor: "c2", At: at, Message: "second"}}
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
	for range queueSize * 2 {
		lines.WriteString(journalLine(t, "c1", at, "first") + "\n")
	}

	done := make(chan struct{})
	close(done)
	entries := make(chan Entry, queueSize)
	oversized := make(chan int64, 1)
	readEntries(strings.NewReader(lines.String()), entries, oversized, done)

	if got := len(entries); got > queueSize {
		t.Fatalf("expected the reader to stop with the context, got %d buffered entries", got)
	}
}

func TestReadEntriesSkipsOversizedLineAndContinues(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	hugePayload := strings.Repeat("x", LineLimit+1024)
	var lines strings.Builder
	lines.WriteString(journalLine(t, "c1", at, "before") + "\n")
	lines.WriteString(journalLine(t, "c-big", at, hugePayload) + "\n")
	lines.WriteString(journalLine(t, "c2", at, "after") + "\n")

	entries := make(chan Entry, 4)
	oversized := make(chan int64, 1)
	readEntries(strings.NewReader(lines.String()), entries, oversized, t.Context().Done())
	close(entries)
	close(oversized)

	var got []Entry
	for current := range entries {
		got = append(got, current)
	}
	want := []Entry{{Cursor: "c1", At: at, Message: "before"}, {Cursor: "c2", At: at, Message: "after"}}
	if !slices.Equal(got, want) {
		t.Fatalf("expected %+v, got %+v", want, got)
	}
	size, ok := <-oversized
	if !ok || size <= LineLimit {
		t.Fatalf("expected oversized byte count > %d, got %d (ok=%v)", LineLimit, size, ok)
	}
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
	entries := make(chan Entry, 4)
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

	across := strings.Repeat("a", bufferSize+17)
	split := strings.Repeat("a", bufferSize-1)
	beyond := strings.Repeat("x", LineLimit+bufferSize+5)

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

			reader := bufio.NewReaderSize(strings.NewReader(tc.line), bufferSize)
			line, err := readLimitedLine(reader, LineLimit)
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

	notifyOversized(nil, LineLimit+1)

	oversized := make(chan int64, 1)
	notifyOversized(oversized, LineLimit+1)
	notifyOversized(oversized, LineLimit+2)

	if got := len(oversized); got != 1 {
		t.Fatalf("expected a single buffered warning, got %d", got)
	}
	if size := <-oversized; size != LineLimit+1 {
		t.Fatalf("expected the first warning to be kept, got %d", size)
	}
}
