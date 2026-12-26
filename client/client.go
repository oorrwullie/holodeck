// Package client provides the narrow, transport-authenticated consumer contract
// for Smiddy and other services. It never chooses runtime settings.
package client

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const MaxInputBytes = 512 << 10

var ErrInvalid = errors.New("invalid Holodeck request or connection configuration")
var ErrProtocol = errors.New("invalid Holodeck response")
var ErrUnavailable = errors.New("Holodeck lifecycle or execution is not available to this consumer")

type Client struct {
	rpc  v1.HolodeckServiceClient
	conn *grpc.ClientConn
}
type TLSConfig struct {
	Address, ServerName string
	Certificate         tls.Certificate
	Roots               *x509.CertPool
}

// Dial configures verified, mutually authenticated TLS. There is no insecure
// mode or automatic fallback, resolver-based service discovery or retry policy.
func Dial(cfg TLSConfig) (*Client, error) {
	host, port, err := net.SplitHostPort(cfg.Address)
	n, pe := strconv.Atoi(port)
	if err != nil || pe != nil || n < 1 || n > 65535 || host == "" || strings.ContainsAny(host, "/?#") || cfg.Roots == nil || len(cfg.Certificate.Certificate) == 0 || cfg.Certificate.PrivateKey == nil {
		return nil, ErrInvalid
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	tc := &tls.Config{RootCAs: cfg.Roots.Clone(), Certificates: []tls.Certificate{cfg.Certificate}, ServerName: cfg.ServerName, MinVersion: tls.VersionTLS13}
	conn, err := grpc.NewClient("passthrough:///"+cfg.Address, grpc.WithTransportCredentials(credentials.NewTLS(tc)), grpc.WithDisableRetry(), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(1<<20), grpc.MaxCallSendMsgSize(1<<20)))
	if err != nil {
		return nil, err
	}
	return &Client{rpc: v1.NewHolodeckServiceClient(conn), conn: conn}, nil
}
func (c *Client) Close() error                  { return c.conn.Close() }
func (c *Client) API() v1.HolodeckServiceClient { return c.rpc }

type Request struct {
	// JobID is the stable, durable identity of a consumer operation, not a
	// random per-attempt value. Never assign a new ID to resolve uncertainty.
	JobID, Capability string
	Argv              []string
	Stdin             []byte
}

func (r Request) validate() error {
	if r.JobID == "" || len(r.JobID) > 512 || !utf8.ValidString(r.JobID) || r.Capability == "" || len(r.Capability) > 128 || len(r.Stdin) > MaxInputBytes || len(r.Argv) == 0 || len(r.Argv) > 128 || r.Argv[0] == "" {
		return ErrInvalid
	}
	total := 0
	for _, a := range r.Argv {
		total += len(a)
		if len(a) > 8192 || total > 32768 || !utf8.ValidString(a) || strings.ContainsRune(a, 0) {
			return ErrInvalid
		}
	}
	return nil
}
func key(action, job string) string {
	hash := sha256.Sum256([]byte("holodeck-client-v1:" + action + ":" + job))
	return hex.EncodeToString(hash[:])
}

// Submit uses two stable action-specific keys. If either call is ambiguous,
// persist the same Request and retry it, not a new job. If provision succeeded
// but execution failed, the returned sandbox allows authorized inspection.
// The client never auto-retires on an ambiguous execute response.
func (c *Client) Submit(ctx context.Context, r Request) (*v1.Sandbox, *v1.Operation, error) {
	if err := r.validate(); err != nil {
		return nil, nil, err
	}
	// Discovery is not authorization, but prevents provisioning a new
	// sandbox when execution is disabled or not granted.
	discovery, err := c.rpc.GetCapabilities(ctx, &v1.GetCapabilitiesRequest{})
	if err != nil {
		return nil, nil, err
	}
	if discovery == nil {
		return nil, nil, ErrProtocol
	}
	if !discovery.LifecycleReady || !discovery.ExecutionReady {
		return nil, nil, ErrUnavailable
	}
	allowed := false
	for _, cap := range discovery.Capabilities {
		if cap == nil || cap.Name != r.Capability || cap.Workspace {
			continue
		}
		provision, execute := false, false
		for _, action := range cap.Actions {
			provision = provision || action == v1.Action_ACTION_PROVISION
			execute = execute || action == v1.Action_ACTION_EXECUTE
		}
		allowed = provision && execute
	}
	if !allowed {
		return nil, nil, ErrUnavailable
	}
	s, err := c.rpc.Provision(ctx, &v1.ProvisionRequest{Capability: r.Capability, IdempotencyKey: key("provision", r.JobID)})
	if err != nil {
		return nil, nil, err
	}
	if s == nil || s.Id == "" || s.Generation == 0 || s.Capability != r.Capability || s.Workspace || s.ExpiresUnix != 0 {
		return nil, nil, ErrProtocol
	}
	// A terminal sandbox can be an idempotent retry of a completed execution.
	// Execute makes this distinction authoritatively.
	o, err := c.rpc.Execute(ctx, &v1.ExecuteRequest{SandboxId: s.Id, Generation: s.Generation, IdempotencyKey: key("execute", r.JobID), Argv: r.Argv, Stdin: r.Stdin})
	if err != nil {
		return s, nil, err
	}
	if o == nil || o.Id == "" || o.SandboxId != s.Id || o.Generation != s.Generation || !knownState(o.State) {
		return s, nil, ErrProtocol
	}
	return s, o, nil
}
func knownState(state v1.OperationState) bool {
	switch state {
	case v1.OperationState_OPERATION_STATE_ACCEPTED, v1.OperationState_OPERATION_STATE_RUNNING, v1.OperationState_OPERATION_STATE_SUCCEEDED, v1.OperationState_OPERATION_STATE_FAILED, v1.OperationState_OPERATION_STATE_CANCELLED, v1.OperationState_OPERATION_STATE_TIMED_OUT, v1.OperationState_OPERATION_STATE_UNCERTAIN:
		return true
	}
	return false
}
func Terminal(state v1.OperationState) bool {
	return knownState(state) && state != v1.OperationState_OPERATION_STATE_ACCEPTED && state != v1.OperationState_OPERATION_STATE_RUNNING
}

// Wait does not cancel accepted work when the caller's deadline expires.
func (c *Client) Wait(ctx context.Context, id string) (*v1.Operation, error) {
	if id == "" {
		return nil, ErrInvalid
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		o, err := c.rpc.GetOperation(ctx, &v1.GetOperationRequest{OperationId: id})
		if err != nil {
			return nil, err
		}
		if o == nil || o.Id != id || !knownState(o.State) {
			return nil, ErrProtocol
		}
		if Terminal(o.State) {
			return o, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}
