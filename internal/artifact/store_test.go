package artifact

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "artifacts")
	s, err := NewStore(root, 8, 10)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id := identity("hello")
	if err := s.Put(ctx, "alice", id, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("bob", id.SHA256); !os.IsNotExist(err) {
		t.Fatalf("cross-owner access: %v", err)
	}
	f, err := s.Open("alice", id.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(data) != "hello" {
		t.Fatalf("unexpected artifact: %q %v", data, err)
	}
	bad := identity("abc")
	if err := s.Put(ctx, "alice", bad, strings.NewReader("abd")); err == nil {
		t.Fatal("corruption accepted")
	}
	if _, err := s.Open("alice", bad.SHA256); !os.IsNotExist(err) {
		t.Fatalf("failed transfer published: %v", err)
	}
	if err := s.Put(ctx, "alice", identity("123456"), strings.NewReader("123456")); err == nil {
		t.Fatal("aggregate capacity exceeded")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected storage entries: %v %v", entries, err)
	}
	reopened, err := NewStore(root, 8, 10)
	if err != nil {
		t.Fatal(err)
	}
	f, err = reopened.Open("alice", id.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestRepeatedIdentityDoesNotConsumeCapacityOrOverwrite(t *testing.T) {
	root := filepath.Join(t.TempDir(), "artifacts")
	s, err := NewStore(root, 5, 5)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id := identity("hello")
	for i := 0; i < 2; i++ {
		if err := s.Put(ctx, "alice", id, strings.NewReader("hello")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Put(ctx, "alice", id, strings.NewReader("other")); err == nil {
		t.Fatal("invalid replay accepted")
	}
	path, err := s.path("alice", id.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "alice", id, strings.NewReader("hello")); err == nil {
		t.Fatal("corrupted publication replaced silently")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "other" {
		t.Fatal("unexpected replacement", err)
	}
}
