// Command sys-monitor reports high load and successful SSH logins of a host to the configured channels.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

// AppVersion stores the binary version injected from the release tag via -ldflags.
var AppVersion = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, hostEnvironment(cmdexec.OSRunner{}))
	stop()
	if err != nil {
		reportFailure(os.Stderr, err)
	}
}

func reportFailure(errOut io.Writer, err error) {
	if _, wErr := fmt.Fprintf(errOut, "error: %v\n", err); wErr != nil {
		osExit(exitFailure)
		return
	}
	osExit(exitFailure)
}

var osExit = os.Exit
