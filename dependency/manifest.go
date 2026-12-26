// Package dependency seals a reviewed local Go module proxy for offline use.
// The source of trust is the exact committed go.mod/go.sum and the separately
// selected artifact digest; the proxy is never a network endpoint.
package dependency

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/oorrwullie/holodeck/snapshot"
)

const (
	Version     = 1
	ImageRoot   = "/opt/holodeck/dependencies"
	ProxyURL    = "file:///opt/holodeck/dependencies/proxy"
	MaxFiles    = 3072
	MaxArtifact = 256 << 20
	MaxFile     = 64 << 20
	MaxManifest = 2 << 20
)

var ErrInvalid = errors.New("invalid or unsupported dependency artifact")
var ErrIntegrity = errors.New("dependency artifact integrity mismatch")

type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type Manifest struct {
	Version     int    `json:"version"`
	GoModSHA256 string `json:"go_mod_sha256"`
	GoSumSHA256 string `json:"go_sum_sha256"`
	Toolchain   string `json:"toolchain"`
	Files       []File `json:"files"`
}

func Digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func ValidDigest(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}
func source(b snapshot.Bundle) (mod, sum []byte, err error) {
	if err = b.Verify(); err != nil {
		return nil, nil, err
	}
	for _, f := range b.Files {
		switch f.Path {
		case "go.mod":
			mod = f.Data
		case "go.sum":
			sum = f.Data
		}
	}
	if len(mod) == 0 {
		return nil, nil, ErrInvalid
	}
	return mod, sum, nil
}
func validPath(p string) bool {
	if len(p) < 1 || len(p) > 1024 || !utf8.ValidString(p) || path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\\\x00\r\n") {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) < 3 || parts[len(parts)-2] != "@v" {
		return false
	}
	for _, s := range parts {
		if s == "" || s == "." || s == ".." || len(s) > 255 || strings.HasPrefix(s, ".") {
			return false
		}
	}
	return strings.HasSuffix(p, ".zip") || strings.HasSuffix(p, ".mod") || strings.HasSuffix(p, ".info")
}

// ToolchainRelease compares the Go release, not the preparation machine's
// OS or architecture. The validator also reports its full observed version.
func ToolchainRelease(version string) string {
	fields := strings.Fields(version)
	if len(fields) != 4 || fields[0] != "go" || fields[1] != "version" || !strings.HasPrefix(fields[2], "go1.") || !strings.Contains(fields[3], "/") {
		return ""
	}
	return fields[2]
}
func (m Manifest) valid() bool {
	if m.Version != Version || !ValidDigest(m.GoModSHA256) || !ValidDigest(m.GoSumSHA256) || ToolchainRelease(m.Toolchain) == "" || len(m.Toolchain) > 256 || strings.ContainsAny(m.Toolchain, "\r\n\x00") || m.Files == nil || len(m.Files) > MaxFiles {
		return false
	}
	var total int64
	groups := map[string]uint8{}
	for i, f := range m.Files {
		if !validPath(f.Path) || f.Size <= 0 || f.Size > MaxFile || !ValidDigest(f.SHA256) || i > 0 && m.Files[i-1].Path >= f.Path {
			return false
		}
		if !strings.HasSuffix(f.Path, ".zip") && f.Size > 1<<20 {
			return false
		}
		ext := path.Ext(f.Path)
		base := strings.TrimSuffix(f.Path, ext)
		bit := map[string]uint8{".info": 1, ".mod": 2, ".zip": 4}[ext]
		groups[base] |= bit
		total += f.Size
		if total > MaxArtifact {
			return false
		}
	}
	for _, bits := range groups {
		if bits != 7 {
			return false
		}
	}
	return true
}
func readRegular(root *os.Root, name string, limit int64) ([]byte, error) {
	st, e := root.Lstat(name)
	if e != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, ErrInvalid
	}
	f, e := root.Open(name)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || !os.SameFile(st, info) {
		return nil, ErrInvalid
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) != info.Size() || int64(len(b)) > limit {
		return nil, ErrIntegrity
	}
	return b, nil
}
func hashFile(root *os.Root, name string, expected File) error {
	st, e := root.Lstat(name)
	if e != nil || !st.Mode().IsRegular() || st.Size() != expected.Size {
		return ErrIntegrity
	}
	f, e := root.Open(name)
	if e != nil {
		return e
	}
	defer f.Close()
	after, e := f.Stat()
	if e != nil || !after.Mode().IsRegular() || !os.SameFile(st, after) {
		return ErrIntegrity
	}
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, expected.Size+1))
	if e != nil || n != expected.Size || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return ErrIntegrity
	}
	return nil
}

// Verify checks the canonical manifest, exact file set and every raw proxy
// object. Artifact directories are trusted build inputs or a read-only image;
// same-UID writable directories are not a trust boundary.
func Verify(directory string) (Manifest, string, error) {
	var m Manifest
	st, e := os.Lstat(directory)
	if e != nil || !st.IsDir() {
		return m, "", ErrInvalid
	}
	root, e := os.OpenRoot(directory)
	if e != nil {
		return m, "", e
	}
	defer root.Close()
	raw, e := readRegular(root, "manifest.json", MaxManifest)
	if e != nil {
		return m, "", e
	}
	if json.Unmarshal(raw, &m) != nil || !m.valid() {
		return m, "", ErrInvalid
	}
	canonical, e := json.Marshal(m)
	if e != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return m, "", ErrInvalid
	}
	expected := map[string]File{}
	dirs := map[string]bool{".": true, "proxy": true}
	for _, f := range m.Files {
		name := "proxy/" + f.Path
		expected[name] = f
		for d := path.Dir(name); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	seen := 0
	proxySeen := false
	e = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if !dirs[name] {
				return ErrIntegrity
			}
			if name == "proxy" {
				proxySeen = true
			}
			return nil
		}
		if name == "manifest.json" {
			if !d.Type().IsRegular() {
				return ErrIntegrity
			}
			return nil
		}
		f, ok := expected[name]
		if !ok || !d.Type().IsRegular() {
			return ErrIntegrity
		}
		if e := hashFile(root, name, f); e != nil {
			return e
		}
		seen++
		return nil
	})
	if e != nil || seen != len(expected) || !proxySeen {
		return m, "", ErrIntegrity
	}
	return m, Digest(raw), nil
}

// VerifyFor binds the artifact to the exact module inputs in a source bundle.
// The toolchain version is also checked by the validator before any workload.
func VerifyFor(directory string, b snapshot.Bundle) (Manifest, string, error) {
	m, d, e := Verify(directory)
	if e != nil {
		return m, "", e
	}
	mod, sum, e := source(b)
	if e != nil || Digest(mod) != m.GoModSHA256 || Digest(sum) != m.GoSumSHA256 {
		return m, "", ErrIntegrity
	}
	return m, d, nil
}
func writeManifest(directory string, m Manifest) (string, error) {
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	if !m.valid() {
		return "", ErrInvalid
	}
	raw, e := json.Marshal(m)
	if e != nil || len(raw) >= MaxManifest {
		return "", ErrInvalid
	}
	raw = append(raw, '\n')
	if e = os.WriteFile(filepath.Join(directory, "manifest.json"), raw, 0600); e != nil {
		return "", e
	}
	return Digest(raw), nil
}
