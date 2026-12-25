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
}

var bucket = []byte("sandbox-intents-v1")
var operationBucket = []byte("execution-tickets-v1")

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
		_, err := tx.CreateBucketIfNotExists(operationBucket)
		return err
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
			switch r.State {
			case Provisioning, Ready, Executing, Retiring, Retired, Quarantined:
			default:
				return errors.New("invalid ledger state")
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

// Persist the sandbox transition and its ticket atomically.
func (l *Ledger) putExecution(r Record, o Operation) error {
	rdata, err := json.Marshal(r)
	if err != nil {
		return err
	}
	odata, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucket).Put([]byte(r.Intent.Identity.SandboxID), rdata); err != nil {
			return err
		}
		return tx.Bucket(operationBucket).Put([]byte(o.ID), odata)
	})
}
