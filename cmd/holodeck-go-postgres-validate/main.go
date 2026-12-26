// Command holodeck-go-postgres-validate is the fixed executable in an administrator-
// reviewed Go/PostgreSQL validation image. It must never be used as a host runner.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/oorrwullie/holodeck/internal/contained"
	"github.com/oorrwullie/holodeck/validation"
)

func main() {
	if len(os.Args) != 1 || !contained.Check() {
		fmt.Fprintln(os.Stderr, "validator requires the accepted Holodeck isolation profile")
		os.Exit(2)
	}
	r, err := validation.RunPostgres(context.Background(), os.Stdin, "/workspace")
	if err == nil && !r.Passed() {
		err = errors.New("one or more validation checks failed")
	}
	if r.Version != 0 {
		if e := json.NewEncoder(os.Stdout).Encode(r); e != nil {
			os.Exit(2)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
