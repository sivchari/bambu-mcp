// Command bambu-mcp is an MCP server for Bambu Lab printers.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/sivchari/bambu-mcp/internal/cli"
	"github.com/sivchari/bambu-mcp/internal/server"
	"github.com/sivchari/bambu-mcp/internal/studio"
)

// version replaces the version of the build information:
// go build -ldflags "-X main.version=v1.2.3".
var version string

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// After the first signal the default returns, so a second one ends the process.
	context.AfterFunc(ctx, stop)

	info, ok := debug.ReadBuildInfo()

	return cli.Run(ctx, cli.Params{
		Args:     os.Args[1:],
		Stdin:    os.Stdin,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Getenv:   os.Getenv,
		Terminal: cli.NewTerminal(os.Stdin),
		Version:  cli.Version(version, info, ok),
		Serve:    serve,
	})
}

func serve(ctx context.Context, o server.Options) error {
	// Without a cache folder the server reads Bambu Studio's copies only.
	errorDir, err := studio.DefaultErrorDir()
	if err != nil {
		o.Logger.Debug("no folder for downloaded error data", "error", err)
	}

	o.ErrorDir = errorDir

	if err := server.Run(ctx, o); err != nil {
		return fmt.Errorf("run the server: %w", err)
	}

	return nil
}
