package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/validation"
)

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func fixture() (Expectation, Ticket, *v1.Operation, validation.Report) {
	e := Expectation{Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40), BundleSHA256: strings.Repeat("c", 64), Toolchain: "go version go1.27.5 linux/arm64", DependencySHA256: strings.Repeat("9", 64)}
	ticket := Ticket{ID: strings.Repeat("d", 32), SandboxID: strings.Repeat("e", 32), Generation: 1}
	code := int32(0)
	o := &v1.Operation{Id: ticket.ID, SandboxId: ticket.SandboxID, Generation: ticket.Generation, State: v1.OperationState_OPERATION_STATE_SUCCEEDED, ExitCode: &code}
	r := validation.Report{Version: validation.ReportVersion, Profile: validation.Profile, Commit: e.Commit, Tree: e.Tree, BundleSHA256: e.BundleSHA256, Toolchain: e.Toolchain, DependencySHA256: e.DependencySHA256}
	for _, name := range []string{"format", "vet", "test", "build-arm64"} {
		n := 0
		var d []byte
		if name == "test" {
			d = []byte{0xff, 0x00, 0x0a}
		}
		r.Checks = append(r.Checks, validation.Check{Name: name, Status: "passed", ExitCode: &n, Diagnostic: d, DiagnosticBytes: int64(len(d)), DiagnosticSHA256: digest(d), DurationMillis: 3})
	}
	return e, ticket, o, r
}
func encode(t *testing.T, o *v1.Operation, r validation.Report) {
	t.Helper()
	b, e := json.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	o.Stdout = append(b, '\n')
}
func TestVerifiedPassAndFailure(t *testing.T) {
	e, ticket, o, r := fixture()
	encode(t, o, r)
	b, err := Bind(o)
	if err != nil || b != ticket {
		t.Fatalf("%+v %v", b, err)
	}
	result, err := Verify(e, ticket, o)
	if err != nil || !result.Passed {
		t.Fatalf("%+v %v", result, err)
	}
	// Formatting failures may exit zero with nonempty output.
	c := &r.Checks[0]
	c.Status = "failed"
	c.Diagnostic = []byte("file.go")
	c.DiagnosticBytes = int64(len(c.Diagnostic))
	c.DiagnosticSHA256 = digest(c.Diagnostic)
	o.State = v1.OperationState_OPERATION_STATE_FAILED
	code := int32(1)
	o.ExitCode = &code
	encode(t, o, r)
	result, err = Verify(e, ticket, o)
	if err != nil || result.Passed {
		t.Fatalf("%+v %v", result, err)
	}
}
func TestRejectMismatchesAndUncertainty(t *testing.T) {
	tests := map[string]func(*v1.Operation, *validation.Report){
		"foreign-ticket":    func(o *v1.Operation, r *validation.Report) { o.Id = strings.Repeat("f", 32) },
		"foreign-sandbox":   func(o *v1.Operation, r *validation.Report) { o.SandboxId = strings.Repeat("f", 32) },
		"generation":        func(o *v1.Operation, r *validation.Report) { o.Generation++ },
		"commit":            func(o *v1.Operation, r *validation.Report) { r.Commit = strings.Repeat("f", 40) },
		"tree":              func(o *v1.Operation, r *validation.Report) { r.Tree = strings.Repeat("f", 40) },
		"dependency":        func(o *v1.Operation, r *validation.Report) { r.DependencySHA256 = strings.Repeat("f", 64) },
		"bundle":            func(o *v1.Operation, r *validation.Report) { r.BundleSHA256 = strings.Repeat("f", 64) },
		"toolchain":         func(o *v1.Operation, r *validation.Report) { r.Toolchain = "go version different" },
		"profile":           func(o *v1.Operation, r *validation.Report) { r.Profile = "other" },
		"version":           func(o *v1.Operation, r *validation.Report) { r.Version = 1 },
		"incomplete":        func(o *v1.Operation, r *validation.Report) { r.Checks = r.Checks[:3] },
		"reordered":         func(o *v1.Operation, r *validation.Report) { r.Checks[0], r.Checks[1] = r.Checks[1], r.Checks[0] },
		"forged-status":     func(o *v1.Operation, r *validation.Report) { r.Checks[2].Status = "failed" },
		"forged-digest":     func(o *v1.Operation, r *validation.Report) { r.Checks[2].DiagnosticSHA256 = strings.Repeat("f", 64) },
		"forged-byte-count": func(o *v1.Operation, r *validation.Report) { r.Checks[2].DiagnosticBytes++ },
		"wrong-exit":        func(o *v1.Operation, r *validation.Report) { n := int32(1); o.ExitCode = &n },
		"truncated":         func(o *v1.Operation, r *validation.Report) { o.OutputTruncated = true },
		"uncertain":         func(o *v1.Operation, r *validation.Report) { o.State = v1.OperationState_OPERATION_STATE_UNCERTAIN },
		"cancelled":         func(o *v1.Operation, r *validation.Report) { o.State = v1.OperationState_OPERATION_STATE_CANCELLED },
		"timeout":           func(o *v1.Operation, r *validation.Report) { o.State = v1.OperationState_OPERATION_STATE_TIMED_OUT },
		"running":           func(o *v1.Operation, r *validation.Report) { o.State = v1.OperationState_OPERATION_STATE_RUNNING },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			e, ticket, o, r := fixture()
			mutate(o, &r)
			encode(t, o, r)
			if _, err := Verify(e, ticket, o); err == nil {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
}
func TestCanonicalEncodingAndTruncation(t *testing.T) {
	e, ticket, o, r := fixture()
	// Full diagnostic hash cannot be reconstructed from a truncated prefix;
	// verify shape but retain the reported full digest as evidence, not proof.
	c := &r.Checks[2]
	raw := []byte(strings.Repeat("x", validation.DiagnosticLimit+1))
	c.Diagnostic = raw[:validation.DiagnosticLimit]
	c.DiagnosticBytes = int64(len(raw))
	c.DiagnosticSHA256 = digest(raw)
	c.Truncated = true
	encode(t, o, r)
	if got, err := Verify(e, ticket, o); err != nil || !got.Passed {
		t.Fatalf("%+v %v", got, err)
	}
	o.Stdout = append([]byte(`{"version":3,`), o.Stdout[1:]...)
	if _, err := Verify(e, ticket, o); !errors.Is(err, ErrIncomplete) {
		t.Fatal(err)
	}
	encode(t, o, r)
	o.Stdout = append(o.Stdout, []byte("{}")...)
	if _, err := Verify(e, ticket, o); !errors.Is(err, ErrIncomplete) {
		t.Fatal(err)
	}
}

func TestPostgresEvidenceCannotDowngrade(t *testing.T) {
	e, ticket, o, r := fixture()
	e.Profile = validation.PostgresProfile
	encode(t, o, r)
	if _, err := Verify(e, ticket, o); err == nil {
		t.Fatal("ordinary report accepted as postgres")
	}
	spec, _ := validation.ProfileSpec(e.Profile)
	r.Profile, r.Version, r.PostgresVersion = spec.Name, spec.Version, spec.PostgresVersion
	n := 0
	r.Checks = append(r.Checks, validation.Check{Name: "postgres-race", Status: "passed", ExitCode: &n, DiagnosticSHA256: digest(nil)})
	encode(t, o, r)
	if got, err := Verify(e, ticket, o); err != nil || !got.Passed || !r.Passed() {
		t.Fatalf("%+v %v", got, err)
	}
	ordinary := e
	ordinary.Profile = ""
	if _, err := Verify(ordinary, ticket, o); err == nil {
		t.Fatal("postgres evidence accepted for ordinary profile")
	}
	for name, mutate := range map[string]func(*validation.Report){
		"missing version": func(r *validation.Report) { r.PostgresVersion = "" },
		"wrong version":   func(r *validation.Report) { r.PostgresVersion = "170011" },
		"missing check":   func(r *validation.Report) { r.Checks = r.Checks[:4] },
		"wrong check":     func(r *validation.Report) { r.Checks[4].Name = "test" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := r
			bad.Checks = append([]validation.Check(nil), r.Checks...)
			mutate(&bad)
			encode(t, o, bad)
			if _, err := Verify(e, ticket, o); err == nil || bad.Passed() {
				t.Fatal("accepted incomplete postgres evidence")
			}
		})
	}
	r.Checks[4].Status = "failed"
	n = 1
	code := int32(1)
	o.ExitCode = &code
	o.State = v1.OperationState_OPERATION_STATE_FAILED
	encode(t, o, r)
	if got, err := Verify(e, ticket, o); err != nil || got.Passed {
		t.Fatalf("%+v %v", got, err)
	}
}
