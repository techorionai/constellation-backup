// Command constellation-backup backs up and restores the PostgreSQL databases
// of the Constellation services.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/techorionai/constellation-backup/internal/handlers/cli"
	"github.com/techorionai/constellation-backup/internal/services"
)

// version is set at build time with -ldflags.
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		Version:     version,
		Build:       services.Builder(version),
		DumpVersion: services.DumpVersion,
		Keygen:      services.Keygen,
		AdminAddr:   services.AdminAddr,
	})
	stop()
	os.Exit(code)
}
