//go:build unix

package cmdexec

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

var (
	signalGroup    = syscall.Kill
	terminateGroup = killProcessGroup
)

func isolateProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return terminateGroup(cmd.Process) }
}

func killProcessGroup(process *os.Process) error {
	if process == nil || process.Pid <= 0 {
		return os.ErrProcessDone
	}

	err := signalGroup(-process.Pid, syscall.SIGKILL)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.ESRCH):
		return fmt.Errorf("kill process group %d: %w", process.Pid, os.ErrProcessDone)
	default:
		return fmt.Errorf("kill process group %d: %w", process.Pid, err)
	}
}
