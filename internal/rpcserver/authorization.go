package rpcserver

import (
	"context"
	"errors"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/policy"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func authorizationError(e error) error {
	switch {
	case errors.Is(e, policy.ErrDenied):
		return status.Error(codes.PermissionDenied, "authorization denied or unavailable")
	case errors.Is(e, lifecycle.ErrInvalid):
		return status.Error(codes.InvalidArgument, "invalid synthetic operation")
	case errors.Is(e, lifecycle.ErrConflict):
		return status.Error(codes.AlreadyExists, "idempotency conflict")
	case errors.Is(e, lifecycle.ErrCapacity):
		return status.Error(codes.ResourceExhausted, "authorization ledger full")
	default:
		return status.Error(codes.Internal, "authorization outcome unavailable; retry original key")
	}
}
func (s *service) RequestAuthorization(ctx context.Context, in *v1.AuthorizationRequest) (*v1.Authorization, error) {
	owner, _ := ctx.Value(principalKey{}).(string)
	if !s.operator.Allowed(owner) {
		return nil, authorizationError(policy.ErrDenied)
	}
	r, link, e := s.operator.Request(owner, in.GetIdempotencyKey(), in.GetOperation(), in.GetDetail())
	if e != nil {
		return nil, authorizationError(e)
	}
	return &v1.Authorization{RequestId: r.ID, ApprovalUrl: link, State: r.State, ExpiresUnix: r.ExpiresAt.Unix()}, nil
}
func (s *service) ConsumeAuthorization(ctx context.Context, in *v1.ConsumeAuthorizationRequest) (*v1.SyntheticIntent, error) {
	owner, _ := ctx.Value(principalKey{}).(string)
	if !s.operator.Allowed(owner) {
		return nil, authorizationError(policy.ErrDenied)
	}
	r, e := s.operator.Consume(owner, in.GetRequestId(), in.GetOperation(), in.GetDetail(), in.GetIdempotencyKey())
	if e != nil {
		return nil, authorizationError(e)
	}
	return &v1.SyntheticIntent{IntentId: r.ID, RequestId: r.RequestID, Operation: r.Operation, Detail: r.Detail}, nil
}
