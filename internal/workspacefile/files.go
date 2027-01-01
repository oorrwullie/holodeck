// Package workspacefile implements the image-local helper. The sandbox, not
// this helper, is the isolation boundary: same-UID workload code can modify
// workspace contents, including staging files.
package workspacefile

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/oorrwullie/holodeck/snapshot"
	"github.com/oorrwullie/holodeck/transfer"
)

type manifest struct {
	Path string        `json:"path"`
	File transfer.File `json:"file"`
}

func parseInt(s string) (int, error) {
	n, e := strconv.Atoi(s)
	if e != nil || n < 0 || strconv.Itoa(n) != s {
		return 0, transfer.ErrInvalid
	}
	return n, nil
}
func readRegular(root *os.Root, name string) (*os.File, os.FileInfo, error) {
	before, e := root.Lstat(name)
	if e != nil {
		return nil, nil, e
	}
	if !before.Mode().IsRegular() || before.Size() > transfer.MaxFile {
		return nil, nil, transfer.ErrInvalid
	}
	f, e := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, nil, e
	}
	after, e := f.Stat()
	if e != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) || after.Size() > transfer.MaxFile {
		f.Close()
		return nil, nil, transfer.ErrInvalid
	}
	return f, after, nil
}
func readBound(root *os.Root, name string, limit int) ([]byte, error) {
	f, _, e := readRegular(root, name)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if e != nil {
		return nil, e
	}
	if len(data) > limit {
		return nil, transfer.ErrInvalid
	}
	return data, nil
}
func metadata(root *os.Root, name string) (transfer.File, error) {
	f, st, e := readRegular(root, name)
	if e != nil {
		return transfer.File{}, e
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, transfer.MaxFile+1))
	if e != nil || n > transfer.MaxFile || n != st.Size() {
		return transfer.File{}, transfer.ErrIntegrity
	}
	return transfer.File{Size: int(n), SHA256: hex.EncodeToString(h.Sum(nil)), Executable: st.Mode()&0100 != 0}, nil
}
func stage(token string) (string, error) {
	if !transfer.ValidDigest(token) {
		return "", transfer.ErrInvalid
	}
	return path.Join(transfer.Stage, token), nil
}
func descriptor(args []string) (manifest, error) {
	if len(args) != 4 || !transfer.ValidPath(args[0]) {
		return manifest{}, transfer.ErrInvalid
	}
	n, e := parseInt(args[1])
	if e != nil {
		return manifest{}, e
	}
	f := transfer.File{Size: n, SHA256: args[2], Executable: args[3] == "x"}
	if !f.Valid() || args[3] != "x" && args[3] != "r" {
		return manifest{}, transfer.ErrInvalid
	}
	return manifest{Path: args[0], File: f}, nil
}
func load(root *os.Root, dir string) (manifest, error) {
	raw, e := readBound(root, path.Join(dir, "manifest"), 2048)
	if e != nil {
		return manifest{}, e
	}
	var m manifest
	if e = json.Unmarshal(raw, &m); e != nil || !m.File.Valid() || !transfer.ValidPath(m.Path) {
		return manifest{}, transfer.ErrInvalid
	}
	canonical, _ := json.Marshal(m)
	if !bytes.Equal(raw, canonical) {
		return manifest{}, transfer.ErrInvalid
	}
	return m, nil
}

// writeOnce permits identical application-level retries without replacing
// staged data. O_EXCL prevents overwriting or following a final symlink.
func writeOnce(root *os.Root, name string, data []byte) error {
	f, e := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(e, os.ErrExist) {
		old, e := readBound(root, name, len(data))
		if e != nil || !bytes.Equal(old, data) {
			return transfer.ErrIntegrity
		}
		return nil
	}
	if e != nil {
		return e
	}
	if _, e = f.Write(data); e != nil {
		f.Close()
		return e
	}
	return f.Close()
}
func atomicFile(root *os.Root, dir, destination string, data []byte, executable bool) error {
	if !transfer.ValidPath(destination) || len(data) > transfer.MaxFile {
		return transfer.ErrInvalid
	}
	var token [16]byte
	if _, e := rand.Read(token[:]); e != nil {
		return e
	}
	tmp := path.Join(dir, "tmp-"+hex.EncodeToString(token[:]))
	f, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer root.Remove(tmp)
	mode := os.FileMode(0600)
	if executable {
		mode = 0700
	}
	if _, e = f.Write(data); e != nil {
		f.Close()
		return e
	}
	if e = f.Chmod(mode); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = root.MkdirAll(path.Dir(destination), 0700); e != nil {
		return e
	}
	// No host pathname or archive extraction; rename within the opened root.
	return root.Rename(tmp, destination)
}

