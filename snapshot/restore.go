package snapshot

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Restore verifies the caller's independently selected source identity before
// creating a new shallow Git repository. It imports no history, remotes,
// credentials, hooks, reflogs, untracked files or source repository config.
func Restore(ctx context.Context, in io.Reader, commit, tree, digest, destination string) error {
	b, actual, err := Decode(in)
	if err != nil {
		return err
	}
	if b.Commit != commit || b.Tree != tree || actual != digest {
		return ErrInvalid
	}
	return b.restoreGit(ctx, destination)
}

func (b Bundle) restoreGit(ctx context.Context, destination string) error {
	if err := b.Verify(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The caller owns the destination parent. Reserve a genuinely new directory;
	// never overwrite even an empty existing checkout, file or symlink.
	if err := os.Mkdir(destination, 0700); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(destination)
		}
	}()
	if err := b.materializeInto(destination); err != nil {
		return err
	}
	format := "sha1"
	if len(b.Commit) == 64 {
		format = "sha256"
	}
	if _, err := git(ctx, destination, 4096, "init", "--quiet", "--template=", "--initial-branch=main", "--object-format="+format); err != nil {
		return err
	}
	// Fixed local config only. No hooks, credential helpers or remotes.
	for _, kv := range [][2]string{{"core.hooksPath", "/dev/null"}, {"core.autocrlf", "false"}, {"core.filemode", "true"}, {"core.logAllRefUpdates", "false"}, {"protocol.allow", "never"}} {
		if _, err := git(ctx, destination, 4096, "config", "--local", kv[0], kv[1]); err != nil {
			return err
		}
	}
	var index bytes.Buffer
	for _, f := range b.Files {
		oid, err := gitInput(ctx, destination, 256, f.Data, "hash-object", "-w", "--no-filters", "--stdin")
		if err != nil {
			return err
		}
		h := objectHash("blob", f.Data, len(b.Commit))
		if strings.TrimSpace(string(oid)) != h {
			return ErrInvalid
		}
		fmt.Fprintf(&index, "%s %s\t%s\x00", f.Mode, h, f.Path)
	}
	if _, err := gitInput(ctx, destination, 4096, index.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return err
	}
	tree, err := git(ctx, destination, 256, "write-tree")
	if err != nil || strings.TrimSpace(string(tree)) != b.Tree {
		return ErrInvalid
	}
	id, err := gitInput(ctx, destination, 256, b.CommitObject, "hash-object", "-w", "-t", "commit", "--stdin")
	if err != nil || strings.TrimSpace(string(id)) != b.Commit {
		return ErrInvalid
	}
	// Preserve the exact parent IDs in the commit object, but mark the starting
	// commit shallow when ancestry exists. Never fabricate parents.
	header, _, _ := strings.Cut(string(b.CommitObject), "\n\n")
	for _, line := range strings.Split(header, "\n") {
		if strings.HasPrefix(line, "parent ") {
			if err = os.WriteFile(filepath.Join(destination, ".git", "shallow"), []byte(b.Commit+"\n"), 0600); err != nil {
				return err
			}
			break
		}
	}
	if _, err = git(ctx, destination, 4096, "update-ref", "refs/heads/main", b.Commit); err != nil {
		return err
	}
	head, err := git(ctx, destination, 256, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != b.Commit {
		return ErrInvalid
	}
	// Do not silently normalize source using checkout filters. Refuse trees
	// whose exact raw bytes would appear modified under the reviewed Git setup.
	status, err := git(ctx, destination, MaxFiles*1024, "status", "--porcelain", "--untracked-files=all")
	if err != nil || len(status) != 0 {
		return ErrInvalid
	}
	ok = true
	return nil
}
