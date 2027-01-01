// Package rpcserver exposes authenticated, policy-scoped sandbox operations.
package rpcserver

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"time"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/operatorauth"
	"github.com/oorrwullie/holodeck/internal/policy"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

const maxMessageBytes = 1 << 20

type principalKey struct{}
type service struct {
	v1.UnimplementedHolodeckServiceServer
	policy    *policy.Policy
	lifecycle *lifecycle.Service
	operator  *operatorauth.Service
}

func New(p *policy.Policy, certificate tls.Certificate, clientCAs *x509.CertPool) (*grpc.Server, error) {
	return NewWithLifecycle(p, certificate, clientCAs, nil)
}
func NewWithLifecycle(p *policy.Policy, certificate tls.Certificate, clientCAs *x509.CertPool, l *lifecycle.Service) (*grpc.Server, error) {
	return NewWithOperator(p, certificate, clientCAs, l, nil)
}
func NewWithOperator(p *policy.Policy, certificate tls.Certificate, clientCAs *x509.CertPool, l *lifecycle.Service, op *operatorauth.Service) (*grpc.Server, error) {
	if p == nil || len(certificate.Certificate) == 0 || certificate.PrivateKey == nil || clientCAs == nil {
		return nil, errors.New("policy, server certificate and client CA are required")
	}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{certificate}, ClientCAs: clientCAs.Clone(), ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13}
	g := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsConfig)), grpc.MaxRecvMsgSize(maxMessageBytes), grpc.MaxSendMsgSize(maxMessageBytes), grpc.ConnectionTimeout(5*time.Second), grpc.MaxConcurrentStreams(16), grpc.ChainUnaryInterceptor(authenticate(p), boundCalls(32, 45*time.Second)))
	v1.RegisterHolodeckServiceServer(g, &service{policy: p, lifecycle: l, operator: op})
	return g, nil
}
func authenticate(p *policy.Policy) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		peerInfo, ok := peer.FromContext(ctx)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "client certificate required")
		}
		tlsInfo, ok := peerInfo.AuthInfo.(credentials.TLSInfo)
		if !ok || len(tlsInfo.State.PeerCertificates) == 0 || len(tlsInfo.State.VerifiedChains) == 0 {
			return nil, status.Error(codes.Unauthenticated, "verified client certificate required")
		}
		fingerprint := sha256.Sum256(tlsInfo.State.PeerCertificates[0].Raw)
		principal, ok := p.PrincipalForCertificate(hex.EncodeToString(fingerprint[:]))
		if !ok {
			return nil, status.Error(codes.PermissionDenied, "client not authorized")
		}
		return handler(context.WithValue(ctx, principalKey{}, principal), req)
	}
}
func (s *service) GetCapabilities(ctx context.Context, _ *v1.GetCapabilitiesRequest) (*v1.GetCapabilitiesResponse, error) {
	principal, ok := ctx.Value(principalKey{}).(string)
	if !ok || principal == "" {
		return nil, status.Error(codes.Unauthenticated, "client certificate required")
	}
	resp := &v1.GetCapabilitiesResponse{ExecutionReady: s.lifecycle.ExecutionEnabled(), LifecycleReady: s.lifecycle != nil, WorkspaceReady: s.lifecycle.WorkspaceEnabled(), OperatorAuthorizationReady: s.operator.Ready(principal)}
	for _, c := range s.policy.Discover(principal) {
		capability := &v1.Capability{Name: c.Name, ProfileId: c.ProfileID, Workspace: c.Workspace}
		for _, a := range c.Actions {
			capability.Actions = append(capability.Actions, toProto(a))
		}
		resp.Capabilities = append(resp.Capabilities, capability)
	}
	return resp, nil
}
func toProto(a policy.Action) v1.Action {
	switch a {
	case policy.Provision:
		return v1.Action_ACTION_PROVISION
	case policy.Inspect:
		return v1.Action_ACTION_INSPECT
	case policy.Retire:
		return v1.Action_ACTION_RETIRE
	case policy.Execute:
		return v1.Action_ACTION_EXECUTE
	case policy.GetOperation:
		return v1.Action_ACTION_GET_OPERATION
	case policy.CancelOperation:
		return v1.Action_ACTION_CANCEL_OPERATION
	default:
		return v1.Action_ACTION_UNSPECIFIED
	}
}

// Bound authenticated control-plane concurrency across connections; accepted
// asynchronous commands retain supervisor-owned execution deadlines.
func boundCalls(limit int, budget time.Duration) grpc.UnaryServerInterceptor {
	gate := make(chan struct{}, limit)
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if e := ctx.Err(); e != nil {
			return nil, status.FromContextError(e).Err()
		}
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		default:
			return nil, status.Error(codes.ResourceExhausted, "control plane busy")
		}
		ctx, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		return handler(ctx, req)
	}
}
