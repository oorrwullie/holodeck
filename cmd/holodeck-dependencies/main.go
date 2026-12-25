// Command holodeck-dependencies runs on a trusted preparation machine. It
// consumes only a reviewed local file proxy, never a network URL.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/oorrwullie/holodeck/dependency"
	"github.com/oorrwullie/holodeck/snapshot"
)

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: holodeck-dependencies build GO_BINARY CHECKPOINT LOCAL_PROXY DESTINATION | verify ARTIFACT CHECKPOINT")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	switch args[0] {
	case "build":
		if len(args) != 5 {
			return dependency.ErrInvalid
		}
		f, e := os.Open(args[2])
		if e != nil {
			return e
		}
		defer f.Close()
		b, _, e := snapshot.Decode(f)
		if e != nil {
			return e
		}
		_, digest, e := dependency.Build(ctx, args[1], args[3], args[4], b)
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"dependency_sha256": digest})
	case "verify":
		if len(args) != 3 {
			return dependency.ErrInvalid
		}
		f, e := os.Open(args[2])
		if e != nil {
			return e
		}
		defer f.Close()
		b, _, e := snapshot.Decode(f)
		if e != nil {
			return e
		}
		_, digest, e := dependency.VerifyFor(args[1], b)
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"dependency_sha256": digest})
	default:
		return dependency.ErrInvalid
	}
}
func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
