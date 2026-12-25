// Command holodeck is a small mTLS consumer and operator acceptance client.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/client"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func run(args []string, in io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("holodeck", flag.ContinueOnError)
	address := flags.String("address", "127.0.0.1:9443", "Holodeck host:port")
	serverName := flags.String("server-name", "", "TLS server name (defaults to address host)")
	cert := flags.String("cert", "", "client certificate PEM")
	key := flags.String("key", "", "client private key PEM")
	ca := flags.String("ca", "", "trusted server CA PEM")
	timeout := flags.Duration("timeout", 30*time.Second, "local RPC/wait budget (does not alter runtime limits)")
	stdin := flags.Bool("stdin", false, "read bounded input for submit or run-workspace")
	if err := flags.Parse(args); err != nil {
		return err
	}
	rest := flags.Args()
	if len(rest) == 0 || *cert == "" || *key == "" || *ca == "" || *timeout <= 0 {
		return errors.New("usage: holodeck [TLS flags] capabilities | open-workspace SESSION CAPABILITY | run-workspace SANDBOX GENERATION STEP ARGV... | submit JOB CAPABILITY ARGV... | get ID | wait ID | cancel ID | inspect SANDBOX | retire SANDBOX GENERATION KEY")
	}
	if *stdin && rest[0] != "submit" && rest[0] != "run-workspace" {
		return errors.New("-stdin only applies to submit or run-workspace")
	}
	pair, err := tls.LoadX509KeyPair(*cert, *key)
	if err != nil {
		return err
	}
	pem, err := os.ReadFile(*ca)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return errors.New("invalid server CA")
	}
	c, err := client.Dial(client.TLSConfig{Address: *address, ServerName: *serverName, Certificate: pair, Roots: roots})
	if err != nil {
		return err
	}
	defer c.Close()
	root, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(root, *timeout)
	defer cancel()
	api := c.API()
	var result proto.Message
	switch rest[0] {
	case "capabilities":
		if len(rest) != 1 {
			return client.ErrInvalid
		}
		result, err = api.GetCapabilities(ctx, &v1.GetCapabilitiesRequest{})
	case "open-workspace":
		if len(rest) != 3 {
			return client.ErrInvalid
		}
		result, err = c.OpenWorkspace(ctx, rest[1], rest[2])
	case "run-workspace":
		if len(rest) < 5 {
			return client.ErrInvalid
		}
		generation, e := strconv.ParseUint(rest[2], 10, 64)
		if e != nil || generation == 0 {
			return client.ErrInvalid
		}
		var data []byte
		if *stdin {
			data, err = io.ReadAll(io.LimitReader(in, client.MaxInputBytes+1))
			if err != nil {
				return err
			}
			if len(data) > client.MaxInputBytes {
				return client.ErrInvalid
			}
		}
		result, err = c.RunWorkspace(ctx, rest[1], generation, rest[3], rest[4:], data)
	case "submit":
		if len(rest) < 4 {
			return client.ErrInvalid
		}
		req := client.Request{JobID: rest[1], Capability: rest[2], Argv: rest[3:]}
		if *stdin {
			req.Stdin, err = io.ReadAll(io.LimitReader(in, client.MaxInputBytes+1))
			if err != nil {
				return err
			}
			if len(req.Stdin) > client.MaxInputBytes {
				return client.ErrInvalid
			}
		}
		sandbox, operation, e := c.Submit(ctx, req)
		if e != nil {
			if sandbox != nil {
				fmt.Fprintf(os.Stderr, "sandbox %s generation %d; retry identical job and input\n", sandbox.Id, sandbox.Generation)
			}
			return e
		}
		result = operation
	case "get", "wait", "cancel":
		if len(rest) != 2 {
			return client.ErrInvalid
		}
		switch rest[0] {
		case "get":
			result, err = api.GetOperation(ctx, &v1.GetOperationRequest{OperationId: rest[1]})
		case "wait":
			result, err = c.Wait(ctx, rest[1])
		case "cancel":
			result, err = api.CancelOperation(ctx, &v1.CancelOperationRequest{OperationId: rest[1]})
		}
	case "inspect":
		if len(rest) != 2 {
			return client.ErrInvalid
		}
		result, err = api.Inspect(ctx, &v1.InspectRequest{SandboxId: rest[1]})
	case "retire":
		if len(rest) != 4 {
			return client.ErrInvalid
		}
		generation, e := strconv.ParseUint(rest[2], 10, 64)
		if e != nil || generation == 0 {
			return client.ErrInvalid
		}
		result, err = api.Retire(ctx, &v1.RetireRequest{SandboxId: rest[1], Generation: generation, IdempotencyKey: rest[3]})
	default:
		return client.ErrInvalid
	}
	if err != nil {
		return err
	}
	data, err := protojson.MarshalOptions{UseProtoNames: true, Indent: "  "}.Marshal(result)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(data))
	return err
}
func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
