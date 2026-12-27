package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Store is temporary local storage pending Cairn. One trusted supervisor
// owns the directory exclusively. It must not be accessible to sandboxes.
type Store struct {
	root     string
	maxFile  int64
	maxTotal int64
	mu       sync.Mutex
}

func NewStore(root string, maxFile, maxTotal int64) (*Store, error) {
	if !filepath.IsAbs(root) || maxFile <= 0 || maxTotal < maxFile {
		return nil, errors.New("invalid artifact store configuration")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errors.New("artifact directory must be private")
	}
	// Exclusive supervisor ownership is required before opening the store.
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".staging-") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("unexpected staging entry")
		}
		if err := os.Remove(filepath.Join(root, entry.Name())); err != nil {
			return nil, err
		}
	}
	return &Store{root: root, maxFile: maxFile, maxTotal: maxTotal}, nil
}

func (s *Store) path(owner, digest string) (string, error) {
	raw, err := hex.DecodeString(digest)
	if owner == "" || err != nil || len(raw) != sha256.Size || hex.EncodeToString(raw) != digest {
		return "", ErrIntegrity
	}
	sum := sha256.Sum256([]byte(owner))
	return filepath.Join(s.root, hex.EncodeToString(sum[:])+"-"+digest), nil
}

// Put serializes writers to keep capacity accounting simple. The owner
// must come from the authenticated supervisor, never a caller argument.
func (s *Store) Put(ctx context.Context, owner string, expected Identity, src io.Reader) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(owner, expected.SHA256)
	if err != nil {
		return err
	}
	if expected.Size < 0 || expected.Size > s.maxFile {
		return ErrIntegrity
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	// Reconcile a repeated identity before allocating capacity. Both the
	// stored and newly supplied byte streams must verify; do not overwrite.
	existing, err := s.Open(owner, expected.SHA256)
	if err == nil {
		defer existing.Close()
		if err := CopyVerified(ctx, io.Discard, existing, expected, s.maxFile); err != nil {
			return err
		}
		if err := CopyVerified(ctx, io.Discard, src, expected, s.maxFile); err != nil {
			return err
		}
		return s.syncDirectory()
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	remaining := s.maxTotal
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > remaining {
			return errors.New("artifact storage capacity or layout invalid")
		}
		remaining -= info.Size()
	}
	if expected.Size > remaining {
		return errors.New("artifact storage capacity exhausted")
	}
	f, err := os.CreateTemp(s.root, ".staging-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := CopyVerified(ctx, f, src, expected, s.maxFile); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Link publishes the staged immutable bytes without replacing an existing entry.
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	if err := os.Remove(f.Name()); err != nil {
		return err
	}
	return s.syncDirectory()
}

func (s *Store) syncDirectory() error {
	dir, err := os.Open(s.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Open returns only published bytes scoped to the authenticated owner.
// Consumers must verify the expected identity when restoring artifacts.
func (s *Store) Open(owner, digest string) (*os.File, error) {
	path, err := s.path(owner, digest)
	if err != nil {
		return nil, err
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > s.maxFile {
		return nil, ErrIntegrity
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || after.Size() > s.maxFile {
		f.Close()
		return nil, ErrIntegrity
	}
	return f, nil
}
