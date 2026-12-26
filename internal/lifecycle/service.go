package lifecycle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"sync"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
)

var (
	ErrInvalid  = errors.New("invalid lifecycle request")
	ErrConflict = errors.New("idempotency key or generation conflict")
	ErrBusy     = errors.New("sandbox execution already accepted")
	ErrDisabled = errors.New("execution disabled")
	ErrCapacity = errors.New("sandbox capacity exhausted")
)

const (
	maxActive  = policy.MaxActive
	maxRecords = 4096
)

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func validKey(k string) bool { return keyPattern.MatchString(k) }
func validID(id string) bool { return idPattern.MatchString(id) }
func newID() string          { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

type Service struct {
	gate             chan struct{}
	ledger           *Ledger
	policy           *policy.Policy
	backends         map[string]runtime.Backend
	executionEnabled bool
	workspaceEnabled bool
	closing          bool
	workers          sync.WaitGroup
	cancellations    map[string]context.CancelFunc
}

func New(l *Ledger, p *policy.Policy, backends map[string]runtime.Backend) (*Service, error) {
	if l == nil || p == nil || len(backends) == 0 {
		return nil, ErrInvalid
	}
	copy := make(map[string]runtime.Backend, len(backends))
	for name, b := range backends {
		if b == nil {
			return nil, ErrInvalid
		}
		copy[name] = b
	}
	return &Service{gate: make(chan struct{}, 1), ledger: l, policy: p, backends: copy, cancellations: map[string]context.CancelFunc{}}, nil
}
func (s *Service) save(r Record, state State) (Record, error) {
	r.State = state
	if err := s.ledger.put(r); err != nil {
		return Record{}, err
	}
	return r, nil
}
func (s *Service) authorize(owner string, r Record, action policy.Action) error {
	id := r.Intent.Identity
	p, err := s.policy.AuthorizeResource(owner, policy.Resource{Owner: id.Owner, Capability: id.Capability, ProfileID: id.ProfileID}, action)
	if err != nil || p != r.Intent.Profile {
		return policy.ErrDenied
	}
	return nil
}
func (s *Service) Provision(ctx context.Context, owner, capability, key string) (Record, error) {
	if !validKey(key) {
		return Record{}, ErrInvalid
	}
	p, err := s.policy.Authorize(owner, capability, policy.Provision)
	if err != nil {
		return Record{}, err
	}
	if p.WorkspaceTTLSeconds != 0 && !s.WorkspaceEnabled() {
		return Record{}, ErrDisabled
	}
	if err := s.lock(ctx); err != nil {
		return Record{}, err
	}
	defer s.unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if s.closing {
		return Record{}, runtime.ErrUnavailable
	}
	records, err := s.ledger.records()
	if err != nil {
		return Record{}, err
	}
	for _, r := range records {
		if r.Intent.Identity.Owner == owner && r.ProvisionKey == key {
			if r.Intent.Identity.Capability != capability || r.Intent.Profile != p {
				return Record{}, ErrConflict
			}
			if r.State == Retiring || r.State == Executing {
				return r, nil
			}
			if r.expired(time.Now()) {
				return s.expire(ctx, r)
			}
			if r.State == Provisioning {
				if !reservation(records).within(s.policy.Capacity()) {
					return Record{}, ErrCapacity
				}
				if err := s.checkInventory(ctx, records); err != nil {
					return Record{}, err
				}
			}
			return s.reconcile(ctx, r)
		}
	}
	if len(records) >= maxRecords || !reservation(records).add(p).within(s.policy.Capacity()) {
		return Record{}, ErrCapacity
	}
	if err := s.checkInventory(ctx, records); err != nil {
		return Record{}, err
	}
	if s.backends[p.Runtime] == nil {
		return Record{}, runtime.ErrUnavailable
	}
	id := runtime.Identity{SandboxID: newID(), Generation: 1, OperationID: newID(), Owner: owner, Capability: capability, ProfileID: p.ID}
	r := Record{Intent: runtime.Intent{Identity: id, Profile: p}, ProvisionKey: key}
	if p.WorkspaceTTLSeconds == 0 {
		r.UnusedExpiresAt = time.Now().Add(disposableIdleTTL).Unix()
	}
	if p.WorkspaceTTLSeconds != 0 {
		r.ExpiresAt = time.Now().Add(time.Duration(p.WorkspaceTTLSeconds) * time.Second).Unix()
	}
	r, err = s.save(r, Provisioning)
	if err != nil {
		return Record{}, err
	}
	return s.reconcile(ctx, r)
}
func (s *Service) find(owner, id string, records []Record, action policy.Action) (Record, error) {
	for _, r := range records {
		if r.Intent.Identity.SandboxID == id {
			if err := s.authorize(owner, r, action); err != nil {
				return Record{}, policy.ErrDenied
			}
			return r, nil
		}
	}
	return Record{}, policy.ErrDenied // do not reveal another principal's resource
}
func (s *Service) Inspect(ctx context.Context, owner, id string) (Record, error) {
	if !validID(id) {
		return Record{}, ErrInvalid
	}
	if err := s.lock(ctx); err != nil {
		return Record{}, err
	}
	defer s.unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	records, err := s.ledger.records()
	if err != nil {
		return Record{}, err
	}
	r, err := s.find(owner, id, records, policy.Inspect)
	if err != nil {
		return Record{}, err
	}
	// Inspect is not permission to create or delete. Only observe ready sandboxes.
	if (r.State == Ready || r.State == Provisioning) && r.expired(time.Now()) {
		// Read-only projection until the supervisor reaps the resource.
		r.State = Retiring
		return r, nil
	}
	if r.State != Ready {
		return r, nil
	}
	return s.reconcile(ctx, r)
}
func (s *Service) Retire(ctx context.Context, owner, id string, generation uint64, key string) (Record, error) {
	if !validID(id) || !validKey(key) || generation == 0 {
		return Record{}, ErrInvalid
	}
	if err := s.lock(ctx); err != nil {
		return Record{}, err
	}
	defer s.unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	records, err := s.ledger.records()
	if err != nil {
		return Record{}, err
	}
	r, err := s.find(owner, id, records, policy.Retire)
	if err != nil {
		return Record{}, err
	}
	if r.State == Executing {
		return Record{}, ErrBusy
	}
	if generation != r.Intent.Identity.Generation {
		return Record{}, ErrConflict
	}
	for _, other := range records {
		if other.Intent.Identity.Owner == owner && other.RetireKey == key && other.Intent.Identity.SandboxID != id {
			return Record{}, ErrConflict
		}
	}
	if r.RetireKey != "" && r.RetireKey != key {
		return Record{}, ErrConflict
	}
	if r.State == Quarantined || r.State == Retired {
		if r.RetireKey == "" {
			r.RetireKey = key
			return s.save(r, r.State)
		}
		return r, nil
	}
	r.RetireKey = key
	r, err = s.save(r, Retiring)
	if err != nil {
		return Record{}, err
	}
	return s.reconcile(ctx, r)
}
func unsafeObservation(err error) bool {
	return errors.Is(err, runtime.ErrOwnershipMismatch) || errors.Is(err, runtime.ErrProfileMismatch) || errors.Is(err, runtime.ErrIsolationUnverified)
}
func (s *Service) reconcile(ctx context.Context, r Record) (Record, error) {
	if r.State == Retired || r.State == Quarantined || r.State == Executing {
		return r, nil
	}
	b := s.backends[r.Intent.Profile.Runtime]
	if b == nil {
		return Record{}, runtime.ErrUnavailable
	}
	// Revoked or changed policy must never cause an old intent to create or delete.
	action := policy.Provision
	if r.State == Retiring {
		action = policy.Retire
	}
	if r.State == Ready {
		// A ready sandbox may remain usable under inspect-only grants.
		if s.authorize(r.Intent.Identity.Owner, r, policy.Inspect) != nil && s.authorize(r.Intent.Identity.Owner, r, policy.Provision) != nil && s.authorize(r.Intent.Identity.Owner, r, policy.Retire) != nil && s.authorize(r.Intent.Identity.Owner, r, policy.Execute) != nil {
			return s.save(r, Quarantined)
		}
	} else if s.authorize(r.Intent.Identity.Owner, r, action) != nil {
		return s.save(r, Quarantined)
	}
	obs, err := b.Inspect(ctx, r.Intent, r.BackendID)
	if unsafeObservation(err) {
		return s.save(r, Quarantined)
	}
	if errors.Is(err, runtime.ErrNotFound) {
		switch r.State {
		case Ready:
			return s.save(r, Quarantined)
		case Retiring:
			if r.CreateAttempted && r.BackendID == "" {
				return s.save(r, Quarantined)
			}
			return s.save(r, Retired)
		case Provisioning:
			if r.CreateAttempted || r.BackendID != "" {
				return s.save(r, Quarantined)
			}
			r.CreateAttempted = true
			r, err = s.save(r, Provisioning)
			if err != nil {
				return Record{}, err
			}
			obs, err = b.Create(ctx, r.Intent)
		}
	}
	if unsafeObservation(err) {
		return s.save(r, Quarantined)
	}
	if err != nil {
		return Record{}, err
	}
	if runtime.Verify(r.Intent, obs) != nil || (r.BackendID != "" && r.BackendID != obs.BackendID) {
		return s.save(r, Quarantined)
	}
	r.BackendID = obs.BackendID
	if r.State == Provisioning && r.expired(time.Now()) {
		r, err = s.save(r, Provisioning)
		if err != nil {
			return Record{}, err
		}
		return s.expire(ctx, r)
	}
	switch r.State {
	case Provisioning:
		if !obs.Ready {
			r, err = s.save(r, Provisioning)
			if err != nil {
				return Record{}, err
			}
			obs, err = b.Start(ctx, r.Intent, obs)
			if unsafeObservation(err) || errors.Is(err, runtime.ErrNotFound) {
				return s.save(r, Quarantined)
			}
			if err != nil {
				return Record{}, err
			}
			if runtime.Verify(r.Intent, obs) != nil || obs.BackendID != r.BackendID {
				return s.save(r, Quarantined)
			}
			if !obs.Ready {
				return Record{}, runtime.ErrUnavailable
			}
		}
		if r.Intent.Profile.WorkspaceTTLSeconds != 0 {
			if obs.RunEpoch == "" {
				return s.save(r, Quarantined)
			}
			r.RunEpoch = obs.RunEpoch
		}
		if r.expired(time.Now()) {
			return s.expire(ctx, r)
		}
		return s.save(r, Ready)
	case Ready:
		if !obs.Ready || !r.sameEpoch(obs) {
			return s.save(r, Quarantined)
		}
		return r, nil
	case Retiring:
		// Save the observed stable identity before the destructive side effect.
		r, err = s.save(r, Retiring)
		if err != nil {
			return Record{}, err
		}
		if err = b.Retire(ctx, r.Intent, obs); unsafeObservation(err) {
			return s.save(r, Quarantined)
		} else if err != nil {
			return Record{}, err
		}
		_, err = b.Inspect(ctx, r.Intent, r.BackendID)
		if errors.Is(err, runtime.ErrNotFound) {
			return s.save(r, Retired)
		}
		if unsafeObservation(err) || err == nil {
			return s.save(r, Quarantined)
		}
		return Record{}, err
	}
	return Record{}, ErrInvalid
}

// Recover completes durable intents before the daemon starts serving. An
// unavailable backend prevents startup; mismatched resources are quarantined.
func (s *Service) Recover(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	records, err := s.ledger.records()
	if err != nil {
		return err
	}
	if err := s.checkInventory(ctx, records); err != nil {
		return err
	}
	for _, r := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.State == Executing {
			if err := s.recoverExecution(ctx, r); err != nil {
				return err
			}
			continue
		}
		if r.Intent.Profile.WorkspaceTTLSeconds == 0 && r.UnusedExpiresAt == 0 && r.ExecutionID == "" && (r.State == Provisioning || r.State == Ready) {
			r.UnusedExpiresAt = time.Now().Add(disposableIdleTTL).Unix()
			if err := s.ledger.put(r); err != nil {
				return err
			}
		}
		if r.expired(time.Now()) || (r.Intent.Profile.WorkspaceTTLSeconds != 0 && !s.WorkspaceEnabled()) {
			if _, err := s.expire(ctx, r); err != nil {
				return err
			}
			continue
		}
		if r.State == Provisioning && !reservation(records).within(s.policy.Capacity()) {
			continue
		}
		if _, err := s.reconcile(ctx, r); err != nil {
			return err
		}
	}
	records, err = s.ledger.records()
	if err != nil {
		return err
	}
	return s.checkInventory(ctx, records)
}

func (s *Service) lock(ctx context.Context) error {
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Service) unlock() { <-s.gate }
