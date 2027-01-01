package lifecycle

import (
	"bytes"
	"encoding/json"
	"regexp"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	bolt "go.etcd.io/bbolt"
)

// S1 intentionally has exactly one non-administrative operation. Its entire
// effect is a durable terminal receipt, committed with authorization consumption.
const SyntheticOperation = "synthetic-cupcake"
const AuthorizationTTL = 10 * time.Minute
const maxAuthorizations = 4096
const maxCredentialBytes = 64 << 10

var authRequests = []byte("operator-requests-v1")
var authKeys = []byte("operator-request-keys-v1")
var authIntents = []byte("operator-synthetic-intents-v1")
var authIntentKeys = []byte("operator-intent-keys-v1")
var authCredential = []byte("operator-credential-v1")
var credentialKey = []byte("operator")
var detailPattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

type Authorization struct {
	ID, Owner, Operation, Detail, State, IntentID string
	ExpiresAt                                     time.Time
}
type SyntheticIntent struct {
	ID, RequestID, Owner, Operation, Detail, Key string
	CreatedAt                                    time.Time
}

func putJSON(b *bolt.Bucket, key string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.Put([]byte(key), data)
}
func readAuthorization(tx *bolt.Tx, id string) (r Authorization, err error) {
	if !validID(id) {
		return r, ErrInvalid
	}
	data := tx.Bucket(authRequests).Get([]byte(id))
	if data == nil {
		return r, policy.ErrDenied
	}
	err = json.Unmarshal(data, &r)
	if err == nil && (r.ID != id || !validKey(r.Owner) || r.Operation != SyntheticOperation || !detailPattern.MatchString(r.Detail)) {
		err = ErrInvalid
	}
	return
}
func (l *Ledger) RequestAuthorization(owner, key, operation, detail string, now time.Time) (r Authorization, err error) {
	if !validKey(owner) || !validKey(key) || operation != SyntheticOperation || !detailPattern.MatchString(detail) {
		return r, ErrInvalid
	}
	err = l.db.Update(func(tx *bolt.Tx) error {
		keys := tx.Bucket(authKeys)
		k := executionKey(owner, key)
		if id := keys.Get(k); id != nil {
			var e error
			r, e = readAuthorization(tx, string(id))
			if e != nil {
				return e
			}
			if r.Owner != owner || r.Operation != operation || r.Detail != detail {
				return ErrConflict
			}
			return nil
		}
		b := tx.Bucket(authRequests)
		if b.Stats().KeyN >= maxAuthorizations {
			return ErrCapacity
		}
		r = Authorization{ID: newID(), Owner: owner, Operation: operation, Detail: detail, State: "pending", ExpiresAt: now.Add(AuthorizationTTL)}
		if b.Get([]byte(r.ID)) != nil {
			return ErrConflict
		}
		if e := putJSON(b, r.ID, r); e != nil {
			return e
		}
		return keys.Put(k, []byte(r.ID))
	})
	return
}
func (l *Ledger) Authorization(id string) (r Authorization, err error) {
	err = l.db.View(func(tx *bolt.Tx) error { var e error; r, e = readAuthorization(tx, id); return e })
	return
}
func (l *Ledger) OperatorCredential() (credential []byte, err error) {
	err = l.db.View(func(tx *bolt.Tx) error {
		credential = bytes.Clone(tx.Bucket(authCredential).Get(credentialKey))
		return nil
	})
	return
}

// Enrollment is single assignment, not a credential replacement endpoint.
// The caller must independently authenticate the bootstrap ceremony.
func (l *Ledger) EnrollOperator(credential []byte) error {
	if len(credential) == 0 || len(credential) > maxCredentialBytes {
		return ErrInvalid
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(authCredential)
		if b.Get(credentialKey) != nil {
			return policy.ErrDenied
		}
		return b.Put(credentialKey, credential)
	})
}

// DecideAuthorization is an internal trusted boundary, only after verified
// WebAuthn. The credential snapshot CAS and decision share one transaction.
func (l *Ledger) DecideAuthorization(id, decision string, previous, updated []byte, now time.Time) error {
	if (decision != "approved" && decision != "denied") || len(previous) == 0 || len(updated) == 0 || len(updated) > maxCredentialBytes {
		return ErrInvalid
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(authCredential)
		if !bytes.Equal(b.Get(credentialKey), previous) {
			return policy.ErrDenied
		}
		r, e := readAuthorization(tx, id)
		if e != nil {
			return e
		}
		if r.State != "pending" || !now.Before(r.ExpiresAt) {
			return policy.ErrDenied
		}
		r.State = decision
		if e = putJSON(tx.Bucket(authRequests), id, r); e != nil {
			return e
		}
		return b.Put(credentialKey, updated)
	})
}
func (l *Ledger) ConsumeAuthorization(owner, id, operation, detail, key string, now time.Time) (intent SyntheticIntent, err error) {
	if !validKey(owner) || !validKey(key) || operation != SyntheticOperation || !detailPattern.MatchString(detail) {
		return intent, ErrInvalid
	}
	err = l.db.Update(func(tx *bolt.Tx) error {
		r, e := readAuthorization(tx, id)
		if e != nil {
			return e
		}
		if r.Owner != owner || r.Operation != operation || r.Detail != detail {
			return policy.ErrDenied
		}
		b := tx.Bucket(authIntents)
		keys := tx.Bucket(authIntentKeys)
		k := executionKey(owner, key)
		if r.State == "consumed" {
			data := b.Get([]byte(r.IntentID))
			if data == nil {
				return ErrConflict
			}
			if e = json.Unmarshal(data, &intent); e != nil {
				return e
			}
			if intent.ID != r.IntentID || intent.RequestID != id || intent.Owner != owner || intent.Operation != operation || intent.Detail != detail || intent.Key != key || string(keys.Get(k)) != intent.ID {
				return policy.ErrDenied
			}
			return nil
		}
		if r.State != "approved" || !now.Before(r.ExpiresAt) {
			return policy.ErrDenied
		}
		if keys.Get(k) != nil {
			return ErrConflict
		}
		intent = SyntheticIntent{ID: newID(), RequestID: id, Owner: owner, Operation: operation, Detail: detail, Key: key, CreatedAt: now}
		if b.Get([]byte(intent.ID)) != nil {
			return ErrConflict
		}
		if e = putJSON(b, intent.ID, intent); e != nil {
			return e
		}
		if e = keys.Put(k, []byte(intent.ID)); e != nil {
			return e
		}
		r.State = "consumed"
		r.IntentID = intent.ID
		return putJSON(tx.Bucket(authRequests), id, r)
	})
	return
}
