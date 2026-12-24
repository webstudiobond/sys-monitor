// Package cmdexec provides a testable abstraction over allowlisted external process execution with context propagation.
package cmdexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	maxOutputBytes       = 1 << 20
	maxStderrBytes       = 2048
	maxCommandErrorBytes = 512
	truncatedSuffix      = " ...(truncated)"
)

var (
	baseEnvironment = []string{
		"PATH=/usr/bin:/bin",
		"LANG=C.UTF-8",
		"SYSTEMD_COLORS=0",
	}
	waitDelay = 5 * time.Second
)

// Spec describes an external command invocation together with its optional streams, arguments, and the
// environment entries layered over a fixed base environment, so that the calling process environment is
// never inherited.
type Spec struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Name   string
	Dir    string
	Args   []string
	Env    []string
}

// Runner executes external commands so higher-level packages stay decoupled from os/exec in unit tests.
type Runner interface {
	Run(ctx context.Context, spec *Spec) error
	Output(ctx context.Context, spec *Spec) ([]byte, error)
}

// OSRunner executes allowlisted commands against the host operating system. A command receives the fixed
// base environment instead of the daemon's one, and when its context ends the whole process group of the
// command is killed, so that no descendant outlives the call or keeps its pipes open.
type OSRunner struct{}

// Run executes the command described by spec and includes captured stderr when no custom Stderr writer is provided.
func (OSRunner) Run(ctx context.Context, spec *Spec) error {
	return execute(ctx, spec, nil)
}

// Output executes the command described by spec and returns its standard output bytes.
func (OSRunner) Output(ctx context.Context, spec *Spec) ([]byte, error) {
	stdout := &limitedBuffer{limit: maxOutputBytes}
	if err := execute(ctx, spec, stdout); err != nil {
		return nil, err
	}
	if stdout.truncated {
		return nil, fmt.Errorf("command %s output exceeds %d bytes", commandText(spec), maxOutputBytes)
	}
	return stdout.buf.Bytes(), nil
}

func execute(ctx context.Context, spec *Spec, overrideStdout io.Writer) error {
	if err := validateSpec(ctx, spec); err != nil {
		return err
	}

	cmd, err := buildCommand(ctx, spec)
	if err != nil {
		return err
	}
	if overrideStdout != nil {
		cmd.Stdout = overrideStdout
	}

	var stderr *limitedBuffer
	if spec.Stderr != nil {
		cmd.Stderr = spec.Stderr
	} else {
		stderr = &limitedBuffer{limit: maxStderrBytes}
		cmd.Stderr = stderr
	}

	if runErr := cmd.Run(); runErr != nil {
		return commandError(ctx, spec, stderr, runErr)
	}
	return nil
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		n := min(len(p), remaining)
		b.buf.Write(p[:n])
		if n < len(p) {
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) text() string {
	return clippedText(strings.TrimSpace(b.buf.String()), b.truncated, b.limit)
}

func clippedText(text string, dropped bool, limit int) string {
	escaped := printable.Text(text)
	if dropped || len(escaped) > limit {
		clipped := printable.Clip(escaped, limit)
		if clipped == "" {
			return strings.TrimSpace(truncatedSuffix)
		}
		return clipped + truncatedSuffix
	}
	return escaped
}

func validateSpec(ctx context.Context, spec *Spec) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context canceled before executing command: %w", err)
	}
	if spec == nil || strings.TrimSpace(spec.Name) == "" {
		return errors.New("command name must not be empty")
	}
	return nil
}

func buildCommand(ctx context.Context, spec *Spec) (*exec.Cmd, error) {
	builder, allowed := allowedCommands[spec.Name]
	if !allowed {
		return nil, fmt.Errorf("executable %q is not in allowlist", spec.Name)
	}

	cmd := builder(ctx)
	cmd.Args = append(cmd.Args, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Env = childEnvironment(spec.Env)
	cmd.WaitDelay = waitDelay
	isolateProcessGroup(cmd)
	return cmd, nil
}

func childEnvironment(extra []string) []string {
	return slices.Concat(baseEnvironment, extra)
}

func commandText(spec *Spec) string {
	return clippedText(strings.Join(slices.Concat([]string{spec.Name}, spec.Args), " "), false, maxCommandErrorBytes)
}

func commandError(ctx context.Context, spec *Spec, stderr *limitedBuffer, runErr error) error {
	detail := ""
	if stderr != nil {
		detail = stderr.text()
	}
	if detail != "" {
		detail = ": " + detail
	}
	err := fmt.Errorf("command %s failed: %w%s", commandText(spec), runErr, detail)
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		err = fmt.Errorf("%w: %w", err, ctxErr)
	}
	return err
}
