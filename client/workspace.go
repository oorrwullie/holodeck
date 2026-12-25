package client

import (
	"context"
	"regexp"
	"unicode/utf8"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
)

var workspaceID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func validJobID(id string) bool { return id != "" && len(id) <= 512 && utf8.ValidString(id) }

// OpenWorkspace provisions or recovers one immutable, server-owned workspace
// with a durable project/session ID. A terminal response is not a new workspace.
func (c *Client) OpenWorkspace(ctx context.Context, sessionID, capability string) (*v1.Sandbox, error) {
	if !validJobID(sessionID) || capability == "" || len(capability) > 128 {
		return nil, ErrInvalid
	}
	d, err := c.rpc.GetCapabilities(ctx, &v1.GetCapabilitiesRequest{})
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, ErrProtocol
	}
	if !d.LifecycleReady || !d.ExecutionReady || !d.WorkspaceReady {
		return nil, ErrUnavailable
	}
	allowed := false
	for _, cap := range d.Capabilities {
		if cap == nil || cap.Name != capability || !cap.Workspace {
			continue
		}
		provision, execute, inspect := false, false, false
		for _, action := range cap.Actions {
			provision = provision || action == v1.Action_ACTION_PROVISION
			execute = execute || action == v1.Action_ACTION_EXECUTE
			inspect = inspect || action == v1.Action_ACTION_INSPECT
		}
		allowed = provision && execute && inspect
	}
	if !allowed {
		return nil, ErrUnavailable
	}
	w, err := c.rpc.Provision(ctx, &v1.ProvisionRequest{Capability: capability, IdempotencyKey: key("workspace-provision", sessionID)})
	if err != nil {
		return nil, err
	}
	if w == nil || !workspaceID.MatchString(w.Id) || w.Generation == 0 || w.Capability != capability || !w.Workspace || w.ExpiresUnix <= 0 {
		return nil, ErrProtocol
	}
	switch w.State {
	case v1.SandboxState_SANDBOX_STATE_READY, v1.SandboxState_SANDBOX_STATE_EXECUTING, v1.SandboxState_SANDBOX_STATE_PROVISIONING, v1.SandboxState_SANDBOX_STATE_RETIRING, v1.SandboxState_SANDBOX_STATE_RETIRED, v1.SandboxState_SANDBOX_STATE_QUARANTINED:
	default:
		return nil, ErrProtocol
	}
	return w, nil
}

// RunWorkspace submits a single noninteractive step. Persist its stable step
// ID and exact input; use the same ID on retry, including after later steps.
func (c *Client) RunWorkspace(ctx context.Context, id string, generation uint64, stepID string, argv []string, stdin []byte) (*v1.Operation, error) {
	r := Request{JobID: stepID, Capability: "workspace", Argv: argv, Stdin: stdin}
	if !workspaceID.MatchString(id) || generation == 0 || r.validate() != nil {
		return nil, ErrInvalid
	}
	w, err := c.rpc.Inspect(ctx, &v1.InspectRequest{SandboxId: id})
	if err != nil {
		return nil, err
	}
	if w == nil || w.Id != id || w.Generation != generation || !w.Workspace || w.ExpiresUnix <= 0 {
		return nil, ErrProtocol
	}
	o, err := c.rpc.Execute(ctx, &v1.ExecuteRequest{SandboxId: id, Generation: generation, IdempotencyKey: key("workspace-step", stepID), Argv: argv, Stdin: stdin})
	if err != nil {
		return nil, err
	}
	if o == nil || !workspaceID.MatchString(o.Id) || o.SandboxId != id || o.Generation != generation || !knownState(o.State) {
		return nil, ErrProtocol
	}
	return o, nil
}
