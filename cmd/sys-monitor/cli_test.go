package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestRunPrintsUsageForHelpFlags(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"help", "-h", "--help"} {
		var out, errOut bytes.Buffer
		if err := run(t.Context(), []string{flag}, &out, &errOut, newTestRig(t, testConfig()).env); err != nil {
			t.Fatalf("%s: unexpected error: %v", flag, err)
		}
		if !hasUsageOutput(out.String()) || errOut.Len() != 0 {
			t.Fatalf("%s: expected version and usage on stdout, got %q and %q", flag, out.String(), errOut.String())
		}
	}
}

func hasUsageOutput(text string) bool {
	return strings.HasPrefix(text, "sys-monitor version "+AppVersion+"\n") &&
		strings.Contains(text, "Usage: sys-monitor <command | flag>")
}

func TestRunPrintsVersion(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"version", "-v", "--version"} {
		var out bytes.Buffer
		if err := run(t.Context(), []string{flag}, &out, io.Discard, newTestRig(t, testConfig()).env); err != nil {
			t.Fatalf("%s: unexpected error: %v", flag, err)
		}
		if want := "sys-monitor version " + AppVersion + "\n"; out.String() != want {
			t.Fatalf("%s: expected %q, got %q", flag, want, out.String())
		}
	}
}

func TestRunRejectsUnknownSubcommand(t *testing.T) {
	t.Parallel()

	var out, errOut bytes.Buffer
	err := run(t.Context(), []string{"dance"}, &out, &errOut, newTestRig(t, testConfig()).env)
	if err == nil || !strings.Contains(err.Error(), `unknown subcommand "dance"`) {
		t.Fatalf("expected the unknown subcommand to surface, got %v", err)
	}
	if !strings.Contains(errOut.String(), "Usage: sys-monitor") || out.Len() != 0 {
		t.Fatalf("expected the usage on stderr, got %q and %q", errOut.String(), out.String())
	}
}

func assertRunResult(t *testing.T, args []string, rig *testRig, wantOut, wantErr string, wantUsage bool) {
	t.Helper()

	var out, errOut bytes.Buffer
	err := run(t.Context(), args, &out, &errOut, rig.env)
	switch {
	case wantErr != "":
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("expected error containing %q, got %v", wantErr, err)
		}
		if out.Len() != 0 {
			t.Fatalf("expected empty stdout on error, got %q", out.String())
		}
		if wantUsage && !strings.Contains(errOut.String(), "Usage: sys-monitor") {
			t.Fatalf("expected usage on stderr, got %q", errOut.String())
		}
	case err != nil:
		t.Fatalf("unexpected error: %v", err)
	case wantUsage:
		if !hasUsageOutput(out.String()) || errOut.Len() != 0 {
			t.Fatalf("expected usage on stdout, got %q and %q", out.String(), errOut.String())
		}
	default:
		if !strings.HasPrefix(out.String(), wantOut) || errOut.Len() != 0 {
			t.Fatalf("expected stdout prefix %q, got %q and %q", wantOut, out.String(), errOut.String())
		}
	}
}

func TestRunConfigSubcommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		wantOut   string
		wantErr   string
		args      []string
		wantUsage bool
	}{
		{name: "without subcommand", wantErr: "config requires a subcommand: validate", wantUsage: true},
		{name: "short help", args: []string{"-h"}, wantUsage: true},
		{name: "help with unexpected arg", args: []string{"-h", "surplus"}, wantErr: "config does not accept arguments: [-h surplus]"},
		{name: "unknown subcommand", args: []string{"unknown"}, wantErr: `unknown config subcommand "unknown"`, wantUsage: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rig := newTestRig(t, testConfig())
			fullArgs := append([]string{"config"}, tc.args...)
			assertRunResult(t, fullArgs, rig, tc.wantOut, tc.wantErr, tc.wantUsage)
			rig.sender.expectSilence(t)
		})
	}
}

func TestRunConfigValidateSubcommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		wantOut   string
		wantErr   string
		args      []string
		wantUsage bool
	}{
		{name: "validates configuration", wantOut: "configuration is valid\n"},
		{name: "prints help", args: []string{"-h"}, wantUsage: true},
		{name: "rejects unexpected argument", args: []string{"bogus"}, wantErr: "config validate does not accept arguments: [bogus]"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rig := newTestRig(t, testConfig())
			fullArgs := append([]string{"config", "validate"}, tc.args...)
			assertRunResult(t, fullArgs, rig, tc.wantOut, tc.wantErr, tc.wantUsage)
			rig.sender.expectSilence(t)
		})
	}
}

func TestRunRoutesOtherSubcommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		wantOut    string
		wantErr    string
		args       []string
		wantUsage  bool
		seedFresh  bool
		expectSend bool
	}{
		{name: "version short help", args: []string{"-v", "-h"}, wantUsage: true},
		{name: "version rejects unexpected arg", args: []string{"--version", "bogus"}, wantErr: "version does not accept arguments: [bogus]"},
		{name: "daemon short help", args: []string{"-d", "-h"}, wantUsage: true},
		{name: "daemon rejects unexpected arg", args: []string{"-d", "unexpected-arg"}, wantErr: "daemon does not accept arguments: [unexpected-arg]"},
		{name: "dispatches notify probe", args: []string{"test-notify"}, wantOut: "test notification delivered to recording\n", expectSend: true},
		{name: "dispatches heartbeat check", args: []string{"healthcheck"}, wantOut: "daemon heartbeat is fresh, saved at ", seedFresh: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rig := newTestRig(t, testConfig())
			if tc.seedFresh {
				rig.seedState(t, rig.env.now())
			}
			assertRunResult(t, tc.args, rig, tc.wantOut, tc.wantErr, tc.wantUsage)
			if tc.expectSend {
				rig.sender.await(t)
			} else {
				rig.sender.expectSilence(t)
			}
		})
	}
}

func TestParseArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wantErr string
		args    []string
		help    bool
	}{
		{name: "no arguments"},
		{name: "short help", args: []string{"-h"}, help: true},
		{name: "help word", args: []string{"help"}, help: true},
		{name: "help with extra argument", args: []string{"-h", "unexpected"}, wantErr: "config validate does not accept arguments: [-h unexpected]"},
		{name: "unexpected argument", args: []string{"extra"}, wantErr: "config validate does not accept arguments: [extra]"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer
			help, err := parseArguments("config validate", tc.args, &out)
			switch {
			case tc.wantErr != "":
				if help || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v, %v", tc.wantErr, help, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case help != tc.help || help != hasUsageOutput(out.String()):
				t.Fatalf("expected help %v, got %v and %q", tc.help, help, out.String())
			}
		})
	}
}

func TestWriteFormattedIgnoresWriteFailure(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	writeFormatted(io.MultiWriter(&out, brokenWriter{}), "channels: %d\n", 2)

	if want := "channels: 2\n"; out.String() != want {
		t.Fatalf("expected the formatted text despite the write failure, got %q", out.String())
	}
}
