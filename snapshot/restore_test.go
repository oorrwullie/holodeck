package snapshot

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreExactShallowGitAndIncrementalBundle(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			repo, parent := repoFixture(t, format)
			command(t, repo, "config", "remote.origin.url", "https://invalid.example/private")
			historyOnly := filepath.Join(repo, "history-only")
			if err := os.WriteFile(historyOnly, []byte("not in selected commit"), 0600); err != nil {
				t.Fatal(err)
			}
			command(t, repo, "add", "history-only")
			command(t, repo, "commit", "-m", "older history")
			older := command(t, repo, "rev-parse", "HEAD")
			command(t, repo, "rm", "history-only")
			command(t, repo, "commit", "-m", "selected")
			base := command(t, repo, "rev-parse", "HEAD")
			ctx := context.Background()
			b, err := Capture(ctx, repo, base)
			if err != nil {
				t.Fatal(err)
			}
			data, err := b.Encode()
			if err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "project")
			_, digest, err := Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if err = Restore(ctx, bytes.NewReader(data), base, b.Tree, digest, dst); err != nil {
				t.Fatal(err)
			}
			if got := command(t, dst, "rev-parse", "HEAD"); got != base {
				t.Fatal(got)
			}
			if got := command(t, dst, "rev-parse", "HEAD^{tree}"); got != b.Tree {
				t.Fatal(got)
			}
			if got := command(t, dst, "rev-parse", "--is-shallow-repository"); got != "true" {
				t.Fatal(got)
			}
			if got := command(t, dst, "remote"); got != "" {
				t.Fatal("remote copied")
			}
			if got := command(t, dst, "status", "--porcelain"); got != "" {
				t.Fatal(got)
			}
			for _, id := range []string{parent, older} {
				if _, e := git(ctx, dst, 256, "cat-file", "-t", id); e == nil {
					t.Fatal("history imported")
				}
			}
			again, err := Capture(ctx, dst, base)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := again.Encode()
			if err != nil || !bytes.Equal(raw, data) {
				t.Fatal("round trip changed exact checkpoint", err)
			}
			if err = Restore(ctx, bytes.NewReader(data), base, b.Tree, digest, dst); err == nil {
				t.Fatal("overwrite allowed")
			}
			if err = Restore(ctx, bytes.NewReader(data), base, b.Tree, strings.Repeat("0", 64), filepath.Join(t.TempDir(), "bad")); err == nil {
				t.Fatal("wrong wire digest accepted")
			}
			command(t, dst, "config", "user.name", "test")
			command(t, dst, "config", "user.email", "test@example.invalid")
			if err = os.WriteFile(filepath.Join(dst, "a.c"), []byte("new checkpoint"), 0600); err != nil {
				t.Fatal(err)
			}
			command(t, dst, "add", "a.c")
			command(t, dst, "commit", "-m", "agent change")
			next := command(t, dst, "rev-parse", "HEAD")
			delta := filepath.Join(t.TempDir(), "delta.bundle")
			command(t, dst, "bundle", "create", delta, "refs/heads/main", "^"+base)
			command(t, repo, "bundle", "verify", delta)
			command(t, repo, "fetch", delta, "refs/heads/main:refs/heads/holodeck-review")
			if got := command(t, repo, "rev-parse", "holodeck-review"); got != next {
				t.Fatal(got)
			}
			if got := command(t, repo, "rev-parse", "HEAD"); got != base {
				t.Fatal("trusted branch changed")
			}
		})
	}
}

func TestRestoreRejectsExistingDirectoryOrLink(t *testing.T) {
	repo, id := repoFixture(t, "sha1")
	b, err := Capture(context.Background(), repo, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	_, digest, err := Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "existing")
	if err = os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err = os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []string{target, link} {
		if err = Restore(context.Background(), bytes.NewReader(raw), id, b.Tree, digest, dst); err == nil {
			t.Fatal("existing path accepted")
		}
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 0 {
		t.Fatal("existing directory modified", err)
	}
}
