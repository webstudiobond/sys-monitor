package cmdexec

import (
	"context"
	"os/exec"
	"testing"
)

func TestAllowedCommands(t *testing.T) {
	t.Parallel()

	cases := []struct {
		builder  func(context.Context) *exec.Cmd
		name     string
		wantPath string
	}{
		{name: BinJournalctl, builder: cmdJournalctl, wantPath: journalctlPath},
		{name: BinSystemctl, builder: cmdSystemctl, wantPath: systemctlPath},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			registered, exists := allowedCommands[tc.name]
			if !exists {
				t.Fatalf("command %q not found in allowedCommands map", tc.name)
			}

			ctx := context.Background()
			for _, cmd := range []*exec.Cmd{registered(ctx), tc.builder(ctx)} {
				if cmd == nil || len(cmd.Args) == 0 || cmd.Path != tc.wantPath || cmd.Args[0] != tc.wantPath {
					t.Fatalf("expected pinned executable %q, got path=%q args=%v", tc.wantPath, cmd.Path, cmd.Args)
				}
			}
		})
	}
}

func TestAllowedCommandsIgnorePath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	cases := []struct {
		name     string
		wantPath string
	}{
		{name: BinJournalctl, wantPath: journalctlPath},
		{name: BinSystemctl, wantPath: systemctlPath},
	}

	for _, tc := range cases {
		cmd, err := buildCommand(t.Context(), &Spec{Name: tc.name})
		if err != nil {
			t.Fatalf("buildCommand(%s): %v", tc.name, err)
		}
		if cmd.Path != tc.wantPath || cmd.Err != nil {
			t.Fatalf("expected pinned path %q ignoring PATH, got path=%q err=%v", tc.wantPath, cmd.Path, cmd.Err)
		}
	}
}

func TestAllowlistRejectsShellsAndFileTools(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"sh", "bash", "tar", "curl", "sudo", "last"} {
		if _, exists := allowedCommands[name]; exists {
			t.Errorf("command %q must stay outside the allowlist", name)
		}
	}
}
