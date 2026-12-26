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
	"github.com/oorrwullie/holodeck/internal/postgresfixture"
	"github.com/oorrwullie/holodeck/snapshot"
)

const Profile = "go-offline-v2"
const ReportVersion = 3
const PostgresProfile = "go-postgres17-offline-v1"
const PostgresReportVersion = 4

// Spec identifies a reviewed recipe, never caller-supplied commands or settings.
type Spec struct {
	Name, Command, PostgresVersion string
	Version                        int
	Checks                         []string
}

func ProfileSpec(profile string) (Spec, bool) {
	names := []string{"format", "vet", "test", "build-arm64"}
	switch profile {
	case "", Profile:
		return Spec{Name: Profile, Command: "/holodeck-go-validate", Version: ReportVersion, Checks: names}, true
	case PostgresProfile:
		return Spec{Name: PostgresProfile, Command: "/holodeck-go-postgres-validate", Version: PostgresReportVersion, PostgresVersion: postgresfixture.Version, Checks: append(names, "postgres-race")}, true
	default:
		return Spec{}, false
	}
}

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
	PostgresVersion  string  `json:"postgres_version,omitempty"`
	Checks           []Check `json:"checks"`
}

func (r Report) Passed() bool {
	spec, ok := ProfileSpec(r.Profile)
	if !ok || r.Profile != spec.Name || r.Version != spec.Version || r.PostgresVersion != spec.PostgresVersion || len(r.Checks) != len(spec.Checks) {
		return false
	}
	for i, name := range spec.Checks {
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
	return validateProfile(ctx, in, workspace, artifact, run, Profile, nil)
}

// RunPostgres uses a separate reviewed image and a disposable socket-only
// PostgreSQL fixture. The fixture is never a production database.
func RunPostgres(ctx context.Context, in io.Reader, workspace string) (Report, error) {
	if workspace != postgresfixture.Workspace {
		return Report{}, errors.New("postgres validator requires fixed workspace")
	}
	return validateProfile(ctx, in, workspace, dependency.ImageRoot, runCommand, PostgresProfile,
		func(ctx context.Context, action string) error {
			return postgresfixture.Run(ctx, []string{action}, io.Discard)
		})
}

type fixtureControl func(context.Context, string) error

func postgresEnv(env []string) []string {
	for i, entry := range env {
		if entry == "CGO_ENABLED=0" {
			env[i] = "CGO_ENABLED=1"
		}
		if strings.HasPrefix(entry, "PATH=") {
			env[i] = "PATH=" + ToolchainPath + ":" + postgresfixture.BinaryDir + ":/usr/bin:/bin"
		}
	}
	return append(env, "HOLODECK_TEST_DATABASE_URL="+postgresfixture.DSN,
		"SMIDDY_TEST_DATABASE_URL="+postgresfixture.DSN,
		"HOLODECK_POSTGRES_VALIDATION=1", "PGHOST="+postgresfixture.Socket,
		"PGPORT=5432", "PGUSER="+postgresfixture.Role, "PGDATABASE="+postgresfixture.Database,
		"PGSSLMODE=disable", "PGCONNECT_TIMEOUT=5")
}

func validateProfile(ctx context.Context, in io.Reader, workspace, artifact string, run runner, profile string, fixture fixtureControl) (Report, error) {
	spec, ok := ProfileSpec(profile)
	if !ok || (spec.PostgresVersion != "" && fixture == nil) {
		return Report{}, errors.New("unknown or unavailable validation profile")
	}
	b, digest, err := snapshot.Decode(in)
	if err != nil {
		return Report{}, err
	}
	manifest, dependencyDigest, err := dependency.VerifyFor(artifact, b)
	if err != nil {
		return Report{}, fmt.Errorf("dependency artifact: %w", err)
	}
	proxyURL := (&url.URL{Scheme: "file", Path: filepath.Join(artifact, "proxy")}).String()
	report := Report{Version: spec.Version, Profile: spec.Name, Commit: b.Commit, Tree: b.Tree, BundleSHA256: digest, DependencySHA256: dependencyDigest}
	// Probe the pinned toolchain outside the source directory.
	version := run(ctx, invocation{path: ToolchainPath + "/go", args: []string{"version"}, env: fixedEnv(workspace, proxyURL, false), dir: workspace})
	if version.err != nil || version.truncated || len(version.diagnostic) > 256 || !strings.HasPrefix(string(version.diagnostic), "go version ") {
		return report, errors.New("pinned Go toolchain unavailable")
	}
	report.Toolchain = strings.TrimSpace(string(version.diagnostic))
	if release := dependency.ToolchainRelease(report.Toolchain); release == "" || release != dependency.ToolchainRelease(manifest.Toolchain) {
		return report, errors.New("dependency artifact Go release mismatch")
	}
	type checkCase struct {
		name, exe string
		args      []string
		arm       bool
	}
	cases := []checkCase{
		{"format", "gofmt", nil, false},
		{"vet", "go", []string{"vet", "./..."}, false},
		{"test", "go", []string{"test", "-count=1", "./..."}, false},
		{"build-arm64", "go", []string{"build", "./..."}, true},
	}
	if spec.PostgresVersion != "" {
		cases = append(cases, checkCase{"postgres-race", "go", []string{"test", "-race", "-count=1", "-p", "1", "./..."}, false})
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
			env := fixedEnv(checkRoot, proxyURL, c.arm)
			if c.name == "postgres-race" {
				// Reject preexisting fixture state instead of reusing a cluster possibly
				// created by earlier source checks.
				if _, e := os.Lstat(filepath.Join(workspace, ".holodeck-postgres")); !errors.Is(e, os.ErrNotExist) {
					return Check{}, errors.New("unexpected existing postgres fixture state")
				}
				if e := fixture(ctx, "start"); e != nil {
					return Check{}, fmt.Errorf("postgres start: %w", e)
				}
				env = postgresEnv(env)
				if e := fixture(ctx, "status"); e != nil {
					// Attempt bounded cleanup; evidence remains incomplete regardless.
					cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
					defer cancel()
					return Check{}, errors.Join(e, fixture(cleanup, "stop"))
				}
			}
			start := time.Now()
			r := run(ctx, invocation{path: ToolchainPath + "/" + c.exe, args: args, env: env, dir: root})
			duration := time.Since(start).Milliseconds()
			if c.name == "postgres-race" {
				health := fixture(ctx, "status")
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
				stop := fixture(cleanup, "stop")
				cancel()
				if e := errors.Join(ctx.Err(), health, stop); e != nil {
					return Check{}, fmt.Errorf("postgres fixture outcome: %w", e)
				}
				report.PostgresVersion = spec.PostgresVersion
			}
			status := "failed"
			if r.code == nil {
				status = "unavailable"
			} else if *r.code == 0 && (c.name != "format" || r.count == 0) {
				status = "passed"
			}
			return Check{Name: c.name, Status: status, ExitCode: r.code, DurationMillis: duration, Diagnostic: r.diagnostic, DiagnosticSHA256: r.digest, DiagnosticBytes: r.count, Truncated: r.truncated}, nil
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
