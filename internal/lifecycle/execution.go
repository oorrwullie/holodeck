package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
)

type OperationState string

const (
	Running   OperationState = "running"
	Succeeded OperationState = "succeeded"
	Failed    OperationState = "failed"
	Cancelled OperationState = "cancelled"
	TimedOut  OperationState = "timed_out"
	Uncertain OperationState = "uncertain"
)

type Operation struct {
	ID, SandboxID           string
	Generation              uint64
	State                   OperationState
	CancelRequested         bool
	ExitCode                *int32
	Stdout, Stderr          []byte
	Truncated               bool
	RequestKey, RequestHash string
}

// EnableExecution is startup-only. Explicit opt-in permits disposable execution. Reusable workspaces require an additional opt-in.
func (s *Service) EnableExecution()       { s.executionEnabled = true }
func (s *Service) ExecutionEnabled() bool { return s != nil && s.executionEnabled }
func validArgv(argv []string) bool {
	if len(argv) == 0 || len(argv) > 128 || argv[0] == "" {
		return false
	}
	total := 0
	for _, a := range argv {
		total += len(a)
		if len(a) > 8192 || total > 32768 || !utf8.ValidString(a) || strings.ContainsRune(a, 0) {
			return false
		}
	}
	return true
}
func (s *Service) Execute(ctx context.Context, owner, id string, generation uint64, key string, argv []string, stdin []byte) (Operation, error) {
	if !s.executionEnabled {
		return Operation{}, ErrDisabled
	}
	if !validID(id) || generation == 0 || !validKey(key) || !validArgv(argv) || len(stdin) > runtime.MaxInputBytes {
		return Operation{}, ErrInvalid
	}
	data, _ := json.Marshal(argv)
	if len(stdin) > 0 {
		data, _ = json.Marshal(struct {
			Argv  []string
			Stdin []byte
		}{argv, stdin})
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	if err := s.lock(ctx); err != nil {
		return Operation{}, err
	}
	defer s.unlock()
	if err := ctx.Err(); err != nil {
		return Operation{}, err
	}
	if s.closing {
		return Operation{}, runtime.ErrUnavailable
	}
	records, err := s.ledger.records()
	if err != nil {
		return Operation{}, err
	}
	r, err := s.find(owner, id, records, policy.Execute)
	if err != nil {
		return Operation{}, err
	}
	if fixed := r.Intent.Profile.FixedCommand; fixed != "" && (len(argv) != 1 || argv[0] != fixed) {
		return Operation{}, policy.ErrDenied
	}
	if generation != r.Intent.Identity.Generation {
		return Operation{}, ErrConflict
	}
	// Durable index includes all historical workspace tickets. The scan is a
	// compatibility fallback for pre-index disposable ledgers.
	previous, err := s.ledger.byExecutionKey(owner, key)
	if err != nil {
		return Operation{}, err
	}
	if previous != "" {
		o, err := s.ledger.operation(previous)
		if err != nil {
			return Operation{}, err
		}
		if o.SandboxID != id || o.Generation != generation || o.RequestKey != key || o.RequestHash != hash {
			return Operation{}, ErrConflict
		}
		return o, nil
	}
	for _, other := range records {
		if other.Intent.Identity.Owner == owner && other.ExecutionKey == key {
			if other.Intent.Identity.SandboxID != id || other.ExecutionHash != hash {
				return Operation{}, ErrConflict
			}
			return s.ledger.operation(other.ExecutionID)
		}
	}
	if r.Intent.Profile.WorkspaceTTLSeconds != 0 && !s.WorkspaceEnabled() {
		return Operation{}, ErrDisabled
	}
	if r.expired(time.Now()) || r.State != Ready || (r.Intent.Profile.WorkspaceTTLSeconds == 0 && r.ExecutionID != "") {
		return Operation{}, ErrBusy
	}
	if r.Intent.Profile.WorkspaceTTLSeconds != 0 && r.ExecutionCount >= maxWorkspaceOperations {
		return Operation{}, ErrCapacity
	}
	if err := s.checkInventory(ctx, records); err != nil {
		return Operation{}, err
	}
	b := s.backends[r.Intent.Profile.Runtime]
	executor, ok := b.(runtime.Executor)
	if !ok {
		return Operation{}, ErrDisabled
	}
	obs, err := b.Inspect(ctx, r.Intent, r.BackendID)
	if unsafeObservation(err) || errors.Is(err, runtime.ErrNotFound) || (err == nil && (runtime.Verify(r.Intent, obs) != nil || obs.BackendID != r.BackendID || !obs.Ready || !r.sameEpoch(obs))) {
		if _, e := s.save(r, Quarantined); e != nil {
			return Operation{}, e
		}
		return Operation{}, ErrBusy
	}
	if err != nil {
		return Operation{}, err
	}
	if err := ctx.Err(); err != nil {
		return Operation{}, err
	}
	if r.expired(time.Now()) {
		return Operation{}, ErrBusy
	}
	o := Operation{ID: newID(), SandboxID: id, Generation: generation, State: Running}
	r.State = Executing
	r.ExecutionID = o.ID
	r.ExecutionKey = key
	r.ExecutionHash = hash
	r.ExecutionCount++
	if err = s.ledger.putExecution(r, o); err != nil {
		return Operation{}, err
	}
	// The RPC lifetime is not the execution lifetime. Persist before starting.
	deadline := time.Now().Add(time.Duration(r.Intent.Profile.MaxExecutionSeconds) * time.Second)
	if r.ExpiresAt != 0 {
		deadline = minTime(deadline, time.Unix(r.ExpiresAt, 0))
	}
	runCtx, cancel := context.WithDeadline(context.Background(), deadline)
	s.cancellations[o.ID] = cancel
	s.workers.Add(1)
	go s.runExecution(runCtx, cancel, r, o, obs, executor, append([]string(nil), argv...), append([]byte(nil), stdin...))
	return o, nil
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func (s *Service) runExecution(ctx context.Context, cancel context.CancelFunc, r Record, o Operation, obs runtime.Observation, e runtime.Executor, argv []string, stdin []byte) {
	defer s.workers.Done()
	defer cancel()
	result, err := e.Execute(ctx, r.Intent, obs, argv, stdin)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		o.State = TimedOut
	case errors.Is(ctx.Err(), context.Canceled):
		o.State = Cancelled
	case err != nil:
		o.State = Uncertain
	default:
		o.State = Succeeded
		if result.ExitCode != 0 {
			o.State = Failed
		}
		o.ExitCode = &result.ExitCode
	}
	// Enforce the aggregate storage bound independently of the adapter.
	limit := int(r.Intent.Profile.MaxOutputBytes)
	n := min(limit, len(result.Stdout))
	o.Stdout = append([]byte(nil), result.Stdout[:n]...)
	m := min(limit-n, len(result.Stderr))
	o.Stderr = append([]byte(nil), result.Stderr[:m]...)
	o.Truncated = result.Truncated || n < len(result.Stdout) || m < len(result.Stderr)
	// A complete normal workspace invocation may retain the sandbox, including
	// a nonzero exit. Background processes remain inside this same isolated
	// workspace; only one control-plane invocation at a time is accepted.
	if r.Intent.Profile.WorkspaceTTLSeconds != 0 && (o.State == Succeeded || o.State == Failed) {
		verifyCtx, stop := context.WithTimeout(context.Background(), 15*time.Second)
		current, verifyErr := s.backends[r.Intent.Profile.Runtime].Inspect(verifyCtx, r.Intent, r.BackendID)
		stop()
		if verifyErr == nil && runtime.Verify(r.Intent, current) == nil && current.BackendID == r.BackendID && current.Ready && r.sameEpoch(current) {
			_ = s.lock(context.Background())
			latest, loadErr := s.ledger.operation(o.ID)
			if loadErr == nil && !latest.CancelRequested && !r.expired(time.Now()) && !s.closing && ctx.Err() == nil {
				r.State = Ready
				if err := s.ledger.putExecution(r, o); err != nil {
					log.Printf("Holodeck: workspace finalization failed for %s; restart required", o.ID)
				}
				delete(s.cancellations, o.ID)
				s.unlock()
				return
			}
			s.unlock()
		} else {
			o.State = Uncertain
			o.ExitCode = nil
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			o.State = Cancelled
			o.ExitCode = nil
		} else if errors.Is(ctx.Err(), context.DeadlineExceeded) || r.expired(time.Now()) {
			o.State = TimedOut
			o.ExitCode = nil
		}
		if o.State == Succeeded || o.State == Failed {
			o.State = Uncertain
			o.ExitCode = nil
		}
	}
	// Cleanup is independent of the cancelled execution context. No caller can
	// claim cancellation/success until exact owned sandbox absence is established.
	cleanup, c := context.WithTimeout(context.Background(), 45*time.Second)
	defer c()
	absent := s.cleanupExecution(cleanup, r)
	// While running, other lifecycle operations may read but cannot mutate this record.
	if err := s.lock(context.Background()); err != nil {
		return
	}
	defer s.unlock()
	delete(s.cancellations, o.ID)
	latest, err := s.ledger.operation(o.ID)
	if err != nil {
		log.Printf("Holodeck: could not load execution ticket %s for finalization", o.ID)
		return
	}
	if absent {
		r.State = Retired
		if latest.CancelRequested {
			o.State = Cancelled
			o.ExitCode = nil
		}
	} else {
		r.State = Quarantined
		o.State = Uncertain
		o.ExitCode = nil
	}
	o.CancelRequested = latest.CancelRequested
	// If the commit fails, the durable running ticket remains fenced; startup
	// recovery cleans it without replay. No successful outcome is fabricated.
	if err := s.ledger.putExecution(r, o); err != nil {
		log.Printf("Holodeck: could not finalize execution ticket %s; restart reconciliation required", o.ID)
	}
}
func (s *Service) cleanupExecution(ctx context.Context, r Record) bool {
	b := s.backends[r.Intent.Profile.Runtime]
	if b == nil || r.BackendID == "" {
		return false
	}
	obs, err := b.Inspect(ctx, r.Intent, r.BackendID)
	if errors.Is(err, runtime.ErrNotFound) {
		return true
	}
	if err != nil || runtime.Verify(r.Intent, obs) != nil || obs.BackendID != r.BackendID {
		return false
	}
	// Force removal of exactly this owned container also kills descendants.
	err = b.Retire(ctx, r.Intent, obs)
	if unsafeObservation(err) {
		return false
	}
	_, err = b.Inspect(ctx, r.Intent, r.BackendID)
	return errors.Is(err, runtime.ErrNotFound)
}
func (s *Service) recoverExecution(ctx context.Context, r Record) error {
	o, err := s.ledger.operation(r.ExecutionID)
	if err != nil {
		return err
	}
	if o.SandboxID != r.Intent.Identity.SandboxID || o.Generation != r.Intent.Identity.Generation || o.State != Running {
		return ErrInvalid
	}
	// Never replay a command, even if the supervisor crashed before starting it.
	o.State = Uncertain
	o.ExitCode = nil
	if s.cleanupExecution(ctx, r) {
		r.State = Retired
	} else {
		r.State = Quarantined
	}
	return s.ledger.putExecution(r, o)
}
func (s *Service) findOperation(owner, id string, action policy.Action) (Record, Operation, error) {
	o, err := s.ledger.operation(id)
	if err != nil {
		return Record{}, Operation{}, err
	}
	records, err := s.ledger.records()
	if err != nil {
		return Record{}, Operation{}, err
	}
	r, err := s.find(owner, o.SandboxID, records, action)
	if err != nil {
		return Record{}, Operation{}, err
	}
	if r.Intent.Identity.Generation != o.Generation {
		return Record{}, Operation{}, ErrInvalid
	}
	if r.ExecutionID != o.ID {
		// Historical reusable ticket: require exact principal-scoped index and
		// a terminal state; an old running ticket can never be cancelled.
		if r.Intent.Profile.WorkspaceTTLSeconds == 0 || o.State == Running || !validKey(o.RequestKey) {
			return Record{}, Operation{}, ErrInvalid
		}
		indexed, err := s.ledger.byExecutionKey(owner, o.RequestKey)
		if err != nil || indexed != o.ID {
			return Record{}, Operation{}, ErrInvalid
		}
	}
	if o.State == Running && r.State != Executing {
		return Record{}, Operation{}, ErrInvalid
	}
	return r, o, nil
}
func (s *Service) GetOperation(ctx context.Context, owner, id string) (Operation, error) {
	if !s.executionEnabled {
		return Operation{}, ErrDisabled
	}
	if !validID(id) {
		return Operation{}, ErrInvalid
	}
	if err := s.lock(ctx); err != nil {
		return Operation{}, err
	}
	defer s.unlock()
	_, o, err := s.findOperation(owner, id, policy.GetOperation)
	return o, err
}
func (s *Service) CancelOperation(ctx context.Context, owner, id string) (Operation, error) {
	if !s.executionEnabled {
		return Operation{}, ErrDisabled
	}
	if !validID(id) {
		return Operation{}, ErrInvalid
	}
	if err := s.lock(ctx); err != nil {
		return Operation{}, err
	}
	defer s.unlock()
	r, o, err := s.findOperation(owner, id, policy.CancelOperation)
	if err != nil {
		return Operation{}, err
	}
	if o.State != Running {
		return o, nil
	}
	o.CancelRequested = true
	if err = s.ledger.putExecution(r, o); err != nil {
		return Operation{}, err
	}
	if cancel := s.cancellations[id]; cancel != nil {
		cancel()
	}
	return o, nil
}

// Close fences new execution requests, cancels outstanding workers and waits
// for their bounded cleanup before the caller closes the ledger/backend.
func (s *Service) Close() {
	_ = s.lock(context.Background())
	s.closing = true
	for _, cancel := range s.cancellations {
		cancel()
	}
	s.unlock()
	s.workers.Wait()
}
