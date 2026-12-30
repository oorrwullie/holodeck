// Package snapshot defines a bounded, verifiable Git source bundle. It carries
// raw committed blobs, never working-tree files, symlinks, submodules or host paths.
package snapshot

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	MaxEncoded  = 512 << 10
	MaxExpanded = 8 << 20
	MaxFiles    = 1024
	MaxBlob     = 1 << 20
	Version     = 1
)

var ErrInvalid = errors.New("invalid or unsupported Git snapshot")

type File struct {
	Path, Mode string
	Data       []byte
}
type Bundle struct {
	Version      int
	Commit, Tree string
	CommitObject []byte
	Files        []File
}

func validOID(id string, n int) bool {
	if len(id) != n || id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
func validPath(p string) bool {
	if !utf8.ValidString(p) || len(p) == 0 || len(p) > 512 || strings.ContainsAny(p, "\\\x00\r\n") || path.IsAbs(p) || path.Clean(p) != p {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") || len(part) > 255 {
			return false
		}
	}
	return true
}

// Git object identity is a format compatibility check, not a substitute
// for a trusted commit selection. SHA-256 of the entire bundle is separate.
func objectHash(kind string, data []byte, n int) string {
	var h hash.Hash
	if n == 40 {
		h = sha1.New()
	} else {
		h = sha256.New()
	}
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

type node struct {
	files map[string]File
	dirs  map[string]*node
}

func newNode() *node { return &node{files: map[string]File{}, dirs: map[string]*node{}} }
func (t *node) add(f File) error {
	parts := strings.Split(f.Path, "/")
	for _, name := range parts[:len(parts)-1] {
		if _, ok := t.files[name]; ok {
			return ErrInvalid
		}
		if t.dirs[name] == nil {
			t.dirs[name] = newNode()
		}
		t = t.dirs[name]
	}
	name := parts[len(parts)-1]
	if _, ok := t.files[name]; ok || t.dirs[name] != nil {
		return ErrInvalid
	}
	t.files[name] = f
	return nil
}
func (t *node) hash(n int) string {
	var names []string
	for k := range t.files {
		names = append(names, k)
	}
	for k := range t.dirs {
		names = append(names, k+"/")
	}
	sort.Strings(names)
	var data bytes.Buffer
	for _, name := range names {
		mode, id := "", ""
		if strings.HasSuffix(name, "/") {
			name = strings.TrimSuffix(name, "/")
			mode = "40000"
			id = t.dirs[name].hash(n)
		} else {
			f := t.files[name]
			mode = f.Mode
			id = objectHash("blob", f.Data, n)
		}
		fmt.Fprintf(&data, "%s %s\x00", mode, name)
		raw, _ := hex.DecodeString(id)
		data.Write(raw)
	}
	return objectHash("tree", data.Bytes(), n)
}
func (b Bundle) Verify() error {
	n := len(b.Commit)
	if b.Version != Version || (n != 40 && n != 64) || !validOID(b.Commit, n) || !validOID(b.Tree, n) || len(b.CommitObject) == 0 || len(b.CommitObject) > MaxBlob || len(b.Files) > MaxFiles {
		return ErrInvalid
	}
	if objectHash("commit", b.CommitObject, n) != b.Commit {
		return ErrInvalid
	}
	first, _, ok := strings.Cut(string(b.CommitObject), "\n")
	if !ok || first != "tree "+b.Tree {
		return ErrInvalid
	}
	root := newNode()
	total := len(b.CommitObject)
	for _, f := range b.Files {
		total += len(f.Data) + len(f.Path)
		if total > MaxExpanded || len(f.Data) > MaxBlob || !validPath(f.Path) || (f.Mode != "100644" && f.Mode != "100755") {
			return ErrInvalid
		}
		if err := root.add(f); err != nil {
			return err
		}
	}
	if root.hash(n) != b.Tree {
		return ErrInvalid
	}
	return nil
}

// Encode sorts a copy of the file list and emits a deterministic gzip stream.
// No timestamps or untrusted filename metadata enter the encoding.
func (b Bundle) Encode() ([]byte, error) {
	var out bytes.Buffer
	if err := b.EncodeTo(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// EncodeTo writes the existing canonical snapshot format to a destination.
// The caller must discard partial output on error.
func (b Bundle) EncodeTo(dst io.Writer) error {
	if err := b.Verify(); err != nil {
		return err
	}
	b.Files = append([]File(nil), b.Files...)
	sort.Slice(b.Files, func(i, j int) bool { return b.Files[i].Path < b.Files[j].Path })
	raw, err := json.Marshal(b)
	if err != nil || len(raw) > MaxExpanded {
		return ErrInvalid
	}
	bounded := &boundedWriter{dst: dst, remaining: MaxEncoded}
	w := gzip.NewWriter(bounded)
	if _, err = w.Write(raw); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

type boundedWriter struct {
	dst       io.Writer
	remaining int
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, ErrInvalid
	}
	n, err := w.dst.Write(p)
	w.remaining -= n
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}
func Decode(in io.Reader) (Bundle, string, error) {
	var b Bundle
	data, err := io.ReadAll(io.LimitReader(in, MaxEncoded+1))
	if err != nil || len(data) > MaxEncoded {
		return b, "", ErrInvalid
	}
	source := bytes.NewReader(data)
	z, err := gzip.NewReader(source)
	if err != nil {
		return b, "", ErrInvalid
	}
	defer z.Close()
	z.Multistream(false)
	raw, err := io.ReadAll(io.LimitReader(z, MaxExpanded+1))
	if err != nil || len(raw) > MaxExpanded || source.Len() != 0 {
		return b, "", ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err = d.Decode(&b); err != nil {
		return b, "", ErrInvalid
	}
	if d.Decode(new(any)) != io.EOF {
		return b, "", ErrInvalid
	}
	if err = b.Verify(); err != nil {
		return b, "", err
	}
	// Reject redundant/noncanonical encoding at the JSON level (duplicates,
	// alternate key spellings, omitted fields) without requiring compressor version equality.
	normalized, err := json.Marshal(b)
	if err != nil || !bytes.Equal(raw, normalized) {
		return b, "", ErrInvalid
	}
	digest := sha256.Sum256(data)
	return b, hex.EncodeToString(digest[:]), nil
}
