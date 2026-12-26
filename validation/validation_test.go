package validation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oorrwullie/holodeck/dependency"
	"github.com/oorrwullie/holodeck/snapshot"
)

func fixtureBundle(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"go.mod": "module example.invalid/fixture\n\ngo 1.23\n", "main.go": "package fixture\n\nfunc Add(a, b int) int { return a + b }\n", "main_test.go": "package fixture\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n"} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("%v %s", e, b)
		}
		return strings.TrimSpace(string(b))
	}
	run("init")
	run("config", "user.name", "test")
	run("config", "user.email", "test@example.invalid")
	run("add", ".")
	run("commit", "-m", "fixture")
	b, e := snapshot.Capture(context.Background(), dir, run("rev-parse", "HEAD"))
	if e != nil {
		t.Fatal(e)
	}
	data, e := b.Encode()
	if e != nil {
		t.Fatal(e)
	}
	return data
}
func fixtureArtifact(t *testing.T, data []byte) (string, string, string) {
	t.Helper()
	b, _, e := snapshot.Decode(bytes.NewReader(data))
	if e != nil {
		t.Fatal(e)
	}
	root := filepath.Join(t.TempDir(), "artifact")
	m, d, e := dependency.Build(context.Background(), filepath.Join(runtime.GOROOT(), "bin", "go"), t.TempDir(), root, b)
	if e != nil {
		t.Fatal(e)
	}
	return root, d, m.Toolchain
}
func TestFixedProfileAndFreshSource(t *testing.T) {
	data := fixtureBundle(t)
	artifact, digest, wantToolchain := fixtureArtifact(t, data)
	count := 0
	r, e := validate(context.Background(), bytes.NewReader(data), t.TempDir(), artifact, func(_ context.Context, i invocation) result {
		count++
		n := 0
		if count == 1 {
			return result{code: &n, diagnostic: []byte(wantToolchain + "\n")}
		}
		content, e := os.ReadFile(filepath.Join(i.dir, "main.go"))
		if e != nil || !strings.Contains(string(content), "func Add") {
			t.Fatal("source not fresh")
		}
		// Simulate a check changing its own copy.
		os.WriteFile(filepath.Join(i.dir, "main.go"), []byte("dirty"), 0600)
		env := strings.Join(i.env, "\n")
		for _, v := range []string{"GOPROXY=file://", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly", "CGO_ENABLED=0", "GOVCS=*:off"} {
			if !strings.Contains(env, v) {
				t.Fatal("missing offline env " + v)
			}
		}
		want := [][]string{{"-l", "./main.go", "./main_test.go"}, {"vet", "./..."}, {"test", "-count=1", "./..."}, {"build", "./..."}}
		if strings.Join(i.args, " ") != strings.Join(want[count-2], " ") {
			t.Fatalf("unexpected args %v", i.args)
		}
		if count == 5 && (!strings.Contains(env, "GOOS=linux") || !strings.Contains(env, "GOARCH=arm64")) {
			t.Fatal("not ARM64")
		}
		return result{code: &n}
	})
	sum := sha256.Sum256(data)
	if e != nil || !r.Passed() || r.BundleSHA256 != hex.EncodeToString(sum[:]) || r.DependencySHA256 != digest || count != 5 {
		t.Fatalf("%+v %v", r, e)
	}
}
func TestFormatFailureAndMalformedBundle(t *testing.T) {
	data := fixtureBundle(t)
	artifact, _, wantToolchain := fixtureArtifact(t, data)
	count := 0
	r, e := validate(context.Background(), bytes.NewReader(data), t.TempDir(), artifact, func(_ context.Context, i invocation) result {
		count++
		n := 0
		if count == 1 {
			return result{code: &n, diagnostic: []byte(wantToolchain)}
		}
		if count == 2 {
			return result{code: &n, count: 7, diagnostic: []byte("main.go")}
		}
		return result{code: &n}
	})
	if e != nil || r.Passed() || r.Checks[0].Status != "failed" {
		t.Fatalf("%+v %v", r, e)
	}
	if _, e = validate(context.Background(), strings.NewReader("bad"), t.TempDir(), artifact, func(context.Context, invocation) result { t.Fatal("ran invalid bundle"); return result{} }); e == nil {
		t.Fatal("invalid bundle accepted")
	}
}
func TestDiagnosticBound(t *testing.T) {
	d := boundedDiagnostic{hash: sha256.New()}
	data := bytes.Repeat([]byte("x"), DiagnosticLimit+100)
	n, e := d.Write(data)
	sum := sha256.Sum256(data)
	if n != len(data) || e != nil || len(d.buf) != DiagnosticLimit || d.count != int64(len(data)) || hex.EncodeToString(d.hash.Sum(nil)) != hex.EncodeToString(sum[:]) {
		t.Fatal("diagnostic bound or digest failed")
	}
}

