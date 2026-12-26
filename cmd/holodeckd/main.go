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

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/rpcserver"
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
	flag.Parse()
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
	server, err := rpcserver.New(p, certificate, pool)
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
	log.Printf("Holodeck discovery listening on %s (execution not enabled)", listener.Addr())
	return server.Serve(listener)
}
func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
