// Package cmdexec provides a testable abstraction over allowlisted external process execution with context propagation.
package cmdexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

const (
	maxOutputBytes = 1 << 20
	maxStderrBytes = 64 * 1024
)

// Spec describes an external command invocation together with its optional streams, environment, and arguments.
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

// OSRunner executes allowlisted commands against the host operating system using os/exec.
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
		return nil, fmt.Errorf("command %s %s output exceeds %d bytes", spec.Name, strings.Join(spec.Args, " "), maxOutputBytes)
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
		detail := ""
		if stderr != nil {
			detail = stderr.text()
		}
		return commandError(spec, detail, runErr)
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
	trimmed := strings.TrimSpace(b.buf.String())
	if !b.truncated {
		return trimmed
	}
	if trimmed == "" {
		return "...(truncated)"
	}
	return trimmed + " ...(truncated)"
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
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	return cmd, nil
}

func commandError(spec *Spec, stderr string, runErr error) error {
	message := strings.TrimSpace(stderr)
	if message == "" {
		return fmt.Errorf("command %s %s failed: %w", spec.Name, strings.Join(spec.Args, " "), runErr)
	}
	return fmt.Errorf("command %s %s failed: %w: %s", spec.Name, strings.Join(spec.Args, " "), runErr, message)
}
