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
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/operatorauth"
	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/rpcserver"
	"github.com/oorrwullie/holodeck/internal/runtime"
	"github.com/oorrwullie/holodeck/internal/runtime/docker"
	"golang.org/x/net/netutil"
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

// Maintenance runs only while the supervisor is stopped: Open holds the
// exclusive ledger lock, and this path never calls Recover or starts a listener.
func maintenance(action, sandbox, path, socket, state string) error {
	if path == "" || socket == "" || state == "" || (action != "status" && action != "release-quarantine") || (action == "status" && sandbox != "") || (action == "release-quarantine" && sandbox == "") {
		return errors.New("maintenance requires policy, socket, existing ledger and exact action; release requires sandbox ID")
	}
	st, e := os.Lstat(state)
	if e != nil || !st.Mode().IsRegular() {
		return errors.New("maintenance requires an existing private ledger")
	}
	p, e := loadPolicy(path)
	if e != nil {
		return e
	}
	l, e := lifecycle.Open(state)
	if e != nil {
		return e
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	b, e := docker.Open(ctx, socket)
	if e != nil {
		return e
	}
	defer b.Close()
	s, e := lifecycle.New(l, p, map[string]runtime.Backend{"docker": b})
	if e != nil {
		return e
	}
	defer s.Close()
	if action == "release-quarantine" {
		return s.ReleaseQuarantine(ctx, sandbox)
	}
	report, statusErr := s.Status(ctx)
	qs, e := s.Quarantines(ctx)
	if e != nil {
		return e
	}
	if e = json.NewEncoder(os.Stdout).Encode(struct {
		Status      lifecycle.Status             `json:"status"`
		Quarantined []lifecycle.QuarantineRecord `json:"quarantined"`
	}{report, qs}); e != nil {
		return e
	}
	return statusErr
}
func logStatus(ctx context.Context, l *lifecycle.Service) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	status, e := l.Status(ctx)
	if status.Capacity.MaxActive != 0 {
		if data, err := json.Marshal(status); err == nil {
			log.Printf("Holodeck status: %s", data)
		}
	}
	if e != nil && ctx.Err() == nil {
		log.Print("Holodeck: status inventory or ledger unavailable")
	}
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
	maintenanceAction := flag.String("maintenance", "", "offline operator action: status or release-quarantine")
	sandbox := flag.String("sandbox", "", "exact sandbox ID for offline quarantine release")
	operatorListen := flag.String("operator-listen", "", "optional dedicated HTTPS operator listener")
	operatorOrigin := flag.String("operator-origin", "", "exact HTTPS browser origin")
	operatorAgent := flag.String("operator-agent", "", "existing authenticated principal permitted synthetic requests")
	operatorDigest := flag.String("operator-enrollment-sha256", "", "SHA-256 of independently provisioned 32-byte enrollment secret")
	operatorCert := flag.String("operator-tls-cert", "", "operator HTTPS certificate")
	operatorKey := flag.String("operator-tls-key", "", "operator HTTPS key")
	flag.Parse()
	operatorConfigured := *operatorListen != "" || *operatorOrigin != "" || *operatorAgent != "" || *operatorDigest != "" || *operatorCert != "" || *operatorKey != ""
	if operatorConfigured && (*operatorListen == "" || *operatorOrigin == "" || *operatorAgent == "" || *operatorDigest == "" || *operatorCert == "" || *operatorKey == "" || *state == "" || *maintenanceAction != "") {
		return errors.New("operator authorization requires all operator flags, lifecycle state and normal service mode")
	}
	if flag.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *maintenanceAction != "" {
		if *enableExecution || *enableWorkspaces {
			return errors.New("maintenance cannot enable execution")
		}
		return maintenance(*maintenanceAction, *sandbox, *path, *socket, *state)
	}
	if *sandbox != "" {
		return errors.New("sandbox ID is only for offline maintenance")
	}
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
	var ledger *lifecycle.Ledger
	if *socket != "" {
		if !p.ExplicitCapacity() {
			return errors.New("lifecycle requires an explicit operator capacity budget")
		}
		startup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ledger, err = lifecycle.Open(*state)
		if err != nil {
			return err
		}
		defer ledger.Close()
		backend, err := docker.Open(startup, *socket)
		if err != nil {
			return err
		}
		defer backend.Close()
		if err := backend.CheckCapacity(startup, p.Capacity()); err != nil {
			return err
		}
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
	var op *operatorauth.Service
	var opServer *http.Server
	var opListener net.Listener
	if operatorConfigured {
		if !p.HasPrincipal(*operatorAgent) {
			return errors.New("operator agent must be an existing policy principal")
		}
		op, err = operatorauth.New(ledger, *operatorAgent, *operatorOrigin, *operatorDigest)
		if err != nil {
			return err
		}
		cert, e := tls.LoadX509KeyPair(*operatorCert, *operatorKey)
		if e != nil {
			return e
		}
		opServer = op.HTTPServer()
		opServer.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
		opListener, err = net.Listen("tcp", *operatorListen)
		if err != nil {
			return err
		}
		defer opListener.Close()
	}
	server, err := rpcserver.NewWithOperator(p, certificate, pool, l, op)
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
	if opServer != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			if e := opServer.ServeTLS(netutil.LimitListener(opListener, 32), "", ""); e != nil && !errors.Is(e, http.ErrServerClosed) {
				log.Print("operator HTTPS failed")
				stop()
			}
		}()
		defer func() {
			shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if e := opServer.Shutdown(shutdown); e != nil {
				_ = opServer.Close()
			}
			<-done
		}()
	}
	if l != nil {
		// Stop and join the reaper before closing the supervisor/ledger.
		reaperCtx, cancelReaper := context.WithCancel(ctx)
		done := make(chan struct{})
		defer func() { cancelReaper(); <-done }()
		go func() {
			defer close(done)
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			statusTicker := time.NewTicker(time.Minute)
			defer statusTicker.Stop()
			for {
				select {
				case <-reaperCtx.Done():
					return
				case <-statusTicker.C:
					logStatus(reaperCtx, l)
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
	if l != nil {
		logStatus(ctx, l)
	}
	log.Printf("Holodeck listening on %s (lifecycle enabled: %t; execution enabled: %t)", listener.Addr(), l != nil, *enableExecution)
	return server.Serve(listener)
}
func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
