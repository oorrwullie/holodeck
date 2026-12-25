package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
	bolt "go.etcd.io/bbolt"
)

func workspaceService(t *testing.T, run func(context.Context) (runtime.ExecutionResult, error)) (string, *Ledger, *Service, *fake) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.db")
	f := newFake()
	l, s := openService(t, path, makeModePolicy(t, 1<<30, "", 600), f)
	s.backends["docker"] = &executionFake{fake: f, run: run}
	s.EnableExecution()
	s.EnableWorkspaces()
	t.Cleanup(func() { s.Close(); l.Close() })
	return path, l, s, f
}
func workspaceRun(t *testing.T, s *Service, r Record, key string, args ...string) Operation {
	t.Helper()
	o, e := s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, key, args, nil)
	if e != nil {
		t.Fatal(e)
	}
	return o
}
func TestWorkspaceRepeatedTicketsAndRecovery(t *testing.T) {
	var calls atomic.Int32
	run := func(context.Context) (runtime.ExecutionResult, error) {
		return runtime.ExecutionResult{ExitCode: calls.Add(1) - 1}, nil
	}
	path, l, s, f := workspaceService(t, run)
	r := one(t, s, "project")
	if r.ExpiresAt <= time.Now().Unix() || r.RunEpoch == "" {
		t.Fatal(r)
	}
	a := workspaceRun(t, s, r, "first", "write")
	if done := await(t, s, a.ID); done.State != Succeeded {
		t.Fatal(done)
	}
	b := workspaceRun(t, s, r, "second", "read")
	if done := await(t, s, b.ID); done.State != Failed {
		t.Fatal(done)
	}
	if again := workspaceRun(t, s, r, "first", "write"); again.ID != a.ID || again.State != Succeeded {
		t.Fatal(again)
	}
	if calls.Load() != 2 || f.creates != 1 || f.deletes != 0 {
		t.Fatal("workspace recreated or replayed")
	}
	ctx := context.Background()
	if old, e := s.CancelOperation(ctx, "agent-one", a.ID); e != nil || old.State != Succeeded {
		t.Fatal(old, e)
	}
	if _, e := s.GetOperation(ctx, "agent-two", a.ID); !errors.Is(e, policy.ErrDenied) {
		t.Fatal(e)
	}
	if _, e := s.Execute(ctx, "agent-one", r.Intent.Identity.SandboxID, 1, "first", []string{"changed"}, nil); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	other := one(t, s, "other")
	if _, e := s.Execute(ctx, "agent-one", other.Intent.Identity.SandboxID, 1, "first", []string{"write"}, nil); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	s.Close()
	l.Close()
	l2, s2 := openService(t, path, makeModePolicy(t, 1<<30, "", 600), f)
	defer l2.Close()
	defer s2.Close()
	s2.backends["docker"] = &executionFake{fake: f, run: run}
	s2.EnableExecution()
	s2.EnableWorkspaces()
	if e := s2.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	if got := one(t, s2, "project"); got.Intent != r.Intent || got.ExpiresAt != r.ExpiresAt || got.RunEpoch != r.RunEpoch {
		t.Fatal(got)
	}
	c := workspaceRun(t, s2, r, "third", "test")
	if done := await(t, s2, c.ID); done.State != Failed {
		t.Fatal(done)
	}
	if old, e := s2.GetOperation(ctx, "agent-one", a.ID); e != nil || old.State != Succeeded {
		t.Fatal(old, e)
	}
	if calls.Load() != 3 || f.creates != 2 || f.deletes != 0 {
		t.Fatal("unexpected runtime action")
	}
	if retired, e := s2.Retire(ctx, "agent-one", r.Intent.Identity.SandboxID, 1, "retire"); e != nil || retired.State != Retired {
		t.Fatal(retired, e)
	}
	if old := workspaceRun(t, s2, r, "first", "write"); old.ID != a.ID {
		t.Fatal(old)
	}
}
func TestWorkspaceOptInAndSerialExecution(t *testing.T) {
	started := make(chan struct{})
	_, _, s, f := workspaceService(t, func(ctx context.Context) (runtime.ExecutionResult, error) {
		close(started)
		<-ctx.Done()
		return runtime.ExecutionResult{}, ctx.Err()
	})
	s.workspaceEnabled = false
	if _, e := s.Provision(context.Background(), "agent-one", "go-test", "disabled"); !errors.Is(e, ErrDisabled) {
		t.Fatal(e)
	}
	s.EnableWorkspaces()
	r := one(t, s, "project")
	o := workspaceRun(t, s, r, "first", "sleep")
	<-started
	ctx := context.Background()
	if _, e := s.Execute(ctx, "agent-one", r.Intent.Identity.SandboxID, 1, "other", []string{"true"}, nil); !errors.Is(e, ErrBusy) {
		t.Fatal(e)
	}
	if _, e := s.CancelOperation(ctx, "agent-one", o.ID); e != nil {
		t.Fatal(e)
	}
	if got := await(t, s, o.ID); got.State != Cancelled || got.ExitCode != nil {
		t.Fatal(got)
	}
	if f.deletes != 1 {
		t.Fatal("cancel did not destroy workspace")
	}
	if got, e := s.Inspect(ctx, "agent-one", r.Intent.Identity.SandboxID); e != nil || got.State != Retired {
		t.Fatal(got, e)
	}
}
func TestWorkspaceExpiryAndCapacity(t *testing.T) {
	_, l, s, f := workspaceService(t, func(context.Context) (runtime.ExecutionResult, error) { return runtime.ExecutionResult{}, nil })
	r := one(t, s, "project")
	r.ExecutionCount = maxWorkspaceOperations
	if e := l.put(r); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if _, e := s.Execute(ctx, "agent-one", r.Intent.Identity.SandboxID, 1, "full", []string{"true"}, nil); !errors.Is(e, ErrCapacity) {
		t.Fatal(e)
	}
	r.ExpiresAt = time.Now().Add(-time.Second).Unix()
	if e := l.put(r); e != nil {
		t.Fatal(e)
	}
	if got, e := s.Inspect(ctx, "agent-one", r.Intent.Identity.SandboxID); e != nil || got.State != Retiring || f.deletes != 0 {
		t.Fatal(got, e)
	}
	if e := s.SweepExpired(ctx); e != nil {
		t.Fatal(e)
	}
	if got, e := s.Inspect(ctx, "agent-one", r.Intent.Identity.SandboxID); e != nil || got.State != Retired || f.deletes != 1 {
		t.Fatal(got, e)
	}
}
func TestWorkspaceUnexpectedIncarnationAndActiveRecovery(t *testing.T) {
	t.Run("incarnation", func(t *testing.T) {
		_, _, s, f := workspaceService(t, func(context.Context) (runtime.ExecutionResult, error) { return runtime.ExecutionResult{}, nil })
		r := one(t, s, "project")
		obs := f.observations[r.Intent.Identity.SandboxID]
		obs.RunEpoch = "restarted"
		f.observations[r.Intent.Identity.SandboxID] = obs
		if got, e := s.Inspect(context.Background(), "agent-one", r.Intent.Identity.SandboxID); e != nil || got.State != Quarantined || f.deletes != 0 {
			t.Fatal(got, e)
		}
	})
	t.Run("active recovery", func(t *testing.T) {
		path, l, s, f := workspaceService(t, func(context.Context) (runtime.ExecutionResult, error) {
			t.Error("unexpected replay")
			return runtime.ExecutionResult{}, nil
		})
		r := one(t, s, "project")
		r.State = Executing
		r.ExecutionID = newID()
		r.ExecutionKey = "step"
		r.ExecutionHash = "hash"
		o := Operation{ID: r.ExecutionID, SandboxID: r.Intent.Identity.SandboxID, Generation: 1, State: Running}
		if e := l.putExecution(r, o); e != nil {
			t.Fatal(e)
		}
		s.Close()
		l.Close()
		l2, s2 := openService(t, path, makeModePolicy(t, 1<<30, "", 600), f)
		defer l2.Close()
		s2.EnableExecution()
		s2.EnableWorkspaces()
		if e := s2.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		if got, e := s2.GetOperation(context.Background(), "agent-one", o.ID); e != nil || got.State != Uncertain || f.deletes != 1 {
			t.Fatal(got, e)
		}
	})
}
func TestLegacyExecutionKeyWithoutIndex(t *testing.T) {
	s, l, _, r := executionFixture(t, func(context.Context) (runtime.ExecutionResult, error) { return runtime.ExecutionResult{}, nil })
	o := executeOne(t, s, r)
	await(t, s, o.ID)
	// Simulate a completed record written before the key index existed.
	if e := l.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(executionKeyBucket).Delete(executionKey("agent-one", "execute"))
	}); e != nil {
		t.Fatal(e)
	}
	got, e := s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "execute", []string{"echo", "hello"}, nil)
	if e != nil || got.ID != o.ID || got.State != Succeeded {
		t.Fatal(got, e)
	}
}
