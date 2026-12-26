package workspacefile

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/oorrwullie/holodeck/snapshot"
	"github.com/oorrwullie/holodeck/transfer"
)

func invoke(t *testing.T, root string, input []byte, args ...string) ([]byte, error) {
	t.Helper()
	var out bytes.Buffer
	e := Run(context.Background(), root, args, bytes.NewReader(input), &out)
	return out.Bytes(), e
}
func must(t *testing.T, root string, input []byte, args ...string) []byte {
	t.Helper()
	b, e := invoke(t, root, input, args...)
	if e != nil {
		t.Fatalf("%v: %v", args[0], e)
	}
	return b
}
func TestChunkedAtomicUpload(t *testing.T) {
	root := t.TempDir()
	destination := "project/nested/file"
	token := strings.Repeat("a", 64)
	data := bytes.Repeat([]byte{0, 255, 3, 4}, transfer.WriteChunk/4+19)
	if e := os.MkdirAll(filepath.Join(root, "project/nested"), 0700); e != nil {
		t.Fatal(e)
	}
	target := filepath.Join(root, destination)
	if e := os.WriteFile(target, []byte("old"), 0600); e != nil {
		t.Fatal(e)
	}
	begin := []string{"begin", token, destination, strconv.Itoa(len(data)), transfer.Digest(data), "x"}
	must(t, root, nil, begin...)
	must(t, root, nil, begin...)
	must(t, root, data[:transfer.WriteChunk], "chunk", token, "0")
	if _, e := invoke(t, root, nil, "commit", token); !errors.Is(e, transfer.ErrIntegrity) {
		t.Fatal(e)
	}
	if old, _ := os.ReadFile(target); string(old) != "old" {
		t.Fatal("partial upload replaced destination")
	}
	if _, e := invoke(t, root, []byte("wrong"), "chunk", token, "1"); !errors.Is(e, transfer.ErrIntegrity) {
		t.Fatal(e)
	}
	must(t, root, data[transfer.WriteChunk:], "chunk", token, "1")
	must(t, root, data[transfer.WriteChunk:], "chunk", token, "1")
	changed := bytes.Clone(data[transfer.WriteChunk:])
	changed[0] ^= 1
	if _, e := invoke(t, root, changed, "chunk", token, "1"); !errors.Is(e, transfer.ErrIntegrity) {
		t.Fatal(e)
	}
	must(t, root, nil, "commit", token)
	got, e := os.ReadFile(target)
	if e != nil || !bytes.Equal(got, data) {
		t.Fatal("incorrect data", e)
	}
	st, e := os.Stat(target)
	if e != nil || st.Mode().Perm() != 0700 {
		t.Fatal(st, e)
	}
	if _, e = os.Stat(filepath.Join(root, transfer.Stage, token)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("staging not cleaned", e)
	}
	if got = must(t, root, nil, "read", destination, "0", strconv.Itoa(transfer.ReadChunk)); !bytes.Equal(got, data[:transfer.ReadChunk]) {
		t.Fatal("incorrect read")
	}
}
func TestTransferRejectsPathsNonregularAndBadDigest(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret")
	if e := os.WriteFile(secret, []byte("secret"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(secret, filepath.Join(root, "link")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, filepath.Join(root, "outside")); e != nil {
		t.Fatal(e)
	}
	if e := syscall.Mkfifo(filepath.Join(root, "fifo"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"/etc/passwd", "../secret", "a/../secret", "link", "outside/secret", "fifo", transfer.Stage + "/manifest", "."} {
		if _, e := invoke(t, root, nil, "stat", name); e == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	token := strings.Repeat("b", 64)
	must(t, root, nil, "begin", token, "result", "3", transfer.Digest([]byte("abc")), "r")
	must(t, root, []byte("bad"), "chunk", token, "0")
	if _, e := invoke(t, root, nil, "commit", token); !errors.Is(e, transfer.ErrIntegrity) {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(root, "result")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	if data, _ := os.ReadFile(secret); string(data) != "secret" {
		t.Fatal("outside changed")
	}
	if _, e := invoke(t, root, nil, "begin", token, "result", strconv.Itoa(transfer.MaxFile+1), transfer.Digest(nil), "r"); e == nil {
		t.Fatal("oversize accepted")
	}
	if _, e := invoke(t, root, nil, "read", "link", "0", "1"); e == nil {
		t.Fatal("symlink read")
	}
}
func TestEmptyUploadAndOutputBounds(t *testing.T) {
	root := t.TempDir()
	token := strings.Repeat("c", 64)
	must(t, root, nil, "begin", token, "empty", "0", transfer.Digest(nil), "r")
	must(t, root, nil, "commit", token)
	st, e := os.Stat(filepath.Join(root, "empty"))
	if e != nil || st.Size() != 0 {
		t.Fatal(st, e)
	}
	if _, e := invoke(t, root, nil, "read", "empty", "0", "1"); !errors.Is(e, transfer.ErrIntegrity) {
		t.Fatal(e)
	}
	if e := Run(context.Background(), root, []string{"stat", "empty"}, nil, io.Discard); e != nil {
		t.Fatal(e)
	}
}

func TestRestoreCheckpointHelper(t *testing.T) {
	src := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		b, e := exec.Command("git", append([]string{"-C", src}, args...)...).CombinedOutput()
		if e != nil {
			t.Fatal(e, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	run("init", "-b", "main")
	run("config", "user.name", "fixture")
	run("config", "user.email", "fixture@example.invalid")
	if e := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.invalid/test\n\ngo 1.26.0\n"), 0600); e != nil {
		t.Fatal(e)
	}
	run("add", ".")
	run("commit", "-m", "fixture")
	id := run("rev-parse", "HEAD")
	b, e := snapshot.Capture(context.Background(), src, id)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := b.Encode()
	if e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	if e = os.WriteFile(filepath.Join(root, "source.gz"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	for _, dst := range []string{"../outside", ".git", "nested/project"} {
		if _, e = invoke(t, root, nil, "restore", "source.gz", id, b.Tree, transfer.Digest(raw), dst); e == nil {
			t.Fatalf("invalid destination %s", dst)
		}
	}
	must(t, root, nil, "restore", "source.gz", id, b.Tree, transfer.Digest(raw), "project")
	restored, e := snapshot.Capture(context.Background(), filepath.Join(root, "project"), id)
	if e != nil {
		t.Fatal(e)
	}
	again, e := restored.Encode()
	if e != nil || !bytes.Equal(raw, again) {
		t.Fatal("restore mismatch", e)
	}
	if _, e = invoke(t, root, nil, "restore", "source.gz", id, b.Tree, transfer.Digest(raw), "project"); e == nil {
		t.Fatal("overwrote existing checkout")
	}
}