func Run(ctx context.Context, rootPath string, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return transfer.ErrInvalid
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	root, e := os.OpenRoot(rootPath)
	if e != nil {
		return e
	}
	defer root.Close()
	switch args[0] {
	case "list":
		if len(args) != 2 || (args[1] != "." && !transfer.ValidPath(args[1])) {
			return transfer.ErrInvalid
		}
		before, e := root.Lstat(args[1])
		if e != nil || !before.IsDir() {
			return transfer.ErrInvalid
		}
		f, e := root.OpenFile(args[1], os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if e != nil {
			return e
		}
		defer f.Close()
		after, e := f.Stat()
		if e != nil || !after.IsDir() || !os.SameFile(before, after) {
			return transfer.ErrInvalid
		}
		entries, e := f.ReadDir(transfer.MaxEntries + 1)
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		if len(entries) > transfer.MaxEntries {
			return transfer.ErrInvalid
		}
		output := make([]transfer.Entry, 0, len(entries))
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), transfer.Stage) {
				continue
			}
			info, e := root.Lstat(path.Join(args[1], entry.Name()))
			if e != nil {
				return e
			}
			kind := "other"
			switch {
			case info.Mode().IsRegular():
				kind = "file"
			case info.IsDir():
				kind = "directory"
			case info.Mode()&os.ModeSymlink != 0:
				kind = "symlink"
			}
			item := transfer.Entry{Name: entry.Name(), Kind: kind, Size: info.Size(), Executable: kind == "file" && info.Mode()&0100 != 0}
			if !item.Valid() {
				return transfer.ErrInvalid
			}
			output = append(output, item)
		}
		sort.Slice(output, func(i, j int) bool { return output[i].Name < output[j].Name })
		raw, e := json.Marshal(output)
		if e != nil || len(raw) >= transfer.ReadChunk {
			return transfer.ErrInvalid
		}
		_, e = out.Write(append(raw, '\n'))
		return e
	case "stat":
		if len(args) != 2 || !transfer.ValidPath(args[1]) {
			return transfer.ErrInvalid
		}
		m, e := metadata(root, args[1])
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(m)
	case "read":
		if len(args) != 4 || !transfer.ValidPath(args[1]) {
			return transfer.ErrInvalid
		}
		off, e := parseInt(args[2])
		if e != nil {
			return e
		}
		n, e := parseInt(args[3])
		if e != nil || n <= 0 || n > transfer.ReadChunk || off > transfer.MaxFile-n {
			return transfer.ErrInvalid
		}
		f, st, e := readRegular(root, args[1])
		if e != nil {
			return e
		}
		defer f.Close()
		if int64(off+n) > st.Size() {
			return transfer.ErrIntegrity
		}
		buf := make([]byte, n)
		if _, e = f.ReadAt(buf, int64(off)); e != nil {
			return e
		}
		_, e = out.Write(buf)
		return e
	case "begin":
		if len(args) != 6 {
			return transfer.ErrInvalid
		}
		dir, e := stage(args[1])
		if e != nil {
			return e
		}
		m, e := descriptor(args[2:])
		if e != nil {
			return e
		}
		if e = root.MkdirAll(dir, 0700); e != nil {
			return e
		}
		raw, _ := json.Marshal(m)
		return writeOnce(root, path.Join(dir, "manifest"), raw)
	case "chunk":
		if len(args) != 3 {
			return transfer.ErrInvalid
		}
		dir, e := stage(args[1])
		if e != nil {
			return e
		}
		m, e := load(root, dir)
		if e != nil {
			return e
		}
		idx, e := parseInt(args[2])
		if e != nil {
			return e
		}
		n := m.File.ChunkSize(idx)
		if n < 0 {
			return transfer.ErrInvalid
		}
		data, e := io.ReadAll(io.LimitReader(in, int64(n)+1))
		if e != nil || len(data) != n {
			return transfer.ErrIntegrity
		}
		return writeOnce(root, path.Join(dir, "chunk-"+strconv.Itoa(idx)), data)
	case "commit":
		if len(args) != 2 {
			return transfer.ErrInvalid
		}
		dir, e := stage(args[1])
		if e != nil {
			return e
		}
		m, e := load(root, dir)
		if e != nil {
			return e
		}
		var token [16]byte
		if _, e = rand.Read(token[:]); e != nil {
			return e
		}
		tmp := path.Join(dir, "tmp-"+hex.EncodeToString(token[:]))
		f, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		defer root.Remove(tmp)
		defer f.Close()
		h := sha256.New()
		w := io.MultiWriter(f, h)
		total := 0
		for i := 0; i < m.File.Chunks(); i++ {
			if e = ctx.Err(); e != nil {
				return e
			}
			n := m.File.ChunkSize(i)
			chunk, e := readBound(root, path.Join(dir, "chunk-"+strconv.Itoa(i)), n)
			if e != nil || len(chunk) != n {
				return transfer.ErrIntegrity
			}
			if _, e = w.Write(chunk); e != nil {
				return e
			}
			total += len(chunk)
		}
		if total != m.File.Size || hex.EncodeToString(h.Sum(nil)) != m.File.SHA256 {
			return transfer.ErrIntegrity
		}
		if m.File.Executable {
			if e = f.Chmod(0700); e != nil {
				return e
			}
		}
		if e = f.Close(); e != nil {
			return e
		}
		if e = root.MkdirAll(path.Dir(m.Path), 0700); e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if e = root.Rename(tmp, m.Path); e != nil {
			return e
		}
		// Commit already happened; failure to reclaim stage is not a false failed write.
		// It remains within the bounded tmpfs and expires with the workspace.
		_ = root.RemoveAll(dir)
		return json.NewEncoder(out).Encode(m.File)
	case "restore":
		// Top-level new destination only; source is an ordinary bounded
		// workspace file. Caller pins both Git IDs and exact wire digest.
		if len(args) != 6 || !transfer.ValidPath(args[1]) || !transfer.ValidPath(args[5]) ||
			strings.Contains(args[5], "/") || strings.EqualFold(args[5], ".git") || !transfer.ValidDigest(args[4]) {
			return transfer.ErrInvalid
		}
		source, st, e := readRegular(root, args[1])
		if e != nil {
			return e
		}
		defer source.Close()
		if st.Size() > snapshot.MaxEncoded {
			return transfer.ErrInvalid
		}
		if e = snapshot.Restore(ctx, source, args[2], args[3], args[4], filepath.Join(rootPath, args[5])); e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(map[string]string{"commit": args[2], "tree": args[3], "bundle_sha256": args[4], "repository": args[5]})
	case "capture":
		if len(args) != 6 || !transfer.ValidPath(args[2]) || !transfer.ValidPath(args[5]) {
			return transfer.ErrInvalid
		}
		dir, e := stage(args[1])
		if e != nil {
			return e
		}
		repo, e := root.Stat(args[2])
		if e != nil || !repo.IsDir() {
			return transfer.ErrInvalid
		}
		// Capture runs inside the same sandbox using its reviewed Git executable.
		// The consumer independently checks exact commit/tree and bundle digest.
		b, e := snapshot.Capture(ctx, filepath.Join(rootPath, filepath.FromSlash(args[2])), args[3])
		if e != nil {
			return e
		}
		if b.Tree != args[4] {
			return transfer.ErrIntegrity
		}
		if e = root.MkdirAll(dir, 0700); e != nil {
			return e
		}
		var token [16]byte
		if _, e = rand.Read(token[:]); e != nil {
			return e
		}
		tmp := path.Join(dir, "tmp-"+hex.EncodeToString(token[:]))
		file, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		defer func() { _ = root.Remove(tmp) }()
		h := sha256.New()
		e = b.EncodeTo(io.MultiWriter(file, h))
		st, statErr := file.Stat()
		closeErr := file.Close()
		if e != nil {
			return e
		}
		if statErr != nil {
			return statErr
		}
		if closeErr != nil {
			return closeErr
		}
		if st.Size() > transfer.MaxFile {
			return transfer.ErrInvalid
		}
		if e = root.MkdirAll(path.Dir(args[5]), 0700); e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if e = root.Rename(tmp, args[5]); e != nil {
			return e
		}
		_ = root.RemoveAll(dir)
		return json.NewEncoder(out).Encode(transfer.File{Size: int(st.Size()), SHA256: hex.EncodeToString(h.Sum(nil))})
	default:
		return fmt.Errorf("%w: unknown operation", transfer.ErrInvalid)
	}
}
