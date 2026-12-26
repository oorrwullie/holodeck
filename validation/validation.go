// Package validation implements the fixed, offline Go checkpoint profile.
// The caller must invoke it only inside an accepted disposable Holodeck sandbox.
package validation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oorrwullie/holodeck/dependency"
	"github.com/oorrwullie/holodeck/snapshot"
)

const Profile = "go-offline-v2"
const ReportVersion = 3
const ToolchainPath = "/usr/local/go/bin"
const DiagnosticLimit = 2048

type Check struct {
	Name             string `json:"name"`
	Status           string `json:"status"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	DurationMillis   int64  `json:"duration_ms"`
	Diagnostic       []byte `json:"diagnostic"`
	DiagnosticSHA256 string `json:"diagnostic_sha256"`
	DiagnosticBytes  int64  `json:"diagnostic_bytes"`
	Truncated        bool   `json:"truncated"`
}
type Report struct {
	Version          int     `json:"version"`
	Profile          string  `json:"profile"`
	Commit           string  `json:"commit"`
	Tree             string  `json:"tree"`
	BundleSHA256     string  `json:"bundle_sha256"`
	Toolchain        string  `json:"toolchain"`
	DependencySHA256 string  `json:"dependency_sha256"`
	Checks           []Check `json:"checks"`
}

func (r Report) Passed() bool {
	if len(r.Checks) != 4 {
		return false
	}
	for i, name := range []string{"format", "vet", "test", "build-arm64"} {
		c := r.Checks[i]
		if c.Name != name || c.Status != "passed" || c.ExitCode == nil || *c.ExitCode != 0 {
			return false
		}
	}
	return true
}

type boundedDiagnostic struct {
	buf   []byte
	hash  hash.Hash
	count int64
}

func (d *boundedDiagnostic) Write(p []byte) (int, error) {
	d.count += int64(len(p))
	d.hash.Write(p)
	n := min(DiagnosticLimit-len(d.buf), len(p))
	d.buf = append(d.buf, p[:n]...)
	return len(p), nil
}

type invocation struct {
	path      string
	args, env []string
	dir       string
}
type result struct {
	code       *int
	diagnostic []byte
	digest     string
	count      int64
	truncated  bool
	err        error
}
type runner func(context.Context, invocation) result

func runCommand(ctx context.Context, i invocation) result {
	d := boundedDiagnostic{hash: sha256.New()}
	cmd := exec.CommandContext(ctx, i.path, i.args...)
	cmd.Dir = i.dir
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = i.env
	cmd.Stdout = &d
	cmd.Stderr = &d
	err := cmd.Run()
	var code *int
	if err == nil {
		n := 0
		code = &n
	} else {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() >= 0 {
			n := exit.ExitCode()
			code = &n
		}
	}
	return result{code: code, diagnostic: d.buf, digest: hex.EncodeToString(d.hash.Sum(nil)), count: d.count, truncated: d.count > int64(len(d.buf)), err: err}
}
func fixedEnv(root, proxyURL string, arm bool) []string {
	env := []string{"PATH=" + ToolchainPath + ":/usr/bin:/bin", "HOME=" + filepath.Join(root, "home"), "GOPATH=" + filepath.Join(root, "gopath"), "GOCACHE=" + filepath.Join(root, "cache"), "TMPDIR=" + filepath.Join(root, "tmp"), "GOMODCACHE=" + filepath.Join(root, "modcache"), "GOPROXY=" + proxyURL, "GOSUMDB=off", "GOPRIVATE=", "GONOPROXY=none", "GONOSUMDB=none", "GOTOOLCHAIN=local", "GOENV=off", "GOFLAGS=-mod=readonly -modcacherw", "GOWORK=off", "GOVCS=*:off", "GOTELEMETRY=off", "CGO_ENABLED=0"}
	if arm {
		env = append(env, "GOOS=linux", "GOARCH=arm64")
	}
	return env
}

// Run verifies a source bundle and invokes only fixed Go commands. It does not
// resolve dependencies from the network or inherit the supervisor environment.
func Run(ctx context.Context, in io.Reader, workspace string) (Report, error) {
	return validate(ctx, in, workspace, dependency.ImageRoot, runCommand)
}
func validate(ctx context.Context, in io.Reader, workspace, artifact string, run runner) (Report, error) {
	b, digest, err := snapshot.Decode(in)
	if err != nil {
		return Report{}, err
	}
	manifest, dependencyDigest, err := dependency.VerifyFor(artifact, b)
	if err != nil {
		return Report{}, fmt.Errorf("dependency artifact: %w", err)
	}
	proxyURL := (&url.URL{Scheme: "file", Path: filepath.Join(artifact, "proxy")}).String()
	report := Report{Version: ReportVersion, Profile: Profile, Commit: b.Commit, Tree: b.Tree, BundleSHA256: digest, DependencySHA256: dependencyDigest}
	// Probe the pinned toolchain outside the source directory.
	version := run(ctx, invocation{path: ToolchainPath + "/go", args: []string{"version"}, env: fixedEnv(workspace, proxyURL, false), dir: workspace})
	if version.err != nil || version.truncated || len(version.diagnostic) > 256 || !strings.HasPrefix(string(version.diagnostic), "go version ") {
		return report, errors.New("pinned Go toolchain unavailable")
	}
	report.Toolchain = strings.TrimSpace(string(version.diagnostic))
	if release := dependency.ToolchainRelease(report.Toolchain); release == "" || release != dependency.ToolchainRelease(manifest.Toolchain) {
		return report, errors.New("dependency artifact Go release mismatch")
	}
	cases := []struct {
		name, exe string
		args      []string
		arm       bool
	}{
		{"format", "gofmt", nil, false},
		{"vet", "go", []string{"vet", "./..."}, false},
		{"test", "go", []string{"test", "-count=1", "./..."}, false},
		{"build-arm64", "go", []string{"build", "./..."}, true},
	}
	for _, c := range cases {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		// Fresh private source, scratch and build cache for every check. Earlier
		// benign source changes must not affect later checks.
		checkRoot, err := os.MkdirTemp(workspace, "check-")
		if err != nil {
			return report, err
		}
		check, err := func() (Check, error) {
			defer os.RemoveAll(checkRoot)
			root, e := b.Materialize(checkRoot)
			if e != nil {
				return Check{}, e
			}
			for _, d := range []string{"home", "gopath", "cache", "tmp", "modcache"} {
				if e = os.Mkdir(filepath.Join(checkRoot, d), 0700); e != nil {
					return Check{}, e
				}
			}
			args := append([]string(nil), c.args...)
			if c.name == "format" {
				args = []string{"-l"}
				for _, f := range b.Files {
					if strings.HasSuffix(f.Path, ".go") {
						args = append(args, "./"+filepath.FromSlash(f.Path))
					}
				}
				if len(args) == 1 {
					return Check{}, errors.New("snapshot contains no Go files")
				}
			}
			start := time.Now()
			r := run(ctx, invocation{path: ToolchainPath + "/" + c.exe, args: args, env: fixedEnv(checkRoot, proxyURL, c.arm), dir: root})
			status := "failed"
			if r.code == nil {
				status = "unavailable"
			} else if *r.code == 0 && (c.name != "format" || r.count == 0) {
				status = "passed"
			}
			return Check{Name: c.name, Status: status, ExitCode: r.code, DurationMillis: time.Since(start).Milliseconds(), Diagnostic: r.diagnostic, DiagnosticSHA256: r.digest, DiagnosticBytes: r.count, Truncated: r.truncated}, nil
		}()
		if err != nil {
			return report, fmt.Errorf("%s setup: %w", c.name, err)
		}
		report.Checks = append(report.Checks, check)
		if check.Status == "unavailable" {
			return report, errors.New("validation command outcome unavailable")
		}
	}
	return report, nil
}
