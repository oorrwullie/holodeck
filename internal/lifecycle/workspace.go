package lifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/oorrwullie/holodeck/internal/runtime"
)

// EnableWorkspaces is a separate startup-only opt-in; it never changes a
// profile or permits execution without EnableExecution.
func (s *Service) EnableWorkspaces()      { s.workspaceEnabled = true }
func (s *Service) WorkspaceEnabled() bool { return s.ExecutionEnabled() && s.workspaceEnabled }
func (r Record) sameEpoch(obs runtime.Observation) bool {
	return r.Intent.Profile.WorkspaceTTLSeconds == 0 || (r.RunEpoch != "" && r.RunEpoch == obs.RunEpoch)
}
func (r Record) expired(now time.Time) bool {
	if r.ExpiresAt != 0 {
		return now.Unix() >= r.ExpiresAt
	}
	return r.ExecutionID == "" && r.UnusedExpiresAt != 0 && now.Unix() >= r.UnusedExpiresAt
}

// expire is internal lifetime enforcement, not a consumer grant. Never delete
// an unknown or mismatched runtime resource. Caller holds the service gate.
func (s *Service) expire(ctx context.Context, r Record) (Record, error) {
	if r.State == Retired || r.State == Quarantined || r.State == Executing {
		return r, nil
	}
	r, err := s.save(r, Retiring)
	if err != nil {
		return Record{}, err
	}
	if r.BackendID == "" {
		if r.CreateAttempted {
			return s.save(r, Quarantined)
		}
		return s.save(r, Retired)
	}
	// A transient control-plane failure is not proof of either absence or
	// mismatch. Preserve the durable retirement intent for the next sweep.
	b := s.backends[r.Intent.Profile.Runtime]
	if b == nil {
		return Record{}, runtime.ErrUnavailable
	}
	obs, e := b.Inspect(ctx, r.Intent, r.BackendID)
	if errors.Is(e, runtime.ErrNotFound) {
		return s.save(r, Retired)
	}
	if unsafeObservation(e) || (e == nil && (runtime.Verify(r.Intent, obs) != nil || obs.BackendID != r.BackendID)) {
		return s.save(r, Quarantined)
	}
	if e != nil {
		return Record{}, e
	}
	e = b.Retire(ctx, r.Intent, obs)
	if unsafeObservation(e) {
		return s.save(r, Quarantined)
	}
	if e != nil {
		return Record{}, e
	}
	_, e = b.Inspect(ctx, r.Intent, r.BackendID)
	if errors.Is(e, runtime.ErrNotFound) {
		return s.save(r, Retired)
	}
	if unsafeObservation(e) || e == nil {
		return s.save(r, Quarantined)
	}
	return Record{}, e
}

// SweepExpired runs independently of caller traffic. Active commands have
// their own deadline capped by workspace expiry, so they are never raced by
// the reaper. Quarantined resources remain fenced for an administrator.
func (s *Service) SweepExpired(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	if s.closing {
		return runtime.ErrUnavailable
	}
	rs, err := s.ledger.records()
	if err != nil {
		return err
	}
	var result error
	for _, r := range rs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if (r.expired(time.Now()) || (r.Intent.Profile.WorkspaceTTLSeconds != 0 && !s.WorkspaceEnabled())) && r.State != Executing {
			if _, err := s.expire(ctx, r); err != nil {
				result = errors.Join(result, err)
			}
		} else if r.State == Retiring {
			if _, err := s.reconcile(ctx, r); err != nil {
				result = errors.Join(result, err)
			}
		}
	}
	return result
}
