// Package checkpoint is the consumer-side contract for Holodeck Go validation.
// It binds a validation result to an independently selected Git checkpoint,
// exact source bundle, pinned toolchain and previously accepted operation.
// It does not trust a succeeded RPC or a sandbox-produced pass assertion alone.
package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/client"
	"github.com/oorrwullie/holodeck/snapshot"
	"github.com/oorrwullie/holodeck/validation"
)

var (
	ErrIdentity   = errors.New("checkpoint evidence identity mismatch")
	ErrIncomplete = errors.New("checkpoint evidence incomplete, uncertain or malformed")
)

const Command = "/holodeck-go-validate"

type Expectation struct {
	Commit, Tree, BundleSHA256, Toolchain, DependencySHA256 string
	Profile                                                 string `json:",omitempty"`
}
type Ticket struct {
	ID, SandboxID string
	Generation    uint64
}
type Evidence struct {
	Passed bool
	Report validation.Report
}

func validHex(s string, n int) bool {
	if len(s) != n || strings.ToLower(s) != s {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}
func (e Expectation) valid() bool {
	_, known := validation.ProfileSpec(e.Profile)
	n := len(e.Commit)
	return known && (n == 40 || n == 64) && validHex(e.Commit, n) && validHex(e.Tree, n) && validHex(e.BundleSHA256, 64) && validHex(e.DependencySHA256, 64) && len(e.Toolchain) <= 256 && strings.HasPrefix(e.Toolchain, "go version ") && !strings.ContainsAny(e.Toolchain, "\r\n\x00")
}

// InspectBundle verifies the source itself and requires an exact commit and
// tree selected by trusted consumer policy. Do not obtain them from the
// returned workload report. Persist this expectation alongside the job.
func InspectBundle(bundle []byte, commit, tree, toolchain, dependencySHA256 string) (Expectation, error) {
	return InspectBundleForProfile(bundle, commit, tree, toolchain, dependencySHA256, "")
}

func InspectBundleForProfile(bundle []byte, commit, tree, toolchain, dependencySHA256, profile string) (Expectation, error) {
	b, digest, err := snapshot.Decode(bytes.NewReader(bundle))
	if err != nil {
		return Expectation{}, err
	}
	e := Expectation{Commit: commit, Tree: tree, BundleSHA256: digest, Toolchain: toolchain, DependencySHA256: dependencySHA256, Profile: profile}
	if !e.valid() || b.Commit != commit || b.Tree != tree {
		return Expectation{}, ErrIdentity
	}
	return e, nil
}

// Prepare constructs a fixed argv request from verified immutable source bytes.
// The caller persists the returned expectation, source bytes and stable job ID
// before submission. The caller, not this package, authorizes repository aliases.
func Prepare(job, capability string, bundle []byte, commit, tree, toolchain, dependencySHA256 string) (client.Request, Expectation, error) {
	return PrepareForProfile(job, capability, bundle, commit, tree, toolchain, dependencySHA256, "")
}

func PrepareForProfile(job, capability string, bundle []byte, commit, tree, toolchain, dependencySHA256, profile string) (client.Request, Expectation, error) {
	e, err := InspectBundleForProfile(bundle, commit, tree, toolchain, dependencySHA256, profile)
	if err != nil {
		return client.Request{}, Expectation{}, err
	}
	if job == "" || capability == "" {
		return client.Request{}, Expectation{}, client.ErrInvalid
	}
	spec, _ := validation.ProfileSpec(profile)
	return client.Request{JobID: job, Capability: capability, Argv: []string{spec.Command}, Stdin: append([]byte(nil), bundle...)}, e, nil
}

// Bind captures an authenticated acceptance response. It deliberately also
// accepts a terminal retry response, since Submit is idempotent.
func Bind(o *v1.Operation) (Ticket, error) {
	if o == nil || !validHex(o.Id, 32) || !validHex(o.SandboxId, 32) || o.Generation == 0 {
		return Ticket{}, ErrIdentity
	}
	switch o.State {
	case v1.OperationState_OPERATION_STATE_ACCEPTED, v1.OperationState_OPERATION_STATE_RUNNING,
		v1.OperationState_OPERATION_STATE_SUCCEEDED, v1.OperationState_OPERATION_STATE_FAILED,
		v1.OperationState_OPERATION_STATE_CANCELLED, v1.OperationState_OPERATION_STATE_TIMED_OUT, v1.OperationState_OPERATION_STATE_UNCERTAIN:
	default:
		return Ticket{}, ErrIncomplete
	}
	return Ticket{ID: o.Id, SandboxID: o.SandboxId, Generation: o.Generation}, nil
}

// Verify requires exact ticket correlation and a complete normal terminal
// outcome. A complete failed checkpoint is usable diagnostic evidence, but
// cancellation, timeout, unknown cleanup or partial/malformed output never is.
func Verify(expected Expectation, ticket Ticket, o *v1.Operation) (Evidence, error) {
	if !expected.valid() || o == nil || !validHex(ticket.ID, 32) || !validHex(ticket.SandboxID, 32) || ticket.Generation == 0 ||
		o.Id != ticket.ID || o.SandboxId != ticket.SandboxID || o.Generation != ticket.Generation {
		return Evidence{}, ErrIdentity
	}
	switch o.State {
	case v1.OperationState_OPERATION_STATE_SUCCEEDED, v1.OperationState_OPERATION_STATE_FAILED:
	default:
		return Evidence{}, ErrIncomplete
	}
	if o.ExitCode == nil || o.OutputTruncated || len(o.Stdout) == 0 || len(o.Stdout)+len(o.Stderr) > 65536 {
		return Evidence{}, ErrIncomplete
	}
	// Canonical wire encoding rejects duplicate/unknown fields, trailing values,
	// noncanonical base64 and alternative spelling. Raw diagnostic bytes are not
	// lossy UTF-8 conversions, so complete output digests can be verified.
	var r validation.Report
	if err := json.Unmarshal(o.Stdout, &r); err != nil {
		return Evidence{}, ErrIncomplete
	}
	canonical, err := json.Marshal(r)
	if err != nil || !bytes.Equal(o.Stdout, append(canonical, '\n')) {
		return Evidence{}, ErrIncomplete
	}
	spec, _ := validation.ProfileSpec(expected.Profile)
	if r.Version != spec.Version || r.Profile != spec.Name || r.PostgresVersion != spec.PostgresVersion || r.Commit != expected.Commit || r.Tree != expected.Tree || r.BundleSHA256 != expected.BundleSHA256 || r.Toolchain != expected.Toolchain || r.DependencySHA256 != expected.DependencySHA256 {
		return Evidence{}, ErrIdentity
	}
	names := spec.Checks
	if len(r.Checks) != len(names) {
		return Evidence{}, ErrIncomplete
	}
	passed := true
	for i, c := range r.Checks {
		if c.Name != names[i] || c.ExitCode == nil || *c.ExitCode < 0 || c.DurationMillis < 0 || c.DurationMillis > 3600000 || c.DiagnosticBytes < 0 || !validHex(c.DiagnosticSHA256, 64) || int64(len(c.Diagnostic)) != min(c.DiagnosticBytes, int64(validation.DiagnosticLimit)) || c.Truncated != (c.DiagnosticBytes > int64(validation.DiagnosticLimit)) {
			return Evidence{}, ErrIncomplete
		}
		if !c.Truncated {
			h := sha256.Sum256(c.Diagnostic)
			if c.DiagnosticSHA256 != hex.EncodeToString(h[:]) {
				return Evidence{}, ErrIncomplete
			}
		}
		want := "failed"
		if *c.ExitCode == 0 && (c.Name != "format" || c.DiagnosticBytes == 0) {
			want = "passed"
		}
		if c.Status != want {
			return Evidence{}, ErrIncomplete
		}
		passed = passed && want == "passed"
	}
	if passed {
		if o.State != v1.OperationState_OPERATION_STATE_SUCCEEDED || *o.ExitCode != 0 {
			return Evidence{}, ErrIncomplete
		}
	} else if o.State != v1.OperationState_OPERATION_STATE_FAILED || *o.ExitCode != 1 {
		return Evidence{}, ErrIncomplete
	}
	return Evidence{Passed: passed, Report: r}, nil
}
