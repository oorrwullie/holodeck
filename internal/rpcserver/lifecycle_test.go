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
	consumer "github.com/oorrwullie/holodeck/client"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type runtimeStub struct{ o runtime.Observation }

func (b *runtimeStub) Inspect(_ context.Context, i runtime.Intent, _ string) (runtime.Observation, error) {
	if b.o.Identity != i.Identity {
		return runtime.Observation{}, runtime.ErrNotFound
	}
	return b.o, nil
}
func (b *runtimeStub) Create(_ context.Context, i runtime.Intent) (runtime.Observation, error) {
	b.o = runtime.Observation{Identity: i.Identity, Profile: i.Profile, BackendID: "test-container", IsolationVerified: true}
	return b.o, nil
}
func (b *runtimeStub) Start(_ context.Context, _ runtime.Intent, _ runtime.Observation) (runtime.Observation, error) {
	b.o.Ready = true
	if b.o.Profile.WorkspaceTTLSeconds != 0 {
		b.o.RunEpoch = "test-epoch"
	}
	return b.o, nil
}
func (b *runtimeStub) Retire(_ context.Context, _ runtime.Intent, _ runtime.Observation) error {
	b.o = runtime.Observation{}
	return nil
}
func (b *runtimeStub) Execute(_ context.Context, _ runtime.Intent, _ runtime.Observation, _ []string, input []byte) (runtime.ExecutionResult, error) {
	return runtime.ExecutionResult{Stdout: append([]byte(nil), input...)}, nil
}
func TestLifecycleAuthenticatedRPC(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) { testLifecycleRPC(t, enabled) })
	}
}
func testLifecycleRPC(t *testing.T, enabled bool) {
	ca := newAuthority(t)
	serverCert := issue(t, ca, 2, true)
	owner := issue(t, ca, 3, false)
	other := issue(t, ca, 4, false)
	grant := []policy.Grant{{Capability: "go-test", Actions: []policy.Action{policy.Provision, policy.Inspect, policy.Retire, policy.Execute, policy.GetOperation, policy.CancelOperation}}}
	p, err := policy.New(policy.Config{Profiles: []policy.Profile{{ID: "test-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("a", 64), CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024}}, Capabilities: []policy.Capability{{Name: "go-test", ProfileID: "test-v1"}}, Principals: []policy.Principal{{ID: "agent-one", CertificateSHA256: []string{fingerprint(owner)}, Grants: grant}, {ID: "agent-two", CertificateSHA256: []string{fingerprint(other)}, Grants: grant}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ledger, err := lifecycle.Open(filepath.Join(dir, "owned.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	life, err := lifecycle.New(ledger, p, map[string]runtime.Backend{"docker": &runtimeStub{}})
	if err != nil {
		t.Fatal(err)
	}
	if enabled {
		life.EnableExecution()
	}
	defer life.Close()
	server, err := NewWithLifecycle(p, serverCert, ca.pool, life)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer server.Stop()
	client := func(cert tls.Certificate) v1.HolodeckServiceClient {
		conn, e := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: ca.pool, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { conn.Close() })
		return v1.NewHolodeckServiceClient(conn)
	}
	a, b := client(owner), client(other)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	discovery, e := a.GetCapabilities(ctx, &v1.GetCapabilitiesRequest{})
	if e != nil || !discovery.LifecycleReady || discovery.ExecutionReady != enabled {
		t.Fatalf("%v %v", discovery, e)
	}
	req := &v1.ProvisionRequest{Capability: "go-test", IdempotencyKey: "one"}
	r, e := a.Provision(ctx, req)
	if e != nil || r.State != v1.SandboxState_SANDBOX_STATE_READY {
		t.Fatalf("%v %v", r, e)
	}
	again, e := a.Provision(ctx, req)
	if e != nil || again.Id != r.Id {
		t.Fatalf("%v %v", again, e)
	}
	inspect := &v1.InspectRequest{SandboxId: r.Id}
	retire := &v1.RetireRequest{SandboxId: r.Id, Generation: r.Generation, IdempotencyKey: "retire"}
	spoof := metadata.AppendToOutgoingContext(ctx, "principal", "agent-one")
	if _, e = b.Inspect(spoof, inspect); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	if _, e = b.Retire(spoof, retire); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	if enabled {
		o, e := a.Execute(ctx, &v1.ExecuteRequest{SandboxId: r.Id, Generation: r.Generation, IdempotencyKey: "run", Argv: []string{"true"}, Stdin: []byte("ok")})
		if e != nil || o.Id == "" {
			t.Fatalf("%v %v", o, e)
		}
		if _, e = b.GetOperation(spoof, &v1.GetOperationRequest{OperationId: o.Id}); status.Code(e) != codes.PermissionDenied {
			t.Fatal(e)
		}
		if _, e = b.CancelOperation(spoof, &v1.CancelOperationRequest{OperationId: o.Id}); status.Code(e) != codes.PermissionDenied {
			t.Fatal(e)
		}
		for o.State == v1.OperationState_OPERATION_STATE_RUNNING {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
			o, e = a.GetOperation(ctx, &v1.GetOperationRequest{OperationId: o.Id})
			if e != nil {
				t.Fatal(e)
			}
		}
		if o.State != v1.OperationState_OPERATION_STATE_SUCCEEDED || o.ExitCode == nil || o.GetExitCode() != 0 || string(o.Stdout) != "ok" {
			t.Fatalf("%v", o)
		}
		r, e = a.Inspect(ctx, inspect)
		if e != nil || r.State != v1.SandboxState_SANDBOX_STATE_RETIRED {
			t.Fatalf("%v %v", r, e)
		}
		sdk, e := consumer.Dial(consumer.TLSConfig{Address: listener.Addr().String(), Certificate: owner, Roots: ca.pool})
		if e != nil {
			t.Fatal(e)
		}
		defer sdk.Close()
		job := consumer.Request{JobID: "smiddy-integration-fixture", Capability: "go-test", Argv: []string{"probe"}, Stdin: []byte("sdk payload")}
		_, ticket, e := sdk.Submit(ctx, job)
		if e != nil {
			t.Fatal(e)
		}
		completed, e := sdk.Wait(ctx, ticket.Id)
		if e != nil || completed.State != v1.OperationState_OPERATION_STATE_SUCCEEDED || string(completed.Stdout) != "sdk payload" {
			t.Fatalf("%v %v", completed, e)
		}
		_, repeat, e := sdk.Submit(ctx, job)
		if e != nil || repeat.Id != ticket.Id || repeat.State != completed.State {
			t.Fatalf("%v %v", repeat, e)
		}
		return
	}
	if _, e = a.Execute(ctx, &v1.ExecuteRequest{SandboxId: r.Id, Generation: r.Generation, Argv: []string{"true"}}); status.Code(e) != codes.Unimplemented {
		t.Fatal(e)
	}
	r, e = a.Retire(ctx, retire)
	if e != nil || r.State != v1.SandboxState_SANDBOX_STATE_RETIRED {
		t.Fatalf("%v %v", r, e)
	}
}

func TestWorkspaceConsumerOverMTLS(t *testing.T) {
	ca := newAuthority(t)
	srvCert := issue(t, ca, 2, true)
	owner := issue(t, ca, 3, false)
	other := issue(t, ca, 4, false)
	grants := []policy.Grant{{Capability: "dev-workspace", Actions: []policy.Action{policy.Provision, policy.Inspect, policy.Retire, policy.Execute, policy.GetOperation, policy.CancelOperation}}}
	p, e := policy.New(policy.Config{Profiles: []policy.Profile{{ID: "dev-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("a", 64), CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024, WorkspaceTTLSeconds: 600}}, Capabilities: []policy.Capability{{Name: "dev-workspace", ProfileID: "dev-v1"}}, Principals: []policy.Principal{{ID: "agent-one", CertificateSHA256: []string{fingerprint(owner)}, Grants: grants}, {ID: "agent-two", CertificateSHA256: []string{fingerprint(other)}, Grants: grants}}})
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	l, e := lifecycle.Open(filepath.Join(dir, "workspace.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	life, e := lifecycle.New(l, p, map[string]runtime.Backend{"docker": &runtimeStub{}})
	if e != nil {
		t.Fatal(e)
	}
	life.EnableExecution()
	life.EnableWorkspaces()
	defer life.Close()
	srv, e := NewWithLifecycle(p, srvCert, ca.pool, life)
	if e != nil {
		t.Fatal(e)
	}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	go srv.Serve(listener)
	defer srv.Stop()
	connect := func(cert tls.Certificate) *consumer.Client {
		c, e := consumer.Dial(consumer.TLSConfig{Address: listener.Addr().String(), Certificate: cert, Roots: ca.pool})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a, b := connect(owner), connect(other)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, e := a.Submit(ctx, consumer.Request{JobID: "wrong", Capability: "dev-workspace", Argv: []string{"true"}}); e != consumer.ErrUnavailable {
		t.Fatal(e)
	}
	w, e := a.OpenWorkspace(ctx, "project", "dev-workspace")
	if e != nil || !w.Workspace || w.ExpiresUnix <= time.Now().Unix() {
		t.Fatal(w, e)
	}
	same, e := a.OpenWorkspace(ctx, "project", "dev-workspace")
	if e != nil || same.Id != w.Id || same.ExpiresUnix != w.ExpiresUnix {
		t.Fatal(same, e)
	}
	if _, e := b.RunWorkspace(ctx, w.Id, w.Generation, "steal", []string{"true"}, nil); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	step := func(id, value string) *v1.Operation {
		o, e := a.RunWorkspace(ctx, w.Id, w.Generation, id, []string{"echo"}, []byte(value))
		if e != nil {
			t.Fatal(e)
		}
		done, e := a.Wait(ctx, o.Id)
		if e != nil || done.State != v1.OperationState_OPERATION_STATE_SUCCEEDED || string(done.Stdout) != value {
			t.Fatal(done, e)
		}
		return done
	}
	first := step("first", "one")
	second := step("second", "two")
	if first.Id == second.Id || step("first", "one").Id != first.Id {
		t.Fatal("lost durable history")
	}
	if _, e := b.API().GetOperation(ctx, &v1.GetOperationRequest{OperationId: first.Id}); status.Code(e) != codes.PermissionDenied {
		t.Fatal(e)
	}
	retired, e := a.API().Retire(ctx, &v1.RetireRequest{SandboxId: w.Id, Generation: w.Generation, IdempotencyKey: "retire"})
	if e != nil || retired.State != v1.SandboxState_SANDBOX_STATE_RETIRED {
		t.Fatal(retired, e)
	}
	if step("first", "one").Id != first.Id {
		t.Fatal("historical retry after retirement")
	}
}
