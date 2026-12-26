package rpcserver

import (
	"context"
	"errors"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *service) lifecyclePrincipal(ctx context.Context) (string, error) {
	p, ok := ctx.Value(principalKey{}).(string)
	if !ok || p == "" {
		return "", status.Error(codes.Unauthenticated, "client certificate required")
	}
	if s.lifecycle == nil {
		return "", status.Error(codes.Unimplemented, "sandbox lifecycle is not enabled")
	}
	return p, nil
}
func lifecycleResponse(r lifecycle.Record, err error) (*v1.Sandbox, error) {
	if err != nil {
		switch {
		case errors.Is(err, policy.ErrDenied):
			return nil, status.Error(codes.PermissionDenied, "access denied")
		case errors.Is(err, lifecycle.ErrInvalid):
			return nil, status.Error(codes.InvalidArgument, "invalid lifecycle request")
		case errors.Is(err, lifecycle.ErrConflict):
			return nil, status.Error(codes.AlreadyExists, "idempotency key or generation conflict")
		case errors.Is(err, lifecycle.ErrBusy):
			return nil, status.Error(codes.FailedPrecondition, "sandbox is not available for another operation")
		case errors.Is(err, lifecycle.ErrDisabled):
			return nil, status.Error(codes.Unimplemented, "execution disabled")
		case errors.Is(err, lifecycle.ErrCapacity):
			return nil, status.Error(codes.ResourceExhausted, "sandbox capacity exhausted")
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, status.FromContextError(err).Err()
		case errors.Is(err, lifecycle.ErrInventory):
			return nil, status.Error(codes.Unavailable, "runtime inventory inconsistent; operator review required")
		case errors.Is(err, runtime.ErrUnavailable):
			return nil, status.Error(codes.Unavailable, "runtime outcome unavailable; retry with original key")
		default:
			return nil, status.Error(codes.Internal, "lifecycle outcome unavailable")
		}
	}
	state := v1.SandboxState_SANDBOX_STATE_UNSPECIFIED
	switch r.State {
	case lifecycle.Provisioning:
		state = v1.SandboxState_SANDBOX_STATE_PROVISIONING
	case lifecycle.Ready:
		state = v1.SandboxState_SANDBOX_STATE_READY
	case lifecycle.Retiring:
		state = v1.SandboxState_SANDBOX_STATE_RETIRING
	case lifecycle.Retired:
		state = v1.SandboxState_SANDBOX_STATE_RETIRED
	case lifecycle.Executing:
		state = v1.SandboxState_SANDBOX_STATE_EXECUTING
	case lifecycle.Quarantined:
		state = v1.SandboxState_SANDBOX_STATE_QUARANTINED
	}
	i := r.Intent.Identity
	return &v1.Sandbox{Id: i.SandboxID, Generation: i.Generation, Capability: i.Capability, ProfileId: i.ProfileID, State: state, Workspace: r.Intent.Profile.WorkspaceTTLSeconds != 0, ExpiresUnix: r.ExpiresAt}, nil
}
func (s *service) Provision(ctx context.Context, req *v1.ProvisionRequest) (*v1.Sandbox, error) {
	p, err := s.lifecyclePrincipal(ctx)
	if err != nil {
		return nil, err
	}
	return lifecycleResponse(s.lifecycle.Provision(ctx, p, req.GetCapability(), req.GetIdempotencyKey()))
}
func (s *service) Inspect(ctx context.Context, req *v1.InspectRequest) (*v1.Sandbox, error) {
	p, err := s.lifecyclePrincipal(ctx)
	if err != nil {
		return nil, err
	}
	return lifecycleResponse(s.lifecycle.Inspect(ctx, p, req.GetSandboxId()))
}
func (s *service) Retire(ctx context.Context, req *v1.RetireRequest) (*v1.Sandbox, error) {
	p, err := s.lifecyclePrincipal(ctx)
	if err != nil {
		return nil, err
	}
	return lifecycleResponse(s.lifecycle.Retire(ctx, p, req.GetSandboxId(), req.GetGeneration(), req.GetIdempotencyKey()))
}
