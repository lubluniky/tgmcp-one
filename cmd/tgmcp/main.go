// Command tgmcp is a self-hosted Telegram MCP server.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/lubluniky/tgmcp-one/internal/cli"
	"github.com/lubluniky/tgmcp-one/internal/daemon"
)

func main() {
	// A relay of a background start: it starts the next process and ends.
	if code, relayed := daemon.Relay(); relayed {
		os.Exit(code)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal, which asks for a graceful stop, give the signals
	// their default effect back: a second Ctrl-C ends the process at once.
	go func() {
		<-ctx.Done()
		stop()
	}()
	code := cli.Execute(ctx, os.Args[1:])
	stop()
	// For a daemon started in the background that ends before it is ready.
	daemon.ReportExit(code)
	os.Exit(code)
}
