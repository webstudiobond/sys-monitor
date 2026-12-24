//go:build !unix

package cmdexec

import (
	"os/exec"
	"testing"
)

func TestIsolateProcessGroupKeepsDefaultCancellation(t *testing.T) {
	t.Parallel()

	cmd := exec.CommandContext(t.Context(), "example-command")
	isolateProcessGroup(cmd)
	if cmd.Cancel == nil || cmd.SysProcAttr != nil {
		t.Fatalf("expected the default cancel function without process attributes, got cancel %T, attributes %v", cmd.Cancel, cmd.SysProcAttr)
	}
}
