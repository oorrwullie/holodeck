// Package transfer defines the bounded in-workspace file transfer protocol.
// It is not a host-filesystem API or a cryptographic attestation.
package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path"
	"strings"
	"unicode/utf8"
)

const (
	Command    = "/holodeck-workspace"
	MaxFile    = 8 << 20
	WriteChunk = 512 << 10
	ReadChunk  = 64 << 10
	Stage      = ".holodeck-transfer"
	MaxEntries = 128
)

var ErrInvalid = errors.New("invalid workspace transfer")
var ErrIntegrity = errors.New("workspace transfer integrity mismatch")

type File struct {
	Size       int    `json:"size"`
	SHA256     string `json:"sha256"`
	Executable bool   `json:"executable"`
}

func Digest(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
func ValidDigest(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}
func ValidPath(p string) bool {
	if len(p) == 0 || len(p) > 512 || !utf8.ValidString(p) || path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\\\x00\r\n") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 || strings.EqualFold(part, Stage) {
			return false
		}
	}
	return true
}
func (f File) Valid() bool { return f.Size >= 0 && f.Size <= MaxFile && ValidDigest(f.SHA256) }
func (f File) Chunks() int { return (f.Size + WriteChunk - 1) / WriteChunk }
func (f File) ChunkSize(index int) int {
	if index < 0 || index >= f.Chunks() {
		return -1
	}
	return min(WriteChunk, f.Size-index*WriteChunk)
}

// Entry is one directory item; symlinks and special files are reported but
// never read by the regular-file transfer operations.
type Entry struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Size       int64  `json:"size"`
	Executable bool   `json:"executable"`
}

func (e Entry) Valid() bool {
	return ValidPath(e.Name) && !strings.Contains(e.Name, "/") && e.Size >= 0 && (e.Kind == "file" || e.Kind == "directory" || e.Kind == "symlink" || e.Kind == "other") && (e.Kind == "file" || !e.Executable)
}
