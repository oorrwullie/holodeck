package client

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeRPC struct {
	v1.HolodeckServiceClient
	provisions []string
	execs      []*v1.ExecuteRequest
	lost       bool
	polls      int
}

func (f *fakeRPC) GetCapabilities(context.Context, *v1.GetCapabilitiesRequest, ...grpc.CallOption) (*v1.GetCapabilitiesResponse, error) {
	return &v1.GetCapabilitiesResponse{LifecycleReady: true, ExecutionReady: true, Capabilities: []*v1.Capability{{Name: "test", Actions: []v1.Action{v1.Action_ACTION_PROVISION, v1.Action_ACTION_EXECUTE}}}}, nil
}
func (f *fakeRPC) Provision(_ context.Context, r *v1.ProvisionRequest, _ ...grpc.CallOption) (*v1.Sandbox, error) {
	f.provisions = append(f.provisions, r.IdempotencyKey)
	return &v1.Sandbox{Id: "sandbox", Generation: 1, Capability: r.Capability, State: v1.SandboxState_SANDBOX_STATE_READY}, nil
}
func (f *fakeRPC) Execute(_ context.Context, r *v1.ExecuteRequest, _ ...grpc.CallOption) (*v1.Operation, error) {
	f.execs = append(f.execs, r)
	if f.lost {
		f.lost = false
		return nil, status.Error(codes.Unavailable, "lost response")
	}
	return &v1.Operation{Id: "ticket", SandboxId: r.SandboxId, Generation: r.Generation, State: v1.OperationState_OPERATION_STATE_RUNNING}, nil
}
func (f *fakeRPC) GetOperation(_ context.Context, r *v1.GetOperationRequest, _ ...grpc.CallOption) (*v1.Operation, error) {
	f.polls++
	state := v1.OperationState_OPERATION_STATE_RUNNING
	if f.polls > 1 {
		state = v1.OperationState_OPERATION_STATE_SUCCEEDED
	}
	return &v1.Operation{Id: r.OperationId, State: state}, nil
}
func TestSubmitStableKeysAndAmbiguity(t *testing.T) {
	f := &fakeRPC{lost: true}
	c := &Client{rpc: f}
	r := Request{JobID: "job", Capability: "test", Argv: []string{"probe"}, Stdin: []byte("data")}
	s, o, e := c.Submit(context.Background(), r)
	if s == nil || o != nil || status.Code(e) != codes.Unavailable {
		t.Fatalf("%v %v %v", s, o, e)
	}
	_, o, e = c.Submit(context.Background(), r)
	if e != nil || o.Id != "ticket" {
		t.Fatalf("%v %v", o, e)
	}
	if f.provisions[0] != f.provisions[1] || f.execs[0].IdempotencyKey != f.execs[1].IdempotencyKey || f.provisions[0] == f.execs[0].IdempotencyKey || string(f.execs[1].Stdin) != "data" {
		t.Fatal("incorrect stable keys or payload")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	terminal, e := c.Wait(ctx, o.Id)
	if e != nil || !Terminal(terminal.State) {
		t.Fatalf("%v %v", terminal, e)
	}
}
func TestInvalidBeforeProvision(t *testing.T) {
	f := &fakeRPC{}
	c := &Client{rpc: f}
	for _, r := range []Request{{}, {JobID: "job", Capability: "test", Argv: []string{"probe"}, Stdin: make([]byte, MaxInputBytes+1)}, {JobID: "job", Capability: "test", Argv: []string{strings.Repeat("x", 8193)}}} {
		if _, _, e := c.Submit(context.Background(), r); !errors.Is(e, ErrInvalid) {
			t.Fatal(e)
		}
	}
	if len(f.provisions) != 0 {
		t.Fatal("invalid request provisioned")
	}
	if _, e := Dial(TLSConfig{Address: "localhost:9443"}); !errors.Is(e, ErrInvalid) {
		t.Fatal("missing TLS accepted")
	}
}
