package lifecycle

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
	bolt "go.etcd.io/bbolt"
)

const disposableIdleTTL = runtime.DisposableIdleSeconds * time.Second

var ErrInventory = errors.New("runtime inventory inconsistent; operator review required")

// Resources are reservations of full configured limits, including uncertain or
// quarantined intents. Saturation prevents malformed legacy data overflowing.
type Resources struct {
	Active        uint64 `json:"active"`
	CPUMillicores uint64 `json:"cpu_millicores"`
	MemoryBytes   uint64 `json:"memory_bytes"`
	DiskBytes     uint64 `json:"disk_bytes"`
	PIDs          uint64 `json:"pids"`
}

func sat(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}
func (r Resources) add(p policy.Profile) Resources {
	return Resources{sat(r.Active, 1), sat(r.CPUMillicores, uint64(p.CPUMillicores)), sat(r.MemoryBytes, p.MemoryBytes), sat(r.DiskBytes, p.DiskBytes), sat(r.PIDs, uint64(p.PIDs))}
}
func (r Resources) within(c policy.Capacity) bool {
	return r.Active <= uint64(c.MaxActive) && r.CPUMillicores <= c.CPUMillicores && r.MemoryBytes <= c.MemoryBytes && r.DiskBytes <= c.DiskBytes && r.PIDs <= c.PIDs
}
func reservation(records []Record) Resources {
	var r Resources
	for _, x := range records {
		if x.State != Retired {
			r = r.add(x.Intent.Profile)
		}
	}
	return r
}

// checkInventory treats listing only as a discrepancy detector. Labels are not
// authority to create, start or delete anything. Full Inspect remains mandatory.
func (s *Service) checkInventory(ctx context.Context, records []Record) error {
	indexed := make(map[string]Record, len(records))
	for _, r := range records {
		indexed[r.Intent.Identity.SandboxID] = r
	}
	for name, b := range s.backends {
		scanner, ok := b.(runtime.InventoryReader)
		if !ok {
			continue
		}
		items, e := scanner.Inventory(ctx)
		if e != nil {
			if unsafeObservation(e) {
				return ErrInventory
			}
			return e
		}
		seen := map[string]bool{}
		seenBackend := map[string]bool{}
		for _, item := range items {
			r, ok := indexed[item.Identity.SandboxID]
			if !ok || seen[item.Identity.SandboxID] || item.BackendID == "" || seenBackend[item.BackendID] || r.State == Retired || r.Intent.Profile.Runtime != name || r.Intent.Identity != item.Identity || !r.CreateAttempted || (r.BackendID != "" && r.BackendID != item.BackendID) {
				return ErrInventory
			}
			seen[item.Identity.SandboxID] = true
			seenBackend[item.BackendID] = true
		}
	}
	return nil
}

// Status is an operator-only, content-free snapshot, not an RPC capability.
// A live snapshot is not a guarantee that every runtime resource is healthy.
type Status struct {
	Records      int             `json:"records"`
	RecordLimit  int             `json:"record_limit"`
	Tickets      int             `json:"tickets"`
	TicketLimit  int             `json:"ticket_limit"`
	States       map[State]int   `json:"states"`
	Reserved     Resources       `json:"reserved"`
	Capacity     policy.Capacity `json:"capacity"`
	OverCapacity bool            `json:"over_capacity"`
	InventoryOK  bool            `json:"inventory_ok"`
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	if e := s.lock(ctx); e != nil {
		return Status{}, e
	}
	defer s.unlock()
	rs, e := s.ledger.records()
	if e != nil {
		return Status{}, e
	}
	status := Status{Records: len(rs), RecordLimit: maxRecords, TicketLimit: maxOperations, States: map[State]int{}, Reserved: reservation(rs), Capacity: s.policy.Capacity()}
	status.OverCapacity = !status.Reserved.within(status.Capacity)
	for _, r := range rs {
		status.States[r.State]++
	}
	e = s.ledger.db.View(func(tx *bolt.Tx) error { status.Tickets = tx.Bucket(operationBucket).Stats().KeyN; return nil })
	if e != nil {
		return Status{}, e
	}
	e = s.checkInventory(ctx, rs)
	status.InventoryOK = e == nil
	return status, e
}

// QuarantineRecord contains only supervisor resource identities, never owner,
// request key, command, input or output. Intended for the offline operator CLI.
type QuarantineRecord struct {
	SandboxID string `json:"sandbox_id"`
	BackendID string `json:"backend_id,omitempty"`
	ProfileID string `json:"profile_id"`
}

func (s *Service) Quarantines(ctx context.Context) ([]QuarantineRecord, error) {
	if e := s.lock(ctx); e != nil {
		return nil, e
	}
	defer s.unlock()
	rs, e := s.ledger.records()
	if e != nil {
		return nil, e
	}
	out := make([]QuarantineRecord, 0)
	for _, r := range rs {
		if r.State == Quarantined {
			out = append(out, QuarantineRecord{r.Intent.Identity.SandboxID, r.BackendID, r.Intent.Profile.ID})
		}
	}
	return out, nil
}

// ReleaseQuarantine is for an operator holding the exclusive offline ledger.
// It never calls Retire or mutates the runtime. Only a previously recorded
// immutable backend ID and independently observed absence permit reclamation.
// Ambiguous creates without a stable ID remain reserved.
func (s *Service) ReleaseQuarantine(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrInvalid
	}
	if e := s.lock(ctx); e != nil {
		return e
	}
	defer s.unlock()
	rs, e := s.ledger.records()
	if e != nil {
		return e
	}
	for _, r := range rs {
		if r.Intent.Identity.SandboxID != id {
			continue
		}
		if r.State != Quarantined || r.BackendID == "" {
			return ErrInvalid
		}
		if r.ExecutionID != "" {
			o, e := s.ledger.operation(r.ExecutionID)
			if e != nil || o.State == Running || o.SandboxID != id || o.Generation != r.Intent.Identity.Generation {
				return ErrInvalid
			}
		}
		b := s.backends[r.Intent.Profile.Runtime]
		reader, ok := b.(runtime.InventoryReader)
		if !ok {
			return ErrInventory
		}
		// Check exact ID and name through the backend and independently ensure no
		// inventory entry retains this sandbox identity; never trust labels alone.
		_, e = b.Inspect(ctx, r.Intent, r.BackendID)
		if !errors.Is(e, runtime.ErrNotFound) {
			if e != nil {
				return e
			}
			return ErrBusy
		}
		items, e := reader.Inventory(ctx)
		if e != nil {
			return e
		}
		for _, item := range items {
			if item.Identity.SandboxID == id || item.BackendID == r.BackendID {
				return ErrInventory
			}
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		_, e = s.save(r, Retired)
		return e
	}
	return ErrInvalid
}
