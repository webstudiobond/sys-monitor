package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

func journalLine(t *testing.T, cursor string, at time.Time, message string) string {
	t.Helper()

	raw, err := json.Marshal(record{Cursor: cursor, Realtime: strconv.FormatInt(at.UnixMicro(), 10), Message: json.RawMessage(strconv.Quote(message))})
	if err != nil {
		t.Fatalf("encode journal record: %v", err)
	}
	return string(raw)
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

type failingCloseReader struct {
	*io.PipeReader
	calls *atomic.Int32
	err   error
}

func (r *failingCloseReader) Close() error {
	r.calls.Add(1)
	return errors.Join(r.PipeReader.Close(), r.err)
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
