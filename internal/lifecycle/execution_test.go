package lifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
)

type executionFake struct {
	*fake
	run func(context.Context) (runtime.ExecutionResult, error)
}

func (f *executionFake) Execute(ctx context.Context, _ runtime.Intent, _ runtime.Observation, _ []string, _ []byte) (runtime.ExecutionResult, error) {
	return f.run(ctx)
}
func executionFixture(t *testing.T, run func(context.Context) (runtime.ExecutionResult, error)) (*Service, *Ledger, *fake, Record) {
	t.Helper()
	_, l, s, f := fixture(t)
	s.backends["docker"] = &executionFake{fake: f, run: run}
	s.EnableExecution()
	t.Cleanup(s.Close)
	return s, l, f, one(t, s, "one")
}
func executeOne(t *testing.T, s *Service, r Record) Operation {
	t.Helper()
	o, err := s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "execute", []string{"echo", "hello"}, nil)
	if err != nil || o.State != Running {
		t.Fatalf("%+v %v", o, err)
	}
	return o
}
func await(t *testing.T, s *Service, id string) Operation {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		o, e := s.GetOperation(ctx, "agent-one", id)
		if e != nil {
			t.Fatal(e)
		}
		if o.State != Running {
			return o
		}
		select {
		case <-ctx.Done():
			t.Fatal("ticket never completed")
		case <-time.After(5 * time.Millisecond):
		}
	}
}
func TestExecutionDurableBeforeRunAndOneShot(t *testing.T) {
	var l *Ledger
	release := make(chan struct{})
	started := make(chan struct{})
	s, ledger, f, r := executionFixture(t, func(ctx context.Context) (runtime.ExecutionResult, error) {
		rs, err := l.records()
		if err != nil || len(rs) != 1 || rs[0].State != Executing {
			t.Error("intent not persisted before execution")
		}
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return runtime.ExecutionResult{}, ctx.Err()
		}
		return runtime.ExecutionResult{Stdout: []byte(strings.Repeat("a", 800)), Stderr: []byte(strings.Repeat("b", 800)), ExitCode: 3}, nil
	})
	l = ledger
	o := executeOne(t, s, r)
	<-started
	if _, e := s.Retire(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "retire"); !errors.Is(e, ErrBusy) {
		t.Fatal(e)
	}
	same, e := s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "execute", []string{"echo", "hello"}, nil)
	if e != nil || same.ID != o.ID {
		t.Fatalf("%+v %v", same, e)
	}
	if _, e = s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "execute", []string{"other"}, nil); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if _, e = s.GetOperation(context.Background(), "agent-two", o.ID); !errors.Is(e, policy.ErrDenied) {
		t.Fatal(e)
	}
	if _, e = s.CancelOperation(context.Background(), "agent-two", o.ID); !errors.Is(e, policy.ErrDenied) {
		t.Fatal(e)
	}
	close(release)
	done := await(t, s, o.ID)
	if done.State != Failed || done.ExitCode == nil || *done.ExitCode != 3 || !done.Truncated || len(done.Stdout)+len(done.Stderr) != 1024 || f.deletes != 1 {
		t.Fatalf("%+v deletes=%d", done, f.deletes)
	}
	got, e := s.Inspect(context.Background(), "agent-one", r.Intent.Identity.SandboxID)
	if e != nil || got.State != Retired {
		t.Fatalf("%+v %v", got, e)
	}
	if _, e = s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "another", []string{"true"}, nil); !errors.Is(e, ErrBusy) {
		t.Fatal(e)
	}
	same, e = s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "execute", []string{"echo", "hello"}, nil)
	if e != nil || same.ID != o.ID || same.State != Failed {
		t.Fatalf("%+v %v", same, e)
	}
}
func TestCancelAndUncertainCleanup(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmed", true: "uncertain"}[uncertain], func(t *testing.T) {
			s, _, f, r := executionFixture(t, func(ctx context.Context) (runtime.ExecutionResult, error) {
				<-ctx.Done()
				return runtime.ExecutionResult{}, ctx.Err()
			})
			if uncertain {
				f.deleteErr = runtime.ErrUnavailable
			}
			o := executeOne(t, s, r)
			if _, e := s.CancelOperation(context.Background(), "agent-one", o.ID); e != nil {
				t.Fatal(e)
			}
			done := await(t, s, o.ID)
			want, rs := Cancelled, Retired
			if uncertain {
				want, rs = Uncertain, Quarantined
			}
			if done.State != want || done.ExitCode != nil {
				t.Fatalf("%+v", done)
			}
			got, e := s.Inspect(context.Background(), "agent-one", r.Intent.Identity.SandboxID)
			if e != nil || got.State != rs {
				t.Fatalf("%+v %v", got, e)
			}
		})
	}
}
func TestRecoveryNeverReplays(t *testing.T) {
	path, l, s, f := fixture(t)
	r := one(t, s, "one")
	r.State = Executing
	r.ExecutionID = newID()
	r.ExecutionKey = "execute"
	r.ExecutionHash = "hash"
	o := Operation{ID: r.ExecutionID, SandboxID: r.Intent.Identity.SandboxID, Generation: 1, State: Running}
	if e := l.putExecution(r, o); e != nil {
		t.Fatal(e)
	}
	l.Close()
	l2, s2 := openService(t, path, makePolicy(t, 1<<30), f)
	defer l2.Close()
	if e := s2.Recover(context.Background()); e != nil {
		t.Fatal(e)
	}
	got, e := l2.operation(o.ID)
	if e != nil || got.State != Uncertain || f.deletes != 1 {
		t.Fatalf("%+v %v", got, e)
	}
	gotR, e := s2.Inspect(context.Background(), "agent-one", r.Intent.Identity.SandboxID)
	if e != nil || gotR.State != Retired {
		t.Fatalf("%+v %v", gotR, e)
	}
}
func TestExecutionValidationAndTimeout(t *testing.T) {
	s, _, _, r := executionFixture(t, func(ctx context.Context) (runtime.ExecutionResult, error) {
		<-ctx.Done()
		return runtime.ExecutionResult{}, ctx.Err()
	})
	for _, argv := range [][]string{nil, {""}, {"\x00"}, {"a", strings.Repeat("x", 8193)}} {
		if _, e := s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "one", argv, nil); !errors.Is(e, ErrInvalid) {
			t.Fatal(e)
		}
	}
	if _, e := s.Execute(context.Background(), "agent-one", r.Intent.Identity.SandboxID, 1, "one", []string{"true"}, make([]byte, runtime.MaxInputBytes+1)); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	// Exercise deadline semantics without waiting for a full production profile.
	o := Operation{ID: newID(), SandboxID: r.Intent.Identity.SandboxID, Generation: 1, State: Running}
	r.State = Executing
	r.ExecutionID = o.ID
	r.ExecutionKey = "timeout"
	r.ExecutionHash = "hash"
	if e := s.ledger.putExecution(r, o); e != nil {
		t.Fatal(e)
	}
	ctx, c := context.WithTimeout(context.Background(), time.Millisecond)
	f := s.backends["docker"].(*executionFake)
	obs, e := f.Inspect(context.Background(), r.Intent, r.BackendID)
	if e != nil {
		t.Fatal(e)
	}
	s.workers.Add(1)
	s.runExecution(ctx, c, r, o, obs, f, []string{"true"}, nil)
	done := await(t, s, o.ID)
	if done.State != TimedOut {
		t.Fatalf("%+v", done)
	}
}
func TestInputIdempotency(t *testing.T) {
	s, _, _, r := executionFixture(t, func(ctx context.Context) (runtime.ExecutionResult, error) { return runtime.ExecutionResult{}, nil })
	id := r.Intent.Identity.SandboxID
	first, e := s.Execute(context.Background(), "agent-one", id, 1, "input", []string{"true"}, []byte("first"))
	if e != nil {
		t.Fatal(e)
	}
	again, e := s.Execute(context.Background(), "agent-one", id, 1, "input", []string{"true"}, []byte("first"))
	if e != nil || again.ID != first.ID {
		t.Fatalf("%+v %v", again, e)
	}
	if _, e = s.Execute(context.Background(), "agent-one", id, 1, "input", []string{"true"}, []byte("second")); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if done := await(t, s, first.ID); done.State != Succeeded {
		t.Fatalf("%+v", done)
	}
}
func TestFixedValidationCommand(t *testing.T) {
	_, l, s, f := fixture(t)
	s.policy = makeFixedPolicy(t, 1<<30, "/holodeck-go-validate")
	s.backends["docker"] = &executionFake{fake: f, run: func(context.Context) (runtime.ExecutionResult, error) { return runtime.ExecutionResult{}, nil }}
	s.EnableExecution()
	t.Cleanup(s.Close)
	r := one(t, s, "one")
	id := r.Intent.Identity.SandboxID
	for _, argv := range [][]string{{"/bin/sh"}, {"holodeck-go-validate"}, {"/holodeck-go-validate", "extra"}} {
		if _, e := s.Execute(context.Background(), "agent-one", id, 1, "job", argv, nil); !errors.Is(e, policy.ErrDenied) {
			t.Fatal(e)
		}
	}
	rs, e := l.records()
	if e != nil || rs[0].State != Ready {
		t.Fatalf("%+v %v", rs, e)
	}
	o, e := s.Execute(context.Background(), "agent-one", id, 1, "job", []string{"/holodeck-go-validate"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if got := await(t, s, o.ID); got.State != Succeeded {
		t.Fatalf("%+v", got)
	}
}
