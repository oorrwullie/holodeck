package rpcserver

import (
	"context"
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/operatorauth"
	"github.com/oorrwullie/holodeck/internal/policy"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestOperatorRPCAuthority(t *testing.T) {
	ca := newAuthority(t)
	serverCert := issue(t, ca, 2, true)
	agent := issue(t, ca, 3, false)
	other := issue(t, ca, 4, false)
	p, e := policy.New(policy.Config{
		Profiles:     []policy.Profile{{ID: "test-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("a", 64), CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024}},
		Capabilities: []policy.Capability{{Name: "go-test", ProfileID: "test-v1"}},
		Principals:   []policy.Principal{{ID: "agent", CertificateSHA256: []string{fingerprint(agent)}, Grants: []policy.Grant{{Capability: "go-test", Actions: []policy.Action{policy.Inspect}}}}, {ID: "other", CertificateSHA256: []string{fingerprint(other)}, Grants: []policy.Grant{{Capability: "go-test", Actions: []policy.Action{policy.Inspect}}}}},
	})
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	ledger, e := lifecycle.Open(filepath.Join(dir, "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	defer ledger.Close()
	op, e := operatorauth.New(ledger, "agent", "https://operator.example.org", strings.Repeat("a", 64))
	if e != nil {
		t.Fatal(e)
	}
	s, e := NewWithOperator(p, serverCert, ca.pool, nil, op)
	if e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	go s.Serve(l)
	defer s.Stop()
	defer l.Close()
	dial := func(cert tls.Certificate) (*grpc.ClientConn, v1.HolodeckServiceClient) {
		t.Helper()
		conn, e := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: ca.pool, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { conn.Close() })
		return conn, v1.NewHolodeckServiceClient(conn)
	}
	conn, c := dial(agent)
	_, d := dial(other)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := &v1.AuthorizationRequest{Operation: lifecycle.SyntheticOperation, Detail: "vanilla", IdempotencyKey: "request"}
	if _, e = c.RequestAuthorization(ctx, req); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	// Trusted ledger fixture only; signed authentication is independently tested
	// through the HTTP handler with the actual WebAuthn library.
	if e = ledger.EnrollOperator([]byte("test-fixture")); e != nil {
		t.Fatal(e)
	}
	a, e := c.RequestAuthorization(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.RequestAuthorization(metadata.AppendToOutgoingContext(ctx, "principal", "agent"), req); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	x := &v1.ConsumeAuthorizationRequest{RequestId: a.RequestId, Operation: req.Operation, Detail: req.Detail, IdempotencyKey: "execute"}
	if _, e = c.ConsumeAuthorization(ctx, x); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	if e = conn.Invoke(ctx, "/holodeck.v1.HolodeckService/ApproveAuthorization", x, new(v1.Authorization)); status.Code(e) != codes.Unimplemented {
		t.Fatal(e)
	}
	if e = conn.Invoke(ctx, "/holodeck.v1.HolodeckService/EnrollOperator", x, new(v1.Authorization)); status.Code(e) != codes.Unimplemented {
		t.Fatal(e)
	}
	if e = ledger.DecideAuthorization(a.RequestId, "approved", []byte("test-fixture"), []byte("test-fixture"), time.Now()); e != nil {
		t.Fatal(e)
	}
	if _, e = d.ConsumeAuthorization(ctx, x); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	result, e := c.ConsumeAuthorization(ctx, x)
	if e != nil || result.IntentId == "" {
		t.Fatalf("%v %v", result, e)
	}
	again, e := c.ConsumeAuthorization(ctx, x)
	if e != nil || again.IntentId != result.IntentId {
		t.Fatal("lost retry")
	}
}
