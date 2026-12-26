package rpcserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/internal/policy"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type authority struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
	pool *x509.CertPool
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return authority{cert, key, pool}
}
func issue(t *testing.T, ca authority, serial int64, server bool) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	usage := x509.ExtKeyUsageClientAuth
	if server {
		usage = x509.ExtKeyUsageServerAuth
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "test leaf"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	if server {
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, pub, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
func fingerprint(c tls.Certificate) string {
	hash := sha256.Sum256(c.Certificate[0])
	return hex.EncodeToString(hash[:])
}
func TestAuthenticatedDiscovery(t *testing.T) {
	ca := newAuthority(t)
	serverCert := issue(t, ca, 2, true)
	known := issue(t, ca, 3, false)
	unknown := issue(t, ca, 4, false)
	second := issue(t, ca, 5, false)
	p, err := policy.New(policy.Config{
		Profiles:     []policy.Profile{{ID: "test-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("a", 64), CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024}},
		Capabilities: []policy.Capability{{Name: "go-test", ProfileID: "test-v1"}, {Name: "other-test", ProfileID: "test-v1"}},
		Principals:   []policy.Principal{{ID: "agent-one", CertificateSHA256: []string{fingerprint(known)}, Grants: []policy.Grant{{Capability: "go-test", Actions: []policy.Action{policy.Provision, policy.Execute}}}}, {ID: "agent-two", CertificateSHA256: []string{fingerprint(second)}, Grants: []policy.Grant{{Capability: "other-test", Actions: []policy.Action{policy.Inspect}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(p, serverCert, ca.pool)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { s.Stop(); l.Close() })
	client := func(creds credentials.TransportCredentials) v1.HolodeckServiceClient {
		t.Helper()
		conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(creds))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return v1.NewHolodeckServiceClient(conn)
	}
	creds := func(certificates ...tls.Certificate) credentials.TransportCredentials {
		return credentials.NewTLS(&tls.Config{RootCAs: ca.pool, Certificates: certificates, MinVersion: tls.VersionTLS13})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := client(creds(known))
	result, err := c.GetCapabilities(ctx, &v1.GetCapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExecutionReady || len(result.Capabilities) != 1 || result.Capabilities[0].Name != "go-test" || len(result.Capabilities[0].Actions) != 2 {
		t.Fatalf("unexpected discovery: %v", result)
	}
	// Caller-supplied metadata cannot switch identities.
	spoof := metadata.AppendToOutgoingContext(ctx, "principal", "agent-two")
	result, err = c.GetCapabilities(spoof, &v1.GetCapabilitiesRequest{})
	if err != nil || len(result.Capabilities) != 1 || result.Capabilities[0].Name != "go-test" {
		t.Fatalf("identity spoof: %v %v", result, err)
	}
	result, err = client(creds(second)).GetCapabilities(ctx, &v1.GetCapabilitiesRequest{})
	if err != nil || len(result.Capabilities) != 1 || result.Capabilities[0].Name != "other-test" {
		t.Fatalf("other principal: %v %v", result, err)
	}
	// Runtime methods are not implemented, even for granted actions.
	if _, err := c.Provision(ctx, &v1.ProvisionRequest{Capability: "go-test", IdempotencyKey: "one"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("provision: %v", err)
	}
	if _, err := c.Execute(ctx, &v1.ExecuteRequest{SandboxId: "x", Argv: []string{"true"}}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("execute: %v", err)
	}
	u := client(creds(unknown))
	if _, err := u.GetCapabilities(ctx, &v1.GetCapabilitiesRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unmapped certificate: %v", err)
	}
	if _, err := u.Execute(ctx, &v1.ExecuteRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unmapped execution: %v", err)
	}
	for name, c := range map[string]v1.HolodeckServiceClient{"no certificate": client(creds()), "foreign CA": client(creds(issue(t, newAuthority(t), 2, false))), "plaintext": client(insecure.NewCredentials())} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if _, err := c.GetCapabilities(ctx, &v1.GetCapabilitiesRequest{}); err == nil {
				t.Fatal("unauthenticated client accepted")
			}
		})
	}
}
func TestNewRequiresSecurityInputs(t *testing.T) {
	if _, err := New(nil, tls.Certificate{}, nil); err == nil {
		t.Fatal("missing TLS and policy accepted")
	}
}

func TestControlPlaneAdmissionAndDeadline(t *testing.T) {
	intercept := boundCalls(1, 50*time.Millisecond)
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, e := intercept(context.Background(), nil, nil, func(ctx context.Context, _ any) (any, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("missing deadline")
			}
			close(started)
			<-release
			return nil, nil
		})
		done <- e
	}()
	<-started
	if _, e := intercept(context.Background(), nil, nil, func(context.Context, any) (any, error) { t.Error("overload reached handler"); return nil, nil }); status.Code(e) != codes.ResourceExhausted {
		t.Fatal(e)
	}
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	_, e := intercept(context.Background(), nil, nil, func(ctx context.Context, _ any) (any, error) { <-ctx.Done(); return nil, ctx.Err() })
	if e != context.DeadlineExceeded {
		t.Fatal(e)
	}
}
