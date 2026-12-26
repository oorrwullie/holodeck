package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Capture reads exact Git objects from a trusted local repository path. The
// caller must supply a full commit ID; refs, working trees and remote fetching
// are not accepted. All Git invocations use raw object plumbing.
func Capture(ctx context.Context, repo, commit string) (Bundle, error) {
	b := Bundle{Version: Version, Commit: commit}
	n := len(commit)
	if repo == "" || (n != 40 && n != 64) || !validOID(commit, n) {
		return b, ErrInvalid
	}
	contents, err := git(ctx, repo, MaxBlob, "cat-file", "commit", commit)
	if err != nil {
		return b, err
	}
	b.CommitObject = contents
	first, _, ok := strings.Cut(string(contents), "\n")
	if !ok || !strings.HasPrefix(first, "tree ") {
		return b, ErrInvalid
	}
	b.Tree = strings.TrimPrefix(first, "tree ")
	if !validOID(b.Tree, n) {
		return b, ErrInvalid
	}
	ls, err := git(ctx, repo, MaxFiles*1024, "ls-tree", "-r", "-z", "--full-tree", b.Tree)
	if err != nil {
		return b, err
	}
	entries := bytes.Split(ls, []byte{0})
	if len(entries) == 0 || len(entries[len(entries)-1]) != 0 {
		return b, ErrInvalid
	}
	entries = entries[:len(entries)-1]
	if len(entries) > MaxFiles {
		return b, ErrInvalid
	}
	total := len(contents)
	for _, line := range entries {
		meta, p, ok := strings.Cut(string(line), "\t")
		fields := strings.Split(meta, " ")
		if !ok || len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") || !validOID(fields[2], n) || !validPath(p) {
			return b, ErrInvalid
		}
		remaining := MaxExpanded - total - len(p)
		if remaining < 0 {
			return b, ErrInvalid
		}
		blob, err := git(ctx, repo, min(MaxBlob, remaining), "cat-file", "blob", fields[2])
		if err != nil {
			return b, err
		}
		if objectHash("blob", blob, n) != fields[2] {
			return b, ErrInvalid
		}
		total += len(blob) + len(p)
		b.Files = append(b.Files, File{Path: p, Mode: fields[0], Data: blob})
	}
	if err = b.Verify(); err != nil {
		return b, err
	}
	return b, nil
}

type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, errors.New("Git object exceeds snapshot bound")
	}
	return b.buf.Write(p)
}
func git(ctx context.Context, repo string, limit int, args ...string) ([]byte, error) {
	return gitInput(ctx, repo, limit, nil, args...)
}

func gitInput(ctx context.Context, repo string, limit int, input []byte, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "--no-replace-objects"}, args...)...)
	// Do not inherit Git redirections, replace refs, credential helpers or config
	// from the invoking environment. No operation fetches source remotely.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_NO_REPLACE_OBJECTS=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="}
	var output boundedBuffer
	output.limit = limit
	cmd.Stdout = &output
	cmd.Stdin = bytes.NewReader(input)
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("Git object read failed: %w", err)
	}
	return output.buf.Bytes(), nil
}
