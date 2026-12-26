package runtime

import (
	"errors"
	"testing"

	"github.com/oorrwullie/holodeck/internal/policy"
)

func TestVerify(t *testing.T) {
	intent := Intent{Identity: Identity{SandboxID: "sandbox", Generation: 1, OperationID: "op", Owner: "owner", Capability: "go-test", ProfileID: "go-test-v1"}, Profile: policy.Profile{ID: "go-test-v1", PIDs: 64}}
	baseline := Observation{Identity: intent.Identity, BackendID: "backend", Profile: intent.Profile, Ready: true, IsolationVerified: true}
	if err := Verify(intent, baseline); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*Observation)
		want   error
	}{
		{"backend missing", func(o *Observation) { o.BackendID = "" }, ErrOwnershipMismatch},
		{"generation drift", func(o *Observation) { o.Identity.Generation++ }, ErrOwnershipMismatch},
		{"owner drift", func(o *Observation) { o.Identity.Owner = "other" }, ErrOwnershipMismatch},
		{"operation drift", func(o *Observation) { o.Identity.OperationID = "other" }, ErrOwnershipMismatch},
		{"unverified isolation", func(o *Observation) { o.IsolationVerified = false }, ErrIsolationUnverified},
		{"limits drift", func(o *Observation) { o.Profile.PIDs++ }, ErrProfileMismatch},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := baseline
			tc.mutate(&o)
			if err := Verify(intent, o); !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
}

func TestEmptyIdentityNeverVerifies(t *testing.T) {
	if err := Verify(Intent{}, Observation{BackendID: "backend", IsolationVerified: true}); !errors.Is(err, ErrOwnershipMismatch) {
		t.Fatalf("got %v", err)
	}
}
