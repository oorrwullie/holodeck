// Package lifecycle owns durable sandbox intents and reconciles runtime state.
package lifecycle

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
	bolt "go.etcd.io/bbolt"
)

type State string

const (
	Provisioning State = "provisioning"
	Ready        State = "ready"
	Executing    State = "executing"
	Retiring     State = "retiring"
	Retired      State = "retired"
	Quarantined  State = "quarantined"
)

type Record struct {
	Intent          runtime.Intent
	State           State
	BackendID       string
	CreateAttempted bool
	ProvisionKey    string
	RetireKey       string
	ExecutionID     string
	ExecutionKey    string
	ExecutionHash   string
	ExpiresAt       int64
	UnusedExpiresAt int64
	RunEpoch        string
	ExecutionCount  uint32
}

var bucket = []byte("sandbox-intents-v1")
var operationBucket = []byte("execution-tickets-v1")
var executionKeyBucket = []byte("execution-keys-v1")

const maxOperations = 8192
const maxWorkspaceOperations = 1024

// Ledger is owned by one supervisor. The database lock prevents a second
// process opening the same ledger; the administrator must not share a runtime
// namespace between independent ledgers.
type Ledger struct{ db *bolt.DB }

// Open requires a private, existing state directory. Never place this ledger
// in a sandbox mount or on a network filesystem.
func Open(path string) (*Ledger, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("state path must be absolute")
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 {
		return nil, errors.New("state directory must be private (0700)")
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("state file must be private and regular")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists(bucket); err != nil {
			return err
		}
		if _, err := tx.CreateBucketIfNotExists(operationBucket); err != nil {
			return err
		}
		for _, name := range [][]byte{executionKeyBucket, authRequests, authKeys, authIntents, authIntentKeys, authCredential} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		db.Close()
		return nil, err
	}
	return &Ledger{db: db}, nil
}
func (l *Ledger) Close() error { return l.db.Close() }
func (l *Ledger) records() ([]Record, error) {
	var out []Record
	err := l.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucket).ForEach(func(k, v []byte) error {
			var r Record
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			if r.Intent.Identity.SandboxID != string(k) || !validID(string(k)) || r.Intent.Identity.Generation != 1 || !validKey(r.ProvisionKey) {
				return errors.New("invalid ledger record")
			}
			if r.UnusedExpiresAt < 0 || (r.Intent.Profile.WorkspaceTTLSeconds != 0 && r.UnusedExpiresAt != 0) {
				return errors.New("invalid disposable lease")
			}
			if (r.Intent.Profile.WorkspaceTTLSeconds != 0) != (r.ExpiresAt > 0) {
				return errors.New("invalid workspace expiry")
			}
			switch r.State {
			case Provisioning, Ready, Executing, Retiring, Retired, Quarantined:
			default:
				return errors.New("invalid ledger state")
			}
			if r.Intent.Profile.WorkspaceTTLSeconds != 0 && (r.State == Ready || r.State == Executing) && r.RunEpoch == "" {
				return errors.New("workspace missing run epoch")
			}
			if (r.State == Ready || r.State == Executing) && r.BackendID == "" {
				return errors.New("ready record without backend identity")
			}
			out = append(out, r)
			return nil
		})
	})
	return out, err
}
func (l *Ledger) put(r Record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return l.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucket).Put([]byte(r.Intent.Identity.SandboxID), data) })
}

func (l *Ledger) operation(id string) (Operation, error) {
	var o Operation
	err := l.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(operationBucket).Get([]byte(id))
		if data == nil {
			return policy.ErrDenied
		}
		if err := json.Unmarshal(data, &o); err != nil {
			return err
		}
		if o.ID != id || !validID(o.SandboxID) || o.Generation != 1 {
			return errors.New("invalid execution ticket")
		}
		return nil
	})
	return o, err
}

// The key is principal-scoped; principal IDs and keys cannot contain NUL.
func executionKey(owner, key string) []byte { return []byte(owner + "\x00" + key) }

func (l *Ledger) byExecutionKey(owner, key string) (string, error) {
	var id string
	err := l.db.View(func(tx *bolt.Tx) error {
		id = string(tx.Bucket(executionKeyBucket).Get(executionKey(owner, key)))
		return nil
	})
	return id, err
}

// Persist the sandbox transition, ticket and idempotency index atomically.
func (l *Ledger) putExecution(r Record, o Operation) error {
	if r.ExecutionID != o.ID || r.Intent.Identity.SandboxID != o.SandboxID || r.Intent.Identity.Generation != o.Generation || !validKey(r.ExecutionKey) {
		return ErrInvalid
	}
	o.RequestHash = r.ExecutionHash
	o.RequestKey = r.ExecutionKey
	rdata, err := json.Marshal(r)
	if err != nil {
		return err
	}
	odata, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		ops := tx.Bucket(operationBucket)
		keys := tx.Bucket(executionKeyBucket)
		k := executionKey(r.Intent.Identity.Owner, r.ExecutionKey)
		if prior := keys.Get(k); prior != nil && string(prior) != o.ID {
			return ErrConflict
		}
		if ops.Get([]byte(o.ID)) == nil && ops.Stats().KeyN >= maxOperations {
			return ErrCapacity
		}
		if err := keys.Put(k, []byte(o.ID)); err != nil {
			return err
		}
		if err := tx.Bucket(bucket).Put([]byte(r.Intent.Identity.SandboxID), rdata); err != nil {
			return err
		}
		return tx.Bucket(operationBucket).Put([]byte(o.ID), odata)
	})
}
