package cmdexec

import (
	"context"
	"os/exec"
	"testing"
)

const (
	probeEcho  = "sys-monitor-probe-echo"
	probeFalse = "sys-monitor-probe-false"
	probeShell = "sys-monitor-probe-sh"
)

func registerProbe(t *testing.T, name, path string) {
	t.Helper()

	allowedCommands[name] = func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, path)
	}
	t.Cleanup(func() { delete(allowedCommands, name) })
}
