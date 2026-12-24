//go:build !unix

package cmdexec

import "os/exec"

func isolateProcessGroup(*exec.Cmd) {}
