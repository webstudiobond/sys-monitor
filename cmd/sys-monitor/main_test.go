package main

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
)

var recordedExit int

func recordExit(code int) {
	recordedExit = code
}

func captureMain(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()

	outReader, outWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	errReader, errWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}

	previousArgs, previousOut, previousErr := os.Args, os.Stdout, os.Stderr
	previousExit, previousLogger := osExit, slog.Default()
	t.Cleanup(func() {
		os.Args = previousArgs
		os.Stdout = previousOut
		os.Stderr = previousErr
		osExit = previousExit
		slog.SetDefault(previousLogger)
	})

	recordedExit = exitSuccess
	osExit = recordExit
	os.Args = append([]string{"sys-monitor"}, args...)
	os.Stdout = outWriter
	os.Stderr = errWriter
	main()

	if err := outWriter.Close(); err != nil {
		t.Fatalf("close stdout pipe: %v", err)
	}
	if err := errWriter.Close(); err != nil {
		t.Fatalf("close stderr pipe: %v", err)
	}
	outData, readErr := io.ReadAll(outReader)
	errData, errReadErr := io.ReadAll(errReader)
	closeErr := errors.Join(outReader.Close(), errReader.Close())
	if readErr != nil || errReadErr != nil || closeErr != nil {
		t.Fatalf("read command output: %v", errors.Join(readErr, errReadErr, closeErr))
	}
	return string(outData), string(errData), recordedExit
}

func TestMainReportsVersion(t *testing.T) {
	stdout, stderr, code := captureMain(t, "version")
	if code != exitSuccess || stderr != "" || stdout != "sys-monitor version "+AppVersion+"\n" {
		t.Fatalf("expected the version on stdout, got code %d, %q and %q", code, stdout, stderr)
	}
}

func TestMainPrintsUsageForHelp(t *testing.T) {
	stdout, stderr, code := captureMain(t, "--help")
	if code != exitSuccess || stderr != "" || !hasUsageOutput(stdout) {
		t.Fatalf("expected the usage on stdout, got code %d, %q and %q", code, stdout, stderr)
	}
}

func TestMainPrintsUsageWithoutArguments(t *testing.T) {
	stdout, stderr, code := captureMain(t)
	if code != exitSuccess || stderr != "" || !hasUsageOutput(stdout) {
		t.Fatalf("expected version and usage on stdout without arguments, got code %d, %q and %q", code, stdout, stderr)
	}
}

func TestMainExitsWithFailureOnUnknownSubcommand(t *testing.T) {
	stdout, stderr, code := captureMain(t, "dance")
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "Usage: sys-monitor") || !strings.HasSuffix(stderr, `error: unknown subcommand "dance"`+"\n") {
		t.Fatalf("expected exit code %d, the usage and the error on stderr, got code %d, %q and %q", exitFailure, code, stdout, stderr)
	}
}

func TestReportFailureStillExitsWhenStderrIsBroken(t *testing.T) {
	previousExit := osExit
	t.Cleanup(func() { osExit = previousExit })

	recordedExit = exitSuccess
	osExit = recordExit

	reportFailure(brokenWriter{}, errors.New("disk is full"))
	if recordedExit != exitFailure {
		t.Fatalf("expected exit code %d even when stderr is unusable, got %d", exitFailure, recordedExit)
	}
}
