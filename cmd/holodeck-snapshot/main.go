package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/oorrwullie/holodeck/snapshot"
)

func main() {
	if len(os.Args) != 3 && (len(os.Args) != 7 || os.Args[1] != "restore") {
		fmt.Fprintln(os.Stderr, "usage: holodeck-snapshot REPOSITORY FULL_COMMIT_ID | restore BUNDLE COMMIT TREE SHA256 NEW_DIRECTORY")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if len(os.Args) == 7 {
		f, err := os.Open(os.Args[2])
		if err == nil {
			err = snapshot.Restore(ctx, f, os.Args[3], os.Args[4], os.Args[5], os.Args[6])
			_ = f.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "checkpoint restore failed:", err)
			os.Exit(1)
		}
		return
	}
	b, err := snapshot.Capture(ctx, os.Args[1], os.Args[2])
	if err == nil {
		var data []byte
		data, err = b.Encode()
		if err == nil {
			_, err = os.Stdout.Write(data)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
