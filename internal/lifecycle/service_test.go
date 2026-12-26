package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
)

type fake struct {
	observations                               map[string]runtime.Observation
	creates, starts, deletes                   int
	inspectErr, createErr, startErr, deleteErr error
	loseCreate, loseDelete                     bool
	beforeCreate, beforeStart, beforeDelete    func(runtime.Intent)
}

func newFake() *fake { return &fake{observations: map[string]runtime.Observation{}} }
func (f *fake) Inspect(_ context.Context, i runtime.Intent, expected string) (runtime.Observation, error) {
	if f.inspectErr != nil {
		return runtime.Observation{}, f.inspectErr
	}
	o, ok := f.observations[i.Identity.SandboxID]
	if !ok {
		return runtime.Observation{}, runtime.ErrNotFound
	}
	if expected != "" && expected != o.BackendID {
		return runtime.Observation{}, runtime.ErrOwnershipMismatch
	}
	return o, nil
}
func (f *fake) Create(_ context.Context, i runtime.Intent) (runtime.Observation, error) {
	f.creates++
	if f.beforeCreate != nil {
		f.beforeCreate(i)
	}
	if f.createErr != nil {
		return runtime.Observation{}, f.createErr
	}
	o := runtime.Observation{Identity: i.Identity, Profile: i.Profile, BackendID: "backend-" + i.Identity.SandboxID, IsolationVerified: true}
	f.observations[i.Identity.SandboxID] = o
	if f.loseCreate {
		return runtime.Observation{}, runtime.ErrUnavailable
	}
	return o, nil
}
func (f *fake) Start(_ context.Context, i runtime.Intent, o runtime.Observation) (runtime.Observation, error) {
	f.starts++
	if f.beforeStart != nil {
		f.beforeStart(i)
	}
	if f.startErr != nil {
		return runtime.Observation{}, f.startErr
	}
	o.Ready = true
	if i.Profile.WorkspaceTTLSeconds != 0 {
		o.RunEpoch = "test-incarnation"
	}
	f.observations[i.Identity.SandboxID] = o
	return o, nil
}
func (f *fake) Retire(_ context.Context, i runtime.Intent, o runtime.Observation) error {
	f.deletes++
	if f.beforeDelete != nil {
		f.beforeDelete(i)
	}
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.observations, i.Identity.SandboxID)
	if f.loseDelete {
		return runtime.ErrUnavailable
	}
	return nil
}
func makePolicy(t *testing.T, mem uint64) *policy.Policy { return makeFixedPolicy(t, mem, "") }
func makeFixedPolicy(t *testing.T, mem uint64, fixed string) *policy.Policy {
	t.Helper()
	return makeModePolicy(t, mem, fixed, 0)
}
func makeModePolicy(t *testing.T, mem uint64, fixed string, ttl uint32) *policy.Policy {
	t.Helper()
	p, err := policy.New(policy.Config{Capacity: &policy.Capacity{MaxActive: 8, CPUMillicores: 8000, MemoryBytes: 8 << 30, DiskBytes: 8 << 30, PIDs: 512}, Profiles: []policy.Profile{{ID: "test-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("a", 64), CPUMillicores: 1000, MemoryBytes: mem, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024, FixedCommand: fixed, WorkspaceTTLSeconds: ttl}},
		Capabilities: []policy.Capability{{Name: "go-test", ProfileID: "test-v1"}, {Name: "other-test", ProfileID: "test-v1"}},
		Principals:   []policy.Principal{{ID: "agent-one", CertificateSHA256: []string{strings.Repeat("a", 64)}, Grants: []policy.Grant{{Capability: "go-test", Actions: []policy.Action{policy.Provision, policy.Inspect, policy.Retire, policy.Execute, policy.GetOperation, policy.CancelOperation}}, {Capability: "other-test", Actions: []policy.Action{policy.Provision}}}}, {ID: "agent-two", CertificateSHA256: []string{strings.Repeat("b", 64)}, Grants: []policy.Grant{{Capability: "go-test", Actions: []policy.Action{policy.Provision, policy.Inspect, policy.Retire, policy.Execute, policy.GetOperation, policy.CancelOperation}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func openService(t *testing.T, path string, p *policy.Policy, f *fake) (*Ledger, *Service) {
	t.Helper()
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(l, p, map[string]runtime.Backend{"docker": f})
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	return l, s
}
func fixture(t *testing.T) (string, *Ledger, *Service, *fake) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.db")
	f := newFake()
	l, s := openService(t, path, makePolicy(t, 1<<30), f)
	t.Cleanup(func() { l.Close() })
	return path, l, s, f
}
func one(t *testing.T, s *Service, key string) Record {
	t.Helper()
	r, err := s.Provision(context.Background(), "agent-one", "go-test", key)
	if err != nil || r.State != Ready {
		t.Fatalf("provision: %+v %v", r, err)
	}
	return r
}
func TestDurableIntentAndIdempotency(t *testing.T) {
	path, l, s, f := fixture(t)
	ctx := context.Background()
	f.beforeCreate = func(i runtime.Intent) {
		rs, e := l.records()
		if e != nil || len(rs) != 1 || rs[0].Intent != i || !rs[0].CreateAttempted || rs[0].State != Provisioning {
			t.Fatalf("intent not durable %+v %v", rs, e)
		}
	}
	f.beforeStart = func(i runtime.Intent) {
		rs, e := l.records()
		if e != nil || rs[0].BackendID == "" || rs[0].State != Provisioning {
			t.Fatalf("stable ID not durable %+v %v", rs, e)
		}
	}
	r := one(t, s, "one")
	id := r.Intent.Identity.SandboxID
	if second := one(t, s, "one"); second.Intent != r.Intent || f.creates != 1 || f.starts != 1 {
		t.Fatal("duplicate create")
	}
	if _, err := s.Provision(ctx, "agent-one", "other-test", "one"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.Inspect(ctx, "agent-two", id); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := s.Retire(ctx, "agent-two", id, 1, "retire"); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := s.Retire(ctx, "agent-one", id, 2, "retire"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	f.beforeDelete = func(i runtime.Intent) {
		rs, e := l.records()
		if e != nil || rs[0].State != Retiring || rs[0].RetireKey != "retire" || rs[0].BackendID == "" {
			t.Fatalf("retire not durable %+v %v", rs, e)
		}
	}
	got, err := s.Retire(ctx, "agent-one", id, 1, "retire")
	if err != nil || got.State != Retired {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = s.Retire(ctx, "agent-one", id, 1, "retire")
	if err != nil || got.State != Retired || f.deletes != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	l.Close()
	l2, s2 := openService(t, path, makePolicy(t, 1<<30), f)
	defer l2.Close()
	if err := s2.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = s2.Provision(ctx, "agent-one", "go-test", "one")
	if err != nil || got.State != Retired || got.Intent != r.Intent || f.creates != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}
func TestRecoveryAfterLostResponses(t *testing.T) {
	path, l, s, f := fixture(t)
	ctx := context.Background()
	f.loseCreate = true
	if _, err := s.Provision(ctx, "agent-one", "go-test", "one"); !errors.Is(err, runtime.ErrUnavailable) {
		t.Fatal(err)
	}
	l.Close()
	l2, s2 := openService(t, path, makePolicy(t, 1<<30), f)
	defer l2.Close()
	if err := s2.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	r := one(t, s2, "one")
	if f.creates != 1 || f.starts != 1 {
		t.Fatal("recreated container")
	}
	f.loseDelete = true
	if _, err := s2.Retire(ctx, "agent-one", r.Intent.Identity.SandboxID, 1, "retire"); !errors.Is(err, runtime.ErrUnavailable) {
		t.Fatal(err)
	}
	l2.Close()
	l3, s3 := openService(t, path, makePolicy(t, 1<<30), f)
	defer l3.Close()
	if err := s3.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s3.Inspect(ctx, "agent-one", r.Intent.Identity.SandboxID)
	if err != nil || got.State != Retired || f.deletes != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}
func TestAbsentAfterAmbiguousCreateIsQuarantined(t *testing.T) {
	_, _, s, f := fixture(t)
	ctx := context.Background()
	f.createErr = runtime.ErrUnavailable
	if _, err := s.Provision(ctx, "agent-one", "go-test", "one"); !errors.Is(err, runtime.ErrUnavailable) {
		t.Fatal(err)
	}
	f.createErr = nil
	r, err := s.Provision(ctx, "agent-one", "go-test", "one")
	if err != nil || r.State != Quarantined || f.creates != 1 {
		t.Fatalf("%+v %v", r, err)
	}
}
func TestDriftAndUnavailable(t *testing.T) {
	for _, drift := range []string{"owner", "profile", "isolation", "replacement", "missing", "stopped", "unavailable"} {
		t.Run(drift, func(t *testing.T) {
			_, _, s, f := fixture(t)
			ctx := context.Background()
			r := one(t, s, "one")
			id := r.Intent.Identity.SandboxID
			o := f.observations[id]
			switch drift {
			case "owner":
				o.Identity.Owner = "other"
			case "profile":
				o.Profile.MemoryBytes++
			case "isolation":
				o.IsolationVerified = false
			case "replacement":
				o.BackendID = "replacement"
			case "stopped":
				o.Ready = false
			case "unavailable":
				f.inspectErr = runtime.ErrUnavailable
			}
			f.observations[id] = o
			if drift == "missing" {
				delete(f.observations, id)
			}
			got, err := s.Inspect(ctx, "agent-one", id)
			if drift == "unavailable" {
				if !errors.Is(err, runtime.ErrUnavailable) {
					t.Fatal(err)
				}
				f.inspectErr = nil
				got, err = s.Inspect(ctx, "agent-one", id)
				if err != nil || got.State != Ready {
					t.Fatalf("%+v %v", got, err)
				}
				return
			}
			if err != nil || got.State != Quarantined {
				t.Fatalf("%+v %v", got, err)
			}
			got, err = s.Retire(ctx, "agent-one", id, 1, "retire")
			if err != nil || got.State != Quarantined || f.deletes != 0 {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}
func TestChangedProfileQuarantinesOnRecovery(t *testing.T) {
	path, l, s, f := fixture(t)
	one(t, s, "one")
	l.Close()
	l2, s2 := openService(t, path, makePolicy(t, 2<<30), f)
	defer l2.Close()
	if err := s2.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	rs, err := l2.records()
	if err != nil || rs[0].State != Quarantined || f.creates != 1 || f.deletes != 0 {
		t.Fatalf("%+v %v", rs, err)
	}
}
func TestConcurrentProvisionAndCapacity(t *testing.T) {
	_, _, s, f := fixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			r, err := s.Provision(ctx, "agent-one", "go-test", "same")
			if err != nil || r.State != Ready {
				t.Errorf("%+v %v", r, err)
			}
		})
	}
	wg.Wait()
	if f.creates != 1 {
		t.Fatal(f.creates)
	}
	for n := 1; n < maxActive; n++ {
		one(t, s, fmt.Sprintf("key%d", n))
	}
	if _, err := s.Provision(ctx, "agent-one", "go-test", "overflow"); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
}
func TestLedgerExclusiveAndPrivate(t *testing.T) {
	path, _, _, _ := fixture(t)
	if l, err := Open(path); err == nil {
		l.Close()
		t.Fatal("second ledger opened")
	}
	if err := os.Chmod(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if l, err := Open(path); err == nil {
		l.Close()
		t.Fatal("public state directory accepted")
	}
}
