// holodeck-postgres manages only the synthetic, workspace-local test database.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/oorrwullie/holodeck/internal/contained"
	"github.com/oorrwullie/holodeck/internal/postgresfixture"
)

func main() {
	if !contained.Check() {
		fmt.Fprintln(os.Stderr, "postgres fixture requires the accepted Holodeck isolation profile")
		os.Exit(2)
	}
	if err := postgresfixture.Run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
