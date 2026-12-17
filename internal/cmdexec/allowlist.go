package cmdexec

import (
	"context"
	"os/exec"
)

// Allowlisted external executable names permitted for host command execution.
const (
	BinJournalctl = "journalctl"
	BinSystemctl  = "systemctl"
)

const (
	journalctlPath = "/usr/bin/journalctl"
	systemctlPath  = "/usr/bin/systemctl"
)

var allowedCommands = map[string]func(context.Context) *exec.Cmd{
	BinJournalctl: cmdJournalctl,
	BinSystemctl:  cmdSystemctl,
}

func cmdJournalctl(ctx context.Context) *exec.Cmd { return exec.CommandContext(ctx, journalctlPath) }
func cmdSystemctl(ctx context.Context) *exec.Cmd  { return exec.CommandContext(ctx, systemctlPath) }
