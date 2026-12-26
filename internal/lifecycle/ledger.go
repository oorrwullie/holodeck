// Package lifecycle owns durable sandbox intents and reconciles runtime state.
package lifecycle

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/oorrwullie/holodeck/internal/runtime"
	bolt "go.etcd.io/bbolt"
)

type State string

const (
	Provisioning State = "provisioning"
	Ready        State = "ready"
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
}

var bucket = []byte("sandbox-intents-v1")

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
	if err := db.Update(func(tx *bolt.Tx) error { _, err := tx.CreateBucketIfNotExists(bucket); return err }); err != nil {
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
			case Provisioning, Ready, Retiring, Retired, Quarantined:
			default:
				return errors.New("invalid ledger state")
			}
			if r.State == Ready && r.BackendID == "" {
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
