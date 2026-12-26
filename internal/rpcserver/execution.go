package rpcserver

import (
	"context"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
)

func operationResponse(o lifecycle.Operation, err error) (*v1.Operation, error) {
	if err != nil {
		_, err = lifecycleResponse(lifecycle.Record{}, err)
		return nil, err
	}
	var state v1.OperationState
	switch o.State {
	case lifecycle.Running:
		state = v1.OperationState_OPERATION_STATE_RUNNING
	case lifecycle.Succeeded:
		state = v1.OperationState_OPERATION_STATE_SUCCEEDED
	case lifecycle.Failed:
		state = v1.OperationState_OPERATION_STATE_FAILED
	case lifecycle.Cancelled:
		state = v1.OperationState_OPERATION_STATE_CANCELLED
	case lifecycle.TimedOut:
		state = v1.OperationState_OPERATION_STATE_TIMED_OUT
	case lifecycle.Uncertain:
		state = v1.OperationState_OPERATION_STATE_UNCERTAIN
	}
	return &v1.Operation{Id: o.ID, SandboxId: o.SandboxID, Generation: o.Generation, State: state, ExitCode: o.ExitCode, Stdout: o.Stdout, Stderr: o.Stderr, OutputTruncated: o.Truncated}, nil
}
func (s *service) Execute(ctx context.Context, r *v1.ExecuteRequest) (*v1.Operation, error) {
	p, err := s.lifecyclePrincipal(ctx)
	if err != nil {
		return nil, err
	}
	return operationResponse(s.lifecycle.Execute(ctx, p, r.GetSandboxId(), r.GetGeneration(), r.GetIdempotencyKey(), r.GetArgv(), r.GetStdin()))
}
func (s *service) GetOperation(ctx context.Context, r *v1.GetOperationRequest) (*v1.Operation, error) {
	p, err := s.lifecyclePrincipal(ctx)
	if err != nil {
		return nil, err
	}
	return operationResponse(s.lifecycle.GetOperation(ctx, p, r.GetOperationId()))
}
func (s *service) CancelOperation(ctx context.Context, r *v1.CancelOperationRequest) (*v1.Operation, error) {
	p, err := s.lifecyclePrincipal(ctx)
	if err != nil {
		return nil, err
	}
	return operationResponse(s.lifecycle.CancelOperation(ctx, p, r.GetOperationId()))
}
