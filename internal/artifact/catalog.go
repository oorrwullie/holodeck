package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	bolt "go.etcd.io/bbolt"
)

var (
	ErrCapacity = errors.New("artifact capacity exhausted")
	ErrConflict = errors.New("artifact reservation conflict")
	ErrNotFound = errors.New("artifact not found")
)

type Reservation struct {
	Owner string
	ID string
	Identity Identity
	Published bool
}

// Catalog is a trusted metadata component. Only the storage supervisor
// may publish a reservation, after durable verified bytes are installed.
type Catalog struct {
	db *bolt.DB
	maxBytes int64
	maxRecords int
}

var bucket = []byte("artifact-reservations-v1")

func NewCatalog(db *bolt.DB, maxBytes int64, maxRecords int) (*Catalog, error) {
	if db == nil || maxBytes <= 0 || maxRecords <= 0 {
		return nil, errors.New("invalid catalog capacity")
	}
	err := db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(bucket)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Catalog{db: db, maxBytes: maxBytes, maxRecords: maxRecords}, nil
}

func key(owner, id string) ([]byte, error) {
	if len(owner) == 0 || len(owner) > 256 || len(id) == 0 || len(id) > 256 {
		return nil, ErrConflict
	}
	return json.Marshal([2]string{owner, id})
}

func (c *Catalog) Reserve(owner, id string, identity Identity) error {
	k, err := key(owner, id)
	if err != nil {
		return err
	}
	digest, err := hex.DecodeString(identity.SHA256)
	if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != identity.SHA256 || identity.Size < 0 {
		return ErrIntegrity
	}
	return c.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		if existing := b.Get(k); existing != nil {
			var r Reservation
			if err := json.Unmarshal(existing, &r); err != nil {
				return err
			}
			if r.Identity != identity {
				return ErrConflict
			}
			return nil
		}
		remaining := c.maxBytes
		count := 0
		err := b.ForEach(func(_, value []byte) error {
			var r Reservation
			if err := json.Unmarshal(value, &r); err != nil {
				return err
			}
			if r.Identity.Size < 0 || r.Identity.Size > remaining {
				return ErrCapacity
			}
			remaining -= r.Identity.Size
			count++
			return nil
		})
		if err != nil {
			return err
		}
		if identity.Size > remaining || count >= c.maxRecords {
			return ErrCapacity
		}
		value, err := json.Marshal(Reservation{Owner: owner, ID: id, Identity: identity})
		if err != nil {
			return err
		}
		return b.Put(k, value)
	})
}

func (c *Catalog) Publish(owner, id string, identity Identity) error {
	k, err := key(owner, id)
	if err != nil {
		return err
	}
	return c.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		var r Reservation
		if value := b.Get(k); value == nil {
			return ErrNotFound
		} else if err := json.Unmarshal(value, &r); err != nil {
			return err
		}
		if r.Identity != identity {
			return ErrConflict
		}
		r.Published = true
		value, err := json.Marshal(r)
		if err != nil {
			return err
		}
		return b.Put(k, value)
	})
}

func (c *Catalog) Resolve(owner, id string) (Identity, error) {
	k, err := key(owner, id)
	if err != nil {
		return Identity{}, ErrNotFound
	}
	var r Reservation
	err = c.db.View(func(tx *bolt.Tx) error {
		value := tx.Bucket(bucket).Get(k)
		if value == nil {
			return ErrNotFound
		}
		if err := json.Unmarshal(value, &r); err != nil {
			return fmt.Errorf("decode artifact: %w", err)
		}
		if !r.Published {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return Identity{}, err
	}
	return r.Identity, nil
}