// Opt-in real Go toolchain test on original tiny source only. Routine CI uses
// the fixed command/fixture checks rather than recompiling stdlib per profile.
func TestLocalRealGoFixture(t *testing.T) {
	if os.Getenv("HOLODECK_LOCAL_VALIDATION") != "1" {
		t.Skip("explicit local fixture acceptance")
	}
	data := fixtureBundle(t)
	artifact, _, _ := fixtureArtifact(t, data)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cache, e := os.UserCacheDir()
	if e != nil {
		t.Fatal(e)
	}
	r, e := validate(ctx, bytes.NewReader(data), t.TempDir(), artifact, func(ctx context.Context, i invocation) result {
		i.path = filepath.Join(runtime.GOROOT(), "bin", filepath.Base(i.path))
		// Use the test host's existing Go build cache for this original test fixture.
		// Production uses its fixed fresh workspace cache and pinned toolchain path.
		for n, v := range i.env {
			if strings.HasPrefix(v, "GOCACHE=") {
				i.env[n] = "GOCACHE=" + filepath.Join(cache, "go-build")
			}
		}
		return runCommand(ctx, i)
	})
	if e != nil || !r.Passed() {
		t.Fatalf("%+v %v", r, e)
	}
}

func TestDependencyArtifactMismatchBeforeWorkload(t *testing.T) {
	data := fixtureBundle(t)
	artifact, _, _ := fixtureArtifact(t, data)
	calls := 0
	_, e := validate(context.Background(), bytes.NewReader(data), t.TempDir(), artifact, func(context.Context, invocation) result {
		calls++
		return result{diagnostic: []byte("go version go1.999.0 linux/arm64")}
	})
	if e == nil || calls != 1 {
		t.Fatal("different Go release accepted", calls, e)
	}
	manifest := filepath.Join(artifact, "manifest.json")
	if e = os.WriteFile(manifest, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	calls = 0
	_, e = validate(context.Background(), bytes.NewReader(data), t.TempDir(), artifact, func(context.Context, invocation) result { calls++; return result{} })
	if e == nil || calls != 0 {
		t.Fatal("invalid artifact reached workload", calls, e)
	}
}

func TestPostgresProfileFixtureLifecycleAndFailure(t *testing.T) {
	data := fixtureBundle(t)
	artifact, _, toolchain := fixtureArtifact(t, data)
	for _, fail := range []string{"", "start", "first-status", "second-status", "stop", "test", "unavailable"} {
		t.Run("failure="+fail, func(t *testing.T) {
			var actions []string
			statusCalls := 0
			fixture := func(_ context.Context, action string) error {
				actions = append(actions, action)
				phase := action
				if action == "status" {
					statusCalls++
					if statusCalls == 1 {
						phase = "first-status"
					} else {
						phase = "second-status"
					}
				}
				if phase == fail {
					return os.ErrInvalid
				}
				return nil
			}
			count := 0
			report, err := validateProfile(context.Background(), bytes.NewReader(data), t.TempDir(), artifact, func(_ context.Context, i invocation) result {
				count++
				n := 0
				if count == 1 {
					return result{code: &n, diagnostic: []byte(toolchain)}
				}
				env := strings.Join(i.env, "\n")
				if count <= 5 {
					if len(actions) != 0 || strings.Contains(env, "HOLODECK_TEST_DATABASE_URL") {
						t.Fatal("postgres leaked into ordinary check")
					}
				} else {
					if strings.Join(actions, ",") != "start,status" || strings.Join(i.args, " ") != "test -race -count=1 -p 1 ./..." ||
						strings.Count(env, "CGO_ENABLED=") != 1 || !strings.Contains(env, "CGO_ENABLED=1") || !strings.Contains(env, "HOLODECK_TEST_DATABASE_URL=postgresql://") || !strings.Contains(env, "SMIDDY_TEST_DATABASE_URL=postgresql://") {
						t.Fatalf("unexpected postgres invocation: %v %s %v", i.args, env, actions)
					}
					if fail == "test" {
						n = 1
					}
					if fail == "unavailable" {
						return result{}
					}
				}
				return result{code: &n, digest: hex.EncodeToString(sha256.New().Sum(nil))}
			}, PostgresProfile, fixture)
			if fail == "" || fail == "test" {
				if err != nil || report.Passed() != (fail == "") || report.PostgresVersion != "170012" || len(report.Checks) != 5 {
					t.Fatalf("%+v %v", report, err)
				}
			} else if err == nil || report.Passed() {
				t.Fatalf("uncertain fixture accepted: %+v %v", report, err)
			}
			want := "start,status,status,stop"
			switch fail {
			case "start":
				want = "start"
			case "first-status":
				want = "start,status,stop"
			}
			if strings.Join(actions, ",") != want {
				t.Fatalf("actions=%v want=%s", actions, want)
			}
		})
	}
}

func TestPostgresProfileDoesNotStartUnverifiedSource(t *testing.T) {
	_, err := validateProfile(context.Background(), strings.NewReader("bad"), t.TempDir(), t.TempDir(), func(context.Context, invocation) result {
		t.Fatal("ran source")
		return result{}
	}, PostgresProfile, func(context.Context, string) error { t.Fatal("started fixture"); return nil })
	if err == nil {
		t.Fatal("accepted malformed bundle")
	}
}
