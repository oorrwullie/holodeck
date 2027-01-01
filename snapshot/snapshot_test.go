package snapshot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func command(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	out, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("git %v: %v %s", args, e, out)
	}
	return strings.TrimSpace(string(out))
}
func repoFixture(t *testing.T, format string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	command(t, dir, "init", "--object-format="+format)
	command(t, dir, "config", "user.name", "test")
	command(t, dir, "config", "user.email", "test@example.invalid")
	for path, data := range map[string]string{"a.c": "root", "a/main.go": "package a\n", "go.mod": "module example.invalid/test\n\ngo 1.23\n", "run": "executable"} {
		dest := filepath.Join(dir, path)
		if e := os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
			t.Fatal(e)
		}
		mode := os.FileMode(0600)
		if path == "run" {
			mode = 0700
		}
		if e := os.WriteFile(dest, []byte(data), mode); e != nil {
			t.Fatal(e)
		}
	}
	command(t, dir, "add", ".")
	command(t, dir, "commit", "-m", "fixture")
	return dir, command(t, dir, "rev-parse", "HEAD")
}
func TestCaptureExactTree(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			repo, id := repoFixture(t, format)
			ctx := context.Background()
			b, e := Capture(ctx, repo, id)
			if e != nil {
				t.Fatal(e)
			}
			if b.Tree != command(t, repo, "rev-parse", "HEAD^{tree}") {
				t.Fatal("tree mismatch")
			}
			if e = os.WriteFile(filepath.Join(repo, "a/main.go"), []byte("dirty"), 0600); e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(repo, "untracked"), []byte("secret"), 0600); e != nil {
				t.Fatal(e)
			}
			second, e := Capture(ctx, repo, id)
			if e != nil {
				t.Fatal(e)
			}
			data, e := b.Encode()
			if e != nil {
				t.Fatal(e)
			}
			repeat, e := second.Encode()
			if e != nil || !bytes.Equal(repeat, data) {
				t.Fatal("dirty worktree affected snapshot")
			}
			decoded, digest, e := Decode(bytes.NewReader(data))
			if e != nil || len(digest) != 64 || decoded.Commit != id {
				t.Fatalf("%v %s", e, digest)
			}
			root, e := decoded.Materialize(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			file, e := os.ReadFile(filepath.Join(root, "a/main.go"))
			if e != nil || string(file) != "package a\n" {
				t.Fatalf("%s %v", file, e)
			}
			if _, e = os.Stat(filepath.Join(root, "untracked")); !os.IsNotExist(e) {
				t.Fatal("untracked file materialized")
			}
			info, e := os.Stat(filepath.Join(root, "run"))
			if e != nil || info.Mode().Perm() != 0700 {
				t.Fatal("executable bit lost")
			}
		})
	}
}
func TestRejectTampering(t *testing.T) {
	repo, id := repoFixture(t, "sha1")
	b, e := Capture(context.Background(), repo, id)
	if e != nil {
		t.Fatal(e)
	}
	for _, mutate := range []func(*Bundle){
		func(x *Bundle) { x.Files[0].Data = []byte("changed") },
		func(x *Bundle) { x.Files[0].Path = "../outside" },
		func(x *Bundle) { x.Files[0].Path = ".git/config" },
		func(x *Bundle) { x.Files[0].Mode = "120000" },
		func(x *Bundle) { x.Files = append(x.Files, x.Files[0]) },
		func(x *Bundle) { x.CommitObject = append([]byte(nil), x.CommitObject...); x.CommitObject[0] = 'X' },
	} {
		x := b
		x.Files = append([]File(nil), b.Files...)
		mutate(&x)
		if e = x.Verify(); e == nil {
			t.Fatal("tampered snapshot verified")
		}
	}
	data, e := b.Encode()
	if e != nil {
		t.Fatal(e)
	}
	for _, bad := range [][]byte{data[:len(data)-1], append(append([]byte(nil), data...), 1), make([]byte, MaxEncoded+1)} {
		if _, _, e = Decode(bytes.NewReader(bad)); e == nil {
			t.Fatal("invalid encoding accepted")
		}
	}
	if _, e = Capture(context.Background(), repo, "HEAD"); e == nil {
		t.Fatal("moving reference accepted")
	}
}
func TestRejectGitSymlink(t *testing.T) {
	repo, _ := repoFixture(t, "sha1")
	if e := os.Symlink("/etc/passwd", filepath.Join(repo, "link")); e != nil {
		t.Fatal(e)
	}
	command(t, repo, "add", "link")
	command(t, repo, "commit", "-m", "symlink")
	if _, e := Capture(context.Background(), repo, command(t, repo, "rev-parse", "HEAD")); e == nil {
		t.Fatal("symlink accepted")
	}
}

type shortSnapshotWriter struct{}

func (shortSnapshotWriter) Write(p []byte) (int, error) {
	return len(p) / 2, nil
}

func TestEncodeToCompatibility(t *testing.T) {
	repo, id := repoFixture(t, "sha1")
	b, err := Capture(context.Background(), repo, id)
	if err != nil {
		t.Fatal(err)
	}
	want, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if err = b.EncodeTo(&dst); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, dst.Bytes()) {
		t.Fatal("writer encoding differs")
	}
	decoded, _, err := Decode(&dst)
	if err != nil || decoded.Commit != id || decoded.Tree != b.Tree {
		t.Fatalf("restore identity mismatch: %v", err)
	}
	if err = b.EncodeTo(shortSnapshotWriter{}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write: %v", err)
	}
}
