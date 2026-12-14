package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/fabriziosalmi/fab-cli/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	// After the first signal restore the default handling, so a second Ctrl-C always ends fab.
	context.AfterFunc(ctx, stop)
	code := cli.RunContext(ctx, os.Args[1:], cli.IO{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	stop()
	os.Exit(code)
}
