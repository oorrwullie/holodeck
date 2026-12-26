// Command holodeck-workspace is installed in an administrator-reviewed image.
// It intentionally accepts no host path, runtime settings or network endpoint.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/oorrwullie/holodeck/internal/workspacefile"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Do not print absolute paths or input data in diagnostics.
	if e := workspacefile.Run(ctx, "/workspace", os.Args[1:], os.Stdin, os.Stdout); e != nil {
		fmt.Fprintln(os.Stderr, "workspace operation failed")
		os.Exit(1)
	}
}
