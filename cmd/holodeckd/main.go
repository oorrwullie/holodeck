package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/rpcserver"
	"github.com/oorrwullie/holodeck/internal/runtime"
	"github.com/oorrwullie/holodeck/internal/runtime/docker"
)

const maxConfigBytes = 1 << 20

func loadPolicy(path string) (*policy.Policy, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigBytes {
		return nil, errors.New("policy file too large")
	}
	return parsePolicy(data)
}

// rejectDuplicateKeys prevents Go's case-insensitive struct decoding from
// silently using the last of multiple policy values.
func rejectDuplicateKeys(d *json.Decoder, depth int) error {
	if depth > 32 {
		return errors.New("policy nesting too deep")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return errors.New("invalid policy key")
			}
			normalized := strings.ToLower(name)
			if seen[normalized] {
				return errors.New("duplicate policy key")
			}
			seen[normalized] = true
			if err := rejectDuplicateKeys(d, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err := rejectDuplicateKeys(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid policy delimiter")
	}
	_, err = d.Token()
	return err
}
func parsePolicy(data []byte) (*policy.Policy, error) {
	if err := rejectDuplicateKeys(json.NewDecoder(bytes.NewReader(data)), 0); err != nil {
		return nil, fmt.Errorf("invalid policy: %w", err)
	}
	var cfg policy.Config
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("invalid policy: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected trailing policy data")
	}
	return policy.New(cfg)
}
func run() error {
	address := flag.String("listen", "127.0.0.1:9443", "gRPC listen address")
	path := flag.String("policy", "", "administrator policy JSON")
	certPath := flag.String("tls-cert", "", "server TLS certificate")
	keyPath := flag.String("tls-key", "", "server TLS private key")
	caPath := flag.String("client-ca", "", "trusted client CA PEM")
	socket := flag.String("docker-socket", "", "dedicated rootless Docker Unix socket")
	state := flag.String("state", "", "absolute supervisor ledger path in private directory")
	enableExecution := flag.Bool("enable-execution", false, "enable sandbox execution after host acceptance")
	enableWorkspaces := flag.Bool("enable-workspaces", false, "enable reusable workspace profiles after host acceptance")
	flag.Parse()
	if *enableWorkspaces && !*enableExecution {
		return errors.New("workspaces require explicit execution enablement")
	}
	if *enableExecution && *socket == "" {
		return errors.New("execution requires lifecycle configuration")
	}
	if (*socket == "") != (*state == "") {
		return errors.New("docker-socket and state must be configured together")
	}
	if *path == "" || *certPath == "" || *keyPath == "" || *caPath == "" || *address == "" {
		return errors.New("listen, policy, tls-cert, tls-key and client-ca are required")
	}
	p, err := loadPolicy(*path)
	if err != nil {
		return err
	}
	certificate, err := tls.LoadX509KeyPair(*certPath, *keyPath)
	if err != nil {
		return err
	}
	ca, err := os.ReadFile(*caPath)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return errors.New("invalid client CA")
	}
	var l *lifecycle.Service
	if *socket != "" {
		startup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ledger, err := lifecycle.Open(*state)
		if err != nil {
			return err
		}
		defer ledger.Close()
		backend, err := docker.Open(startup, *socket)
		if err != nil {
			return err
		}
		defer backend.Close()
		l, err = lifecycle.New(ledger, p, map[string]runtime.Backend{"docker": backend})
		if err != nil {
			return err
		}
		if *enableExecution {
			l.EnableExecution()
		}
		if *enableWorkspaces {
			l.EnableWorkspaces()
		}
		defer l.Close()
		if err = l.Recover(startup); err != nil {
			return fmt.Errorf("sandbox recovery failed: %w", err)
		}
	}
	server, err := rpcserver.NewWithLifecycle(p, certificate, pool, l)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if l != nil {
		// Stop and join the reaper before closing the supervisor/ledger.
		reaperCtx, cancelReaper := context.WithCancel(ctx)
		done := make(chan struct{})
		defer func() { cancelReaper(); <-done }()
		go func() {
			defer close(done)
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-reaperCtx.Done():
					return
				case <-ticker.C:
					sweepCtx, cancel := context.WithTimeout(reaperCtx, 45*time.Second)
					e := l.SweepExpired(sweepCtx)
					cancel()
					if e != nil && reaperCtx.Err() == nil {
						log.Printf("Holodeck: workspace expiry sweep: %v", e)
					}
				}
			}
		}()
	}
	go func() {
		<-ctx.Done()
		done := make(chan struct{})
		go func() { server.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			server.Stop()
		}
	}()
	log.Printf("Holodeck listening on %s (lifecycle enabled: %t; execution enabled: %t)", listener.Addr(), l != nil, *enableExecution)
	return server.Serve(listener)
}
func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
