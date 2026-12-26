// Package runtime defines the initial supervisor-to-runtime contract.
// Its implementation must not use consumer input to configure the host.
package runtime

import (
	"context"
	"errors"

	"github.com/oorrwullie/holodeck/internal/policy"
)

var (
	ErrNotFound            = errors.New("runtime resource not found")
	ErrUnavailable         = errors.New("runtime unavailable")
	ErrOwnershipMismatch   = errors.New("runtime ownership mismatch")
	ErrProfileMismatch     = errors.New("runtime profile mismatch")
	ErrIsolationUnverified = errors.New("runtime isolation unverified")
)

// Identity is allocated by the supervisor and persisted before creation.
type Identity struct {
	SandboxID   string
	Generation  uint64
	OperationID string
	Owner       string
	Capability  string
	ProfileID   string
}
type Intent struct {
	Identity Identity
	Profile  policy.Profile
}
type Observation struct {
	Identity  Identity
	BackendID string
	// RunEpoch identifies a particular running incarnation for reusable workspaces.
	RunEpoch string
	// Profile must reflect enforced configuration, not labels supplied at provision.
	Profile policy.Profile
	Ready   bool
	// IsolationVerified means the adapter checked all fixed isolation invariants.
	IsolationVerified bool
}

// Verify checks the expected ownership and immutable profile. An adapter must
// independently verify all fixed security invariants before reporting Ready.
func Verify(intent Intent, observed Observation) error {
	id := intent.Identity
	if id.SandboxID == "" || id.Generation == 0 || id.OperationID == "" || id.Owner == "" || id.Capability == "" || id.ProfileID == "" || observed.BackendID == "" || id != observed.Identity {
		return ErrOwnershipMismatch
	}
	if intent.Identity.ProfileID != intent.Profile.ID || observed.Profile != intent.Profile {
		return ErrProfileMismatch
	}
	if !observed.IsolationVerified {
		return ErrIsolationUnverified
	}
	return nil
}

// Backend operations must distinguish absence from uncertain/unavailable
// state. Create must be idempotent by intent identity; Start and Retire must verify the
// stable backend ID and identity before deleting, even after a retry.
type Backend interface {
	Create(context.Context, Intent) (Observation, error)
	Start(context.Context, Intent, Observation) (Observation, error)
	Inspect(context.Context, Intent, string) (Observation, error)
	Retire(context.Context, Intent, Observation) error
}

// Executor runs one non-interactive argv invocation in a verified sandbox.
// The supervisor owns its deadline and retains only verified reusable workspaces
// on complete normal outcomes. Implementations must never run argv on host.
const MaxInputBytes = 512 << 10

// Fixed supervisor-owned disposable provisioning and PID 1 lifetime bounds.
const DisposableIdleSeconds = 300
const DisposableCleanupSeconds = 60

type Executor interface {
	Execute(context.Context, Intent, Observation, []string, []byte) (ExecutionResult, error)
}
type ExecutionResult struct {
	ExitCode       int32
	Stdout, Stderr []byte
	Truncated      bool
}

// Inventory is a bounded, read-only discrepancy check over the dedicated
// runtime namespace. Metadata and labels are never sufficient for mutation.
type InventoryItem struct {
	Identity  Identity
	BackendID string
}
type InventoryReader interface {
	Inventory(context.Context) ([]InventoryItem, error)
}
