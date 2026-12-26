package dependency

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oorrwullie/holodeck/snapshot"
)

type bounded struct {
	buf   bytes.Buffer
	limit int
}

func (b *bounded) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, ErrInvalid
	}
	return b.buf.Write(p)
}
func goCommand(ctx context.Context, goPath, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, goPath, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 2 * time.Second
	var out bounded
	out.limit = MaxManifest * 4
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	if e := cmd.Run(); e != nil {
		return nil, errors.New("offline Go dependency command failed")
	}
	return out.buf.Bytes(), nil
}
func lockedSums(data []byte) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 || !strings.HasPrefix(f[2], "h1:") {
			return nil, ErrInvalid
		}
		raw, e := base64.StdEncoding.DecodeString(strings.TrimPrefix(f[2], "h1:"))
		if e != nil || len(raw) != 32 || base64.StdEncoding.EncodeToString(raw) != strings.TrimPrefix(f[2], "h1:") {
			return nil, ErrInvalid
		}
		key := f[0] + " " + f[1]
		if _, ok := out[key]; ok {
			return nil, ErrInvalid
		}
		out[key] = f[2]
	}
	return out, nil
}

type downloaded struct {
	Path, Version, Info, GoMod, Zip, Sum, GoModSum, Error string
}

// Build creates a new artifact directory from a reviewed local file proxy and
// exact Git snapshot. It runs only Go's module metadata/download commands in a
// fresh private cache; it never builds or runs repository code. No network
// proxy, direct VCS access, automatic toolchain download or inherited config.
func Build(ctx context.Context, goPath, localProxy, destination string, b snapshot.Bundle) (Manifest, string, error) {
	var m Manifest
	if !filepath.IsAbs(goPath) || !filepath.IsAbs(localProxy) || !filepath.IsAbs(destination) || strings.ContainsAny(localProxy, ",|\x00\r\n") {
		return m, "", ErrInvalid
	}
	proxyInfo, e := os.Stat(localProxy)
	if e != nil || !proxyInfo.IsDir() {
		return m, "", ErrInvalid
	}
	goInfo, e := os.Stat(goPath)
	if e != nil || !goInfo.Mode().IsRegular() {
		return m, "", ErrInvalid
	}
	mod, sum, e := source(b)
	if e != nil {
		return m, "", e
	}
	sums, e := lockedSums(sum)
	if e != nil {
		return m, "", e
	}
	if _, e = os.Lstat(destination); !errors.Is(e, os.ErrNotExist) {
		return m, "", ErrInvalid
	}
	temp, e := os.MkdirTemp("", "holodeck-deps-")
	if e != nil {
		return m, "", e
	}
	// Native Go extracts module directories read-only; the private temp cache
	// uses -modcacherw so cleanup does not require walking outside owned paths.
	defer os.RemoveAll(temp)
	for _, d := range []string{"source", "home", "modcache", "buildcache", "tmp"} {
		if e = os.Mkdir(filepath.Join(temp, d), 0700); e != nil {
			return m, "", e
		}
	}
	src := filepath.Join(temp, "source")
	cache := filepath.Join(temp, "modcache")
	if e = os.WriteFile(filepath.Join(src, "go.mod"), mod, 0600); e != nil {
		return m, "", e
	}
	if len(sum) > 0 {
		if e = os.WriteFile(filepath.Join(src, "go.sum"), sum, 0600); e != nil {
			return m, "", e
		}
	}
	proxy := (&url.URL{Scheme: "file", Path: localProxy}).String()
	env := []string{"PATH=" + filepath.Dir(goPath), "HOME=" + filepath.Join(temp, "home"), "GOMODCACHE=" + cache, "GOCACHE=" + filepath.Join(temp, "buildcache"), "TMPDIR=" + filepath.Join(temp, "tmp"), "GOPROXY=" + proxy, "GOSUMDB=off", "GOPRIVATE=", "GONOPROXY=none", "GONOSUMDB=none", "GOTOOLCHAIN=local", "GOWORK=off", "GOENV=off", "GOFLAGS=-modcacherw", "GOVCS=*:off", "GOTELEMETRY=off", "GIT_TERMINAL_PROMPT=0", "CGO_ENABLED=0"}
	version, e := goCommand(ctx, goPath, temp, env, "version")
	if e != nil {
		return m, "", e
	}
	m = Manifest{Version: Version, GoModSHA256: Digest(mod), GoSumSHA256: Digest(sum), Toolchain: strings.TrimSpace(string(version)), Files: []File{}}
	edit, e := goCommand(ctx, goPath, src, env, "mod", "edit", "-json")
	if e != nil {
		return m, "", e
	}
	var config struct {
		Replace []json.RawMessage
		Require []struct{ Path, Version string }
	}
	if json.Unmarshal(edit, &config) != nil || len(config.Replace) != 0 {
		return m, "", ErrInvalid
	}
	// Modern tidy go.mod files declare the selected direct and indirect
	// build requirements. Download those, not "all" (which also downloads
	// unrelated transitive/test-only modules and can demand sums that tidy
	// intentionally removes). Each selected triplet is still fully locked.
	required := make(map[string]bool, len(config.Require))
	for _, r := range config.Require {
		key := r.Path + " " + r.Version
		if r.Path == "" || r.Version == "" || required[key] || len(required) >= MaxFiles/3 {
			return m, "", ErrInvalid
		}
		if sums[key] == "" || sums[key+"/go.mod"] == "" {
			return m, "", fmt.Errorf("%w: selected module checksum missing", ErrIntegrity)
		}
		required[key] = true
	}
	raw, e := goCommand(ctx, goPath, src, env, "mod", "download", "-json")
	if e != nil {
		return m, "", e
	}
	current, e := os.ReadFile(filepath.Join(src, "go.mod"))
	if e != nil || !bytes.Equal(current, mod) {
		return m, "", ErrIntegrity
	}
	current, e = os.ReadFile(filepath.Join(src, "go.sum"))
	if errors.Is(e, os.ErrNotExist) {
		current = nil
		e = nil
	}
	if e != nil || !bytes.Equal(current, sum) {
		return m, "", fmt.Errorf("%w: dependency acquisition changed committed go.sum", ErrIntegrity)
	}
	// Publish only a new complete verified artifact. Build in a temporary sibling
	// directory; never overwrite an existing reviewed artifact.
	staging, e := os.MkdirTemp(filepath.Dir(destination), ".holodeck-deps-")
	if e != nil {
		return m, "", e
	}
	defer os.RemoveAll(staging)
	if e = os.Mkdir(filepath.Join(staging, "proxy"), 0700); e != nil {
		return m, "", e
	}
	downloadRoot := filepath.Join(cache, "cache", "download")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	seen := map[string]bool{}
	var total int64
	for {
		var d downloaded
		e = decoder.Decode(&d)
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil || d.Error != "" || d.Path == "" || d.Version == "" || d.Sum == "" || d.GoModSum == "" || sums[d.Path+" "+d.Version] != d.Sum || sums[d.Path+" "+d.Version+"/go.mod"] != d.GoModSum {
			return m, "", ErrIntegrity
		}
		key := d.Path + " " + d.Version
		if !required[key] {
			return m, "", fmt.Errorf("%w: unexpected or duplicate selected module", ErrIntegrity)
		}
		delete(required, key)
		for _, part := range []struct{ name, suffix string }{{d.Info, ".info"}, {d.GoMod, ".mod"}, {d.Zip, ".zip"}} {
			if !filepath.IsAbs(part.name) {
				return m, "", ErrInvalid
			}
			rel, e := filepath.Rel(downloadRoot, part.name)
			rel = filepath.ToSlash(rel)
			if e != nil || !validPath(rel) || !strings.HasSuffix(rel, part.suffix) || seen[rel] || len(m.Files) >= MaxFiles {
				return m, "", ErrInvalid
			}
			seen[rel] = true
			root, e := os.OpenRoot(downloadRoot)
			if e != nil {
				return m, "", e
			}
			limit := int64(MaxFile)
			if part.suffix != ".zip" {
				limit = 1 << 20
			}
			data, e := readRegular(root, rel, limit)
			root.Close()
			if e != nil {
				return m, "", e
			}
			total += int64(len(data))
			if total > MaxArtifact {
				return m, "", ErrInvalid
			}
			target := filepath.Join(staging, "proxy", filepath.FromSlash(rel))
			if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
				return m, "", e
			}
			if e = os.WriteFile(target, data, 0600); e != nil {
				return m, "", e
			}
			m.Files = append(m.Files, File{Path: rel, Size: int64(len(data)), SHA256: Digest(data)})
		}
	}
	if len(required) != 0 {
		return m, "", fmt.Errorf("%w: selected module missing from download", ErrIntegrity)
	}
	digest, e := writeManifest(staging, m)
	if e != nil {
		return m, "", e
	}
	verified, got, e := VerifyFor(staging, b)
	if e != nil || got != digest {
		return m, "", ErrIntegrity
	}
	// Check again before rename. The operator must own the destination parent;
	// do not concurrently build into the same destination.
	if _, e = os.Lstat(destination); !errors.Is(e, os.ErrNotExist) {
		return m, "", ErrInvalid
	}
	if e = os.Rename(staging, destination); e != nil {
		return m, "", e
	}
	return verified, digest, nil
}
