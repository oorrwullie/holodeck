package lifecycle

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
)

type inventoryFake struct {
	*fake
	extra        []runtime.InventoryItem
	inventoryErr error
}

func (f *inventoryFake) Inventory(context.Context) ([]runtime.InventoryItem, error) {
	if f.inventoryErr != nil {
		return nil, f.inventoryErr
	}
	items := append([]runtime.InventoryItem{}, f.extra...)
	for _, o := range f.observations {
		items = append(items, runtime.InventoryItem{Identity: o.Identity, BackendID: o.BackendID})
	}
	return items, nil
}
func budgetService(t *testing.T) (*Service, *Ledger, *inventoryFake) {
	t.Helper()
	p, e := policy.New(policy.Config{
		Capacity: &policy.Capacity{MaxActive: 3, CPUMillicores: 3000, MemoryBytes: 2 << 30, DiskBytes: 3 << 30, PIDs: 256},
		Profiles: []policy.Profile{
			{ID: "standard-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("a", 64), CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024},
			{ID: "postgres-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("b", 64), CPUMillicores: 1000, MemoryBytes: 3 << 29, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024},
		},
		Capabilities: []policy.Capability{{Name: "go-test", ProfileID: "standard-v1"}, {Name: "go-postgres", ProfileID: "postgres-v1"}},
		Principals: []policy.Principal{
			{ID: "agent-one", CertificateSHA256: []string{strings.Repeat("a", 64)}, Grants: []policy.Grant{{Capability: "go-test", Actions: []policy.Action{policy.Provision, policy.Inspect, policy.Retire}}, {Capability: "go-postgres", Actions: []policy.Action{policy.Provision, policy.Inspect, policy.Retire}}}},
			{ID: "agent-two", CertificateSHA256: []string{strings.Repeat("b", 64)}, Grants: []policy.Grant{{Capability: "go-postgres", Actions: []policy.Action{policy.Provision, policy.Inspect, policy.Retire}}}},
		},
	})
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	l, e := Open(filepath.Join(dir, "ledger.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { l.Close() })
	f := &inventoryFake{fake: newFake()}
	s, e := New(l, p, map[string]runtime.Backend{"docker": f})
	if e != nil {
		t.Fatal(e)
	}
	return s, l, f
}
func TestAggregateAdmissionAndQuarantineReservation(t *testing.T) {
	s, _, f := budgetService(t)
	ctx := context.Background()
	a := one(t, s, "standard")
	if _, e := s.Provision(ctx, "agent-two", "go-postgres", "db"); !errors.Is(e, ErrCapacity) {
		t.Fatal(e)
	}
	if again := one(t, s, "standard"); again.Intent != a.Intent || f.creates != 1 {
		t.Fatal("retry consumed capacity")
	}
	obs := f.observations[a.Intent.Identity.SandboxID]
	obs.IsolationVerified = false
	f.observations[a.Intent.Identity.SandboxID] = obs
	if r, e := s.Inspect(ctx, "agent-one", a.Intent.Identity.SandboxID); e != nil || r.State != Quarantined {
		t.Fatal(r, e)
	}
	if _, e := s.Provision(ctx, "agent-two", "go-postgres", "db"); !errors.Is(e, ErrCapacity) {
		t.Fatal(e)
	}
	status, e := s.Status(ctx)
	if e != nil || status.Reserved.MemoryBytes != 1<<30 || status.States[Quarantined] != 1 || status.OverCapacity || !status.InventoryOK {
		t.Fatal(status, e)
	}
	if e := s.ReleaseQuarantine(ctx, a.Intent.Identity.SandboxID); e == nil {
		t.Fatal("released present resource")
	}
	delete(f.observations, a.Intent.Identity.SandboxID)
	if e := s.ReleaseQuarantine(ctx, a.Intent.Identity.SandboxID); e != nil {
		t.Fatal(e)
	}
	if f.deletes != 0 {
		t.Fatal("maintenance deleted runtime resource")
	}
	if r, e := s.Provision(ctx, "agent-two", "go-postgres", "db"); e != nil || r.State != Ready {
		t.Fatal(r, e)
	}
	if r, e := s.Provision(ctx, "agent-one", "go-test", "standard"); e != nil || r.State != Retired {
		t.Fatal("original identity not retained", r, e)
	}
}
func TestInventoryBlocksUnknownResourcesAndAmbiguousRelease(t *testing.T) {
	s, l, f := budgetService(t)
	ctx := context.Background()
	f.extra = []runtime.InventoryItem{{Identity: runtime.Identity{SandboxID: strings.Repeat("f", 32)}, BackendID: "orphan"}}
	if _, e := s.Provision(ctx, "agent-one", "go-test", "first"); !errors.Is(e, ErrInventory) {
		t.Fatal(e)
	}
	if e := s.Recover(ctx); !errors.Is(e, ErrInventory) {
		t.Fatal(e)
	}
	if status, e := s.Status(ctx); !errors.Is(e, ErrInventory) || status.InventoryOK {
		t.Fatal(status, e)
	}
	if f.creates != 0 || f.deletes != 0 {
		t.Fatal("unexpected runtime mutation")
	}
	f.extra = nil
	a := one(t, s, "first")
	f.extra = []runtime.InventoryItem{{Identity: a.Intent.Identity, BackendID: "replacement"}}
	if _, e := s.Provision(ctx, "agent-one", "go-test", "second"); !errors.Is(e, ErrInventory) {
		t.Fatal(e)
	}
	f.extra = nil
	f.inventoryErr = runtime.ErrUnavailable
	if _, e := s.Provision(ctx, "agent-one", "go-test", "second"); !errors.Is(e, runtime.ErrUnavailable) {
		t.Fatal(e)
	}
	f.inventoryErr = nil
	r := a
	r.State = Quarantined
	r.BackendID = ""
	if e := l.put(r); e != nil {
		t.Fatal(e)
	}
	delete(f.observations, a.Intent.Identity.SandboxID)
	if e := s.ReleaseQuarantine(ctx, a.Intent.Identity.SandboxID); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if f.deletes != 0 {
		t.Fatal("unexpected deletion")
	}
}
func TestDisposableLeaseReapsAndRetriesRetirement(t *testing.T) {
	s, l, f := budgetService(t)
	ctx := context.Background()
	r := one(t, s, "abandoned")
	if r.UnusedExpiresAt <= time.Now().Unix() || r.ExpiresAt != 0 {
		t.Fatal(r)
	}
	r.UnusedExpiresAt = time.Now().Add(-time.Second).Unix()
	if e := l.put(r); e != nil {
		t.Fatal(e)
	}
	if got, e := s.Inspect(ctx, "agent-one", r.Intent.Identity.SandboxID); e != nil || got.State != Retiring || f.deletes != 0 {
		t.Fatal(got, e)
	}
	f.inspectErr = runtime.ErrUnavailable
	if e := s.SweepExpired(ctx); !errors.Is(e, runtime.ErrUnavailable) {
		t.Fatal(e)
	}
	rs, e := l.records()
	if e != nil || rs[0].State != Retiring {
		t.Fatal(rs, e)
	}
	f.inspectErr = nil
	f.loseDelete = true
	if e := s.SweepExpired(ctx); !errors.Is(e, runtime.ErrUnavailable) {
		t.Fatal(e)
	}
	if e := s.SweepExpired(ctx); e != nil {
		t.Fatal(e)
	}
	if got, e := s.Inspect(ctx, "agent-one", r.Intent.Identity.SandboxID); e != nil || got.State != Retired || f.deletes != 1 {
		t.Fatal(got, e)
	}
	if status, e := s.Status(ctx); e != nil || status.Reserved.Active != 0 || status.Records != 1 {
		t.Fatal(status, e)
	}
}
func TestLegacyLeaseMigrationAndSaturation(t *testing.T) {
	s, l, _ := budgetService(t)
	ctx := context.Background()
	r := one(t, s, "legacy")
	r.UnusedExpiresAt = 0
	if e := l.put(r); e != nil {
		t.Fatal(e)
	}
	if e := s.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	got, e := s.Inspect(ctx, "agent-one", r.Intent.Identity.SandboxID)
	if e != nil || got.UnusedExpiresAt <= time.Now().Unix() {
		t.Fatal(got, e)
	}
	res := (Resources{MemoryBytes: math.MaxUint64}).add(r.Intent.Profile)
	if res.MemoryBytes != math.MaxUint64 || res.within(s.policy.Capacity()) {
		t.Fatal(res)
	}
}
