package cmdexec

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOSRunnerExecutesAllowlistedCommand(t *testing.T) {
	registerProbe(t, probeEcho, "echo")

	runner := OSRunner{}
	ctx := context.Background()

	var stdout bytes.Buffer
	spec := &Spec{Name: probeEcho, Args: []string{"captured output"}, Stdout: &stdout}
	if err := runner.Run(ctx, spec); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out := strings.TrimSpace(stdout.String()); out != "captured output" {
		t.Fatalf("expected Run to capture stdout, got %q", out)
	}

	out, err := runner.Output(ctx, &Spec{Name: probeEcho, Args: []string{"returned output"}})
	if err != nil || strings.TrimSpace(string(out)) != "returned output" {
		t.Fatalf("expected Output to return stdout, got %q, %v", out, err)
	}
}

func TestOSRunnerPassesEnvironmentDirAndStdin(t *testing.T) {
	registerProbe(t, probeShell, "sh")

	runner := OSRunner{}
	ctx := context.Background()
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker.txt")
	if err := os.WriteFile(marker, []byte("marker body"), 0o600); err != nil {
		t.Fatalf("write marker: %v", err)
	}

	cases := []struct {
		spec *Spec
		name string
		want string
	}{
		{
			name: "working directory",
			spec: &Spec{Name: probeShell, Args: []string{"-c", "cat marker.txt"}, Dir: dir},
			want: "marker body",
		},
		{
			name: "extra environment",
			spec: &Spec{Name: probeShell, Args: []string{"-c", `printf '%s' "$SYS_MONITOR_PROBE"`}, Env: []string{"SYS_MONITOR_PROBE=env value"}},
			want: "env value",
		},
		{
			name: "standard input",
			spec: &Spec{Name: probeShell, Args: []string{"-c", "cat"}, Stdin: strings.NewReader("piped body")},
			want: "piped body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runner.Output(ctx, tc.spec)
			if err != nil || string(out) != tc.want {
				t.Fatalf("expected %q, got %q, %v", tc.want, out, err)
			}
		})
	}
}

func TestBuildCommand(t *testing.T) {
	t.Parallel()

	spec := &Spec{
		Name:   BinSystemctl,
		Args:   []string{"list-units", "--state=failed"},
		Dir:    "/etc",
		Stdin:  strings.NewReader(""),
		Stdout: io.Discard,
		Stderr: io.Discard,
		Env:    []string{"SYS_MONITOR_PROBE=1"},
	}

	cmd, err := buildCommand(context.Background(), spec)
	if err != nil {
		t.Fatalf("build command: %v", err)
	}
	if !slices.Equal(cmd.Args, []string{systemctlPath, "list-units", "--state=failed"}) {
		t.Fatalf("unexpected argv: %q", cmd.Args)
	}
	if cmd.Dir != spec.Dir {
		t.Fatalf("expected working directory %q, got %q", spec.Dir, cmd.Dir)
	}
	if cmd.Stdin != spec.Stdin || cmd.Stdout != spec.Stdout {
		t.Fatalf("expected streams to be forwarded, got stdin %T, stdout %T", cmd.Stdin, cmd.Stdout)
	}
	if !slices.Contains(cmd.Env, "SYS_MONITOR_PROBE=1") || len(cmd.Env) <= len(os.Environ()) {
		t.Fatalf("expected the environment to extend the parent one, got %q", cmd.Env)
	}

	plain, err := buildCommand(context.Background(), &Spec{Name: BinJournalctl})
	if err != nil {
		t.Fatalf("build command without extra environment: %v", err)
	}
	if plain.Env != nil {
		t.Fatalf("expected the parent environment to be inherited, got %q", plain.Env)
	}
}

func TestBuildCommandRejectsUnknownExecutable(t *testing.T) {
	t.Parallel()

	_, err := buildCommand(context.Background(), &Spec{Name: "sh", Args: []string{"-c", "id"}})
	if err == nil || !strings.Contains(err.Error(), "not in allowlist") {
		t.Fatalf("expected allowlist rejection, got %v", err)
	}
}

