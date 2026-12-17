package main

import (
	"context"
	"fmt"
	"io"
	"slices"
)

const (
	exitSuccess = 0
	exitFailure = 1
)

var helpFlags = []string{"-h", "--help", "help"}

func run(ctx context.Context, args []string, out, errOut io.Writer, env *environment) error {
	if len(args) == 0 {
		printUsage(out)
		return nil
	}

	switch args[0] {
	case "-d", "--daemon":
		return runDaemonCmd(ctx, args[1:], out, env)
	case "-h", "--help", "help":
		printUsage(out)
		return nil
	case "version", "-v", "--version":
		return runVersionCmd(args[1:], out)
	case "config":
		return runConfigCmd(ctx, args[1:], out, errOut, env)
	case "test-notify":
		return runTestNotifyCmd(ctx, args[1:], out, env)
	case "healthcheck":
		return runHealthcheckCmd(ctx, args[1:], out, env)
	default:
		printUsage(errOut)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func runDaemonCmd(ctx context.Context, args []string, out io.Writer, env *environment) error {
	help, err := parseArguments("daemon", args, out)
	if err != nil || help {
		return err
	}
	return runDaemon(ctx, env)
}

func runVersionCmd(args []string, out io.Writer) error {
	help, err := parseArguments("version", args, out)
	if err != nil || help {
		return err
	}
	writeFormatted(out, "sys-monitor version %s\n", AppVersion)
	return nil
}

func parseArguments(command string, args []string, out io.Writer) (help bool, err error) {
	if len(args) == 0 {
		return false, nil
	}
	if len(args) == 1 && slices.Contains(helpFlags, args[0]) {
		printUsage(out)
		return true, nil
	}
	return false, fmt.Errorf("%s does not accept arguments: %v", command, args)
}

func writeFormatted(w io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return
	}
}

func printUsage(w io.Writer) {
	writeFormatted(w, `sys-monitor version %s

Usage: sys-monitor <command | flag>

Flags:
  -d, --daemon      Run the monitoring daemon in the foreground
  -h, --help        Show this message
  -v, --version     Print the version

Commands:
  config validate   Check /etc/sys-monitor/config.json and print its summary
  test-notify       Send the high load report to every configured channel
  healthcheck       Alert when the daemon has stopped reporting its heartbeat
  version           Print the version
  help              Show this message
`, AppVersion)
}
