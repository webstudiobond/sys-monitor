package journal

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

type limitedLine struct {
	data    []byte
	bytes   int64
	tooLong bool
}

func readEntries(reader io.Reader, entries chan<- Entry, oversized chan<- int64, done <-chan struct{}) {
	bufReader := bufio.NewReaderSize(reader, bufferSize)
	for {
		line, err := readLimitedLine(bufReader, LineLimit)
		if err != nil && !errors.Is(err, io.EOF) {
			if !isClosed(done) {
				slog.Warn("journal stream stopped mid record", "error", err)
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

func emitEntry(line []byte, entries chan<- Entry, done <-chan struct{}) bool {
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