func TestOSRunnerRejectsInvalidSpecs(t *testing.T) {
	t.Parallel()

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	runner := OSRunner{}

	cases := []struct {
		ctx         context.Context
		spec        *Spec
		name        string
		errContains string
	}{
		{
			ctx:         context.Background(),
			name:        "nil spec",
			errContains: "must not be empty",
		},
		{
			ctx:         context.Background(),
			spec:        &Spec{Name: "  "},
			name:        "blank command name",
			errContains: "must not be empty",
		},
		{
			ctx:         context.Background(),
			spec:        &Spec{Name: "sh", Args: []string{"-c", "id"}},
			name:        "unlisted executable",
			errContains: "not in allowlist",
		},
		{
			ctx:         canceledCtx,
			spec:        &Spec{Name: BinSystemctl},
			name:        "canceled context",
			errContains: "context canceled",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := runner.Run(tc.ctx, tc.spec); err == nil || !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("expected Run error containing %q, got %v", tc.errContains, err)
			}
			if _, err := runner.Output(tc.ctx, tc.spec); err == nil || !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("expected Output error containing %q, got %v", tc.errContains, err)
			}
		})
	}
}

func TestOSRunnerReportsCommandFailures(t *testing.T) {
	registerProbe(t, probeFalse, "false")
	registerProbe(t, probeShell, "sh")

	runner := OSRunner{}
	ctx := context.Background()

	failing := &Spec{Name: probeFalse}
	for _, call := range []func() error{
		func() error { return runner.Run(ctx, failing) },
		func() error { _, err := runner.Output(ctx, failing); return err },
	} {
		err := call()
		if err == nil || !strings.Contains(err.Error(), probeFalse) || !strings.Contains(err.Error(), "exit status") {
			t.Fatalf("expected failure naming %q with exit status, got %v", probeFalse, err)
		}
	}

	_, err := runner.Output(ctx, &Spec{Name: probeShell, Args: []string{"-c", "echo stderr detail >&2; exit 3"}})
	if err == nil || !strings.Contains(err.Error(), "stderr detail") {
		t.Fatalf("expected captured stderr in error, got %v", err)
	}

	var stderr bytes.Buffer
	_, err = runner.Output(ctx, &Spec{
		Name:   probeShell,
		Args:   []string{"-c", `printf '%s' "$SYS_MONITOR_TEXT" >&2; exit 3`},
		Stderr: &stderr,
		Env:    []string{"SYS_MONITOR_TEXT=routed detail"},
	})
	if err == nil || strings.Contains(err.Error(), "routed detail") || !strings.Contains(stderr.String(), "routed detail") {
		t.Fatalf("expected stderr in the custom writer only, got error %v, stderr %q", err, stderr.String())
	}
}

func TestLimitedBufferCapsWrites(t *testing.T) {
	t.Parallel()

	buf := &limitedBuffer{limit: 5}
	if n, err := buf.Write([]byte("abc")); err != nil || n != 3 || buf.truncated {
		t.Fatalf("unexpected write under limit: n=%d err=%v truncated=%v", n, err, buf.truncated)
	}
	if n, err := buf.Write([]byte("de")); err != nil || n != 2 || buf.truncated {
		t.Fatalf("unexpected exact-limit write: n=%d err=%v truncated=%v", n, err, buf.truncated)
	}
	if n, err := buf.Write([]byte("fg")); err != nil || n != 2 || !buf.truncated {
		t.Fatalf("expected overflow write to mark truncated, got n=%d err=%v truncated=%v", n, err, buf.truncated)
	}
	if got := buf.text(); got != "abcde ...(truncated)" {
		t.Fatalf("unexpected limited buffer text %q", got)
	}
}

func TestLimitedBufferText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		write string
		want  string
		limit int
	}{
		{name: "complete output", write: "  all of it \n", want: "all of it", limit: 16},
		{name: "truncated output", write: "abcdef", want: "abcde ...(truncated)", limit: 5},
		{name: "truncated whitespace", write: " \n content", want: "...(truncated)", limit: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			buf := &limitedBuffer{limit: tc.limit}
			if _, err := buf.Write([]byte(tc.write)); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := buf.text(); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestOSRunnerBoundsStdoutAndStderr(t *testing.T) {
	registerProbe(t, probeShell, "sh")

	runner := OSRunner{}
	ctx := context.Background()

	_, err := runner.Output(ctx, &Spec{Name: probeShell, Args: []string{"-c", "dd if=/dev/zero bs=1024 count=1025 2>/dev/null"}})
	if err == nil || !strings.Contains(err.Error(), "output exceeds") {
		t.Fatalf("expected oversized stdout rejection, got %v", err)
	}

	_, err = runner.Output(ctx, &Spec{Name: probeShell, Args: []string{"-c", `dd if=/dev/zero bs=1024 count=70 2>/dev/null | tr '\0' 'e' >&2; exit 1`}})
	if err == nil || !strings.Contains(err.Error(), "...(truncated)") {
		t.Fatalf("expected truncated stderr marker, got %v", err)
	}
}
