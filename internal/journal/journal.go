// Package journal follows a systemd journal through a single journalctl process, turning its JSON
// records into entries and supplying the supervision that keeps a followed stream running.
package journal

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

const (
	// LineLimit is the largest journal record, in bytes, that is delivered instead of skipped.
	LineLimit = 256 * 1024
	// RetryBase is the delay before the second attempt to start a stream that keeps ending.
	RetryBase = time.Second
	// BacklogGrace is how long a stream that resumed from a saved position keeps collecting replayed
	// records before it reports them as missed while the monitor was down.
	BacklogGrace = 15 * time.Second
	// BacklogLimit is how long a replay may keep collecting records at most once it delivered its
	// first one, so that a journal which keeps producing old records cannot hold back live alerts.
	BacklogLimit = time.Minute
)

const (
	queueSize      = 16
	bufferSize     = 64 * 1024
	retryShifts    = 6
	maxDelay       = time.Minute
	maxCursorBytes = 1024
)

// Entry is one journal record with the position and the time the journal gave it.
type Entry struct {
	Cursor  string
	At      time.Time
	Message string
}

// Args returns the journalctl arguments that follow the records matching matches from cursor, or
// from the time since when no usable cursor was saved yet, or from the live tail when neither is
// known. Only a plain token of a cursor is handed to journalctl, and matches are separated from the
// options so that none of them can be taken for one.
func Args(cursor string, since time.Time, matches ...string) []string {
	args := []string{"--output=json", "--output-fields=MESSAGE", "--follow", "--no-pager"}
	switch {
	case plainCursor(cursor):
		args = append(args, "--after-cursor="+cursor)
	case !since.IsZero() && since.Unix() >= 0:
		args = append(args, "--since=@"+strconv.FormatInt(since.Unix(), 10))
	default:
		args = append(args, "--lines=0")
	}
	if len(matches) == 0 {
		return args
	}
	args = append(args, "--")
	return append(args, matches...)
}

func plainCursor(cursor string) bool {
	if cursor == "" || len(cursor) > maxCursorBytes {
		return false
	}
	for index := range len(cursor) {
		if cursor[index] < 0x21 || cursor[index] > 0x7e {
			return false
		}
	}
	return true
}

// Stream is a followed journal delivered as parsed entries until journalctl ends or the stream is
// closed.
type Stream struct {
	entries   chan Entry
	oversized chan int64
	exit      chan error
	cancel    context.CancelFunc
	reader    io.ReadCloser
	done      chan struct{}
	closeOnce sync.Once
}

// Entries returns the parsed records in journal order; the channel is closed when the stream ends.
func (s *Stream) Entries() <-chan Entry {
	return s.entries
}

// Oversized reports the size of each record that was skipped for exceeding LineLimit; at most one
// report is buffered while the consumer is busy.
func (s *Stream) Oversized() <-chan int64 {
	return s.oversized
}

// Exit delivers the error that ended journalctl once the stream is closed or has ended.
func (s *Stream) Exit() <-chan error {
	return s.exit
}

// Close stops journalctl and releases its pipe, which also unblocks a writer stuck on a full stream.
func (s *Stream) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		closeReader(s.reader)
		<-s.done
	})
}

// Open starts journalctl with args and streams its records until journalctl ends, ctx is done, or
// the stream is closed.
func Open(ctx context.Context, runner cmdexec.Runner, args []string) *Stream {
	streamCtx, cancel := context.WithCancel(ctx)
	reader, writer := newJournalPipe()
	stream := &Stream{
		entries:   make(chan Entry, queueSize),
		oversized: make(chan int64, 1),
		exit:      make(chan error, 1),
		cancel:    cancel,
		reader:    reader,
		done:      make(chan struct{}),
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		runErr := runner.Run(streamCtx, &cmdexec.Spec{Name: cmdexec.BinJournalctl, Args: args, Stdout: writer})
		stream.exit <- errors.Join(runErr, writer.Close())
	})
	wg.Go(func() {
		defer close(stream.entries)
		defer close(stream.oversized)
		defer closeReader(reader)
		readEntries(reader, stream.entries, stream.oversized, streamCtx.Done())
	})
	go func() {
		wg.Wait()
		close(stream.done)
	}()

	return stream
}

func defaultJournalPipe() (io.ReadCloser, io.WriteCloser) {
	return io.Pipe()
}

var newJournalPipe = defaultJournalPipe

func closeReader(reader io.Closer) {
	if err := reader.Close(); err != nil {
		slog.Debug("closing journal pipe reader failed", "error", err)
	}
}
