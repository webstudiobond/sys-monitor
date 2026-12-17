package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

const (
	sshUnitMatch      = "_SYSTEMD_UNIT=ssh.service"
	sshdUnitMatch     = "_SYSTEMD_UNIT=sshd.service"
	journalQueueSize  = 16
	journalBufferSize = 64 * 1024
	journalLineLimit  = 256 * 1024
)

type entry struct {
	cursor  string
	at      time.Time
	message string
}

type journalRecord struct {
	Cursor   string          `json:"__CURSOR"`
	Realtime string          `json:"__REALTIME_TIMESTAMP"`
	Message  json.RawMessage `json:"MESSAGE"`
}

func journalArgs(cursor string, since time.Time) []string {
	args := []string{"--output=json", "--output-fields=MESSAGE", "--follow", "--no-pager"}
	switch {
	case cursor != "":
		args = append(args, "--after-cursor="+cursor)
	case !since.IsZero() && since.Unix() >= 0:
		args = append(args, "--since=@"+strconv.FormatInt(since.Unix(), 10))
	default:
		args = append(args, "--lines=0")
	}
	return append(args, sshUnitMatch, sshdUnitMatch)
}

func parseEntry(line []byte) (entry, error) {
	var record journalRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return entry{}, fmt.Errorf("malformed journal record: %w", err)
	}
	stamp, err := strconv.ParseInt(record.Realtime, 10, 64)
	if err != nil || record.Cursor == "" {
		return entry{}, errors.New("journal record lacks a cursor or a realtime timestamp")
	}
	message, err := decodeMessage(record.Message)
	if err != nil {
		return entry{}, err
	}
	return entry{cursor: record.Cursor, at: time.UnixMicro(stamp), message: message}, nil
}

func decodeMessage(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var binary []byte
	if err := json.Unmarshal(raw, &binary); err != nil {
		return "", fmt.Errorf("malformed MESSAGE field: %w", err)
	}
	return string(binary), nil
}

type journalStream struct {
	entries   <-chan entry
	oversized <-chan int64
	exit      <-chan error
	cancel    context.CancelFunc
	reader    io.ReadCloser
	done      chan struct{}
	closeOnce sync.Once
}

func defaultJournalPipe() (io.ReadCloser, io.WriteCloser) {
	return io.Pipe()
}

var newJournalPipe = defaultJournalPipe

func closeJournalReader(reader io.Closer) {
	if err := reader.Close(); err != nil {
		slog.Debug("closing journal pipe reader failed", "error", err)
	}
}

func (s *journalStream) close() {
	s.closeOnce.Do(func() {
		s.cancel()
		closeJournalReader(s.reader)
		<-s.done
	})
}

func openJournal(ctx context.Context, runner cmdexec.Runner, cursor string, since time.Time) *journalStream {
	streamCtx, cancel := context.WithCancel(ctx)
	reader, writer := newJournalPipe()
	entries := make(chan entry, journalQueueSize)
	oversized := make(chan int64, 1)
	exit := make(chan error, 1)
	done := make(chan struct{})

	var wg sync.WaitGroup
	wg.Go(func() {
		runErr := runner.Run(streamCtx, &cmdexec.Spec{Name: cmdexec.BinJournalctl, Args: journalArgs(cursor, since), Stdout: writer})
		exit <- errors.Join(runErr, writer.Close())
	})
	wg.Go(func() {
		defer close(entries)
		defer close(oversized)
		defer closeJournalReader(reader)
		readEntries(reader, entries, oversized, streamCtx.Done())
	})
	go func() {
		wg.Wait()
		close(done)
	}()

	return &journalStream{
		entries:   entries,
		oversized: oversized,
		exit:      exit,
		cancel:    cancel,
		reader:    reader,
		done:      done,
	}
}

type limitedLine struct {
	data    []byte
	bytes   int64
	tooLong bool
}

func readEntries(reader io.Reader, entries chan<- entry, oversized chan<- int64, done <-chan struct{}) {
	bufReader := bufio.NewReaderSize(reader, journalBufferSize)
	for {
		line, err := readLimitedLine(bufReader, journalLineLimit)
		if err != nil && !errors.Is(err, io.EOF) {
			if !isClosed(done) {
				slog.Warn("SSH journal stream stopped mid record", "error", err)
			}
			return
		}
		if line.tooLong {
			notifyOversized(oversized, line.bytes)
		} else if len(line.data) > 0 {
			if !emitEntry(line.data, entries, done) {
				return
			}
		}
		if errors.Is(err, io.EOF) {
			return
		}
	}
}

func readLimitedLine(reader *bufio.Reader, limit int) (limitedLine, error) {
	var buf []byte
	var totalBytes int64
	tooLong := false

	for {
		chunk, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			totalBytes += int64(len(chunk))
			if !tooLong && len(buf)+len(chunk) <= limit {
				buf = append(buf, chunk...)
			} else {
				tooLong = true
				buf = nil
			}
			continue
		}

		trimmed, droppedCR := trimLineEnding(chunk, err == nil, buf)
		totalBytes += int64(len(trimmed)) - int64(droppedCR)
		if droppedCR > 0 {
			buf = buf[:len(buf)-droppedCR]
		}
		wrappedErr := wrapReadError(err)
		if tooLong || len(buf)+len(trimmed) > limit {
			return limitedLine{bytes: totalBytes, tooLong: true}, wrappedErr
		}
		if len(buf) == 0 {
			return limitedLine{data: trimmed, bytes: totalBytes}, wrappedErr
		}
		return limitedLine{data: append(buf, trimmed...), bytes: totalBytes}, wrappedErr
	}
}

func wrapReadError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("read journal line: %w", err)
}

func trimLineEnding(chunk []byte, hasNewline bool, prev []byte) (trimmed []byte, droppedCR int) {
	if !hasNewline {
		return chunk, 0
	}
	line := bytes.TrimSuffix(chunk, []byte{'\n'})
	if len(line) > 0 && line[len(line)-1] == '\r' {
		return line[:len(line)-1], 0
	}
	if len(line) == 0 && len(prev) > 0 && prev[len(prev)-1] == '\r' {
		return line, 1
	}
	return line, 0
}

func emitEntry(line []byte, entries chan<- entry, done <-chan struct{}) bool {
	current, err := parseEntry(line)
	if err != nil {
		slog.Debug("skipping an unusable journal record", "error", err)
		return true
	}
	select {
	case entries <- current:
		return true
	case <-done:
		return false
	}
}

func notifyOversized(oversized chan<- int64, size int64) {
	if oversized == nil {
		return
	}
	select {
	case oversized <- size:
	default:
	}
}

func isClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
