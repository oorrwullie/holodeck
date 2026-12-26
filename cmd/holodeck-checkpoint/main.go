// Command holodeck-checkpoint verifies saved, authenticated Holodeck operation
// evidence offline. It neither runs source code nor contacts any host.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/checkpoint"
	"github.com/oorrwullie/holodeck/snapshot"
	"google.golang.org/protobuf/encoding/protojson"
)

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("input exceeds limit")
	}
	return data, nil
}
func readOperation(path string) (*v1.Operation, error) {
	b, err := readBounded(path, 1<<20)
	if err != nil {
		return nil, err
	}
	var o v1.Operation
	if err = protojson.Unmarshal(b, &o); err != nil {
		return nil, err
	}
	return &o, nil
}
func run(args []string, out io.Writer) (int, error) {
	profile := ""
	if len(args) == 9 && args[0] == "-profile" {
		profile, args = args[1], args[2:]
	}
	if len(args) != 7 {
		return 2, errors.New("usage: holodeck-checkpoint [-profile PROFILE] BUNDLE COMMIT TREE 'go version ...' DEPENDENCY_SHA256 ACCEPTED_TICKET_JSON TERMINAL_RESULT_JSON")
	}
	b, err := readBounded(args[0], snapshot.MaxEncoded)
	if err != nil {
		return 2, err
	}
	expected, err := checkpoint.InspectBundleForProfile(b, args[1], args[2], args[3], args[4], profile)
	if err != nil {
		return 2, err
	}
	accepted, err := readOperation(args[5])
	if err != nil {
		return 2, err
	}
	ticket, err := checkpoint.Bind(accepted)
	if err != nil {
		return 2, err
	}
	terminal, err := readOperation(args[6])
	if err != nil {
		return 2, err
	}
	evidence, err := checkpoint.Verify(expected, ticket, terminal)
	if err != nil {
		return 2, err
	}
	if err = json.NewEncoder(out).Encode(evidence); err != nil {
		return 2, err
	}
	if !evidence.Passed {
		return 1, nil
	}
	return 0, nil
}
func main() {
	code, err := run(os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if code != 0 {
		os.Exit(code)
	}
}
