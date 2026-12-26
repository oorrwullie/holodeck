package dependency

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oorrwullie/holodeck/snapshot"
)

const fixtureModule = "example.invalid/holodeck-dependency"
const fixtureVersion = "v1.0.0"

func write(t *testing.T, name string, data []byte) {
	t.Helper()
	if e := os.WriteFile(name, data, 0600); e != nil {
		t.Fatal(e)
	}
}
func proxyFixture(t *testing.T, value string) string {
	t.Helper()
	return proxyFixtureMod(t, value, "")
}
func proxyFixtureMod(t *testing.T, value, extra string) string {
	t.Helper()
	root := t.TempDir()
	d := filepath.Join(root, fixtureModule, "@v")
	if e := os.MkdirAll(d, 0700); e != nil {
		t.Fatal(e)
	}
	mod := "module " + fixtureModule + "\n\ngo 1.23\n" + extra
	write(t, filepath.Join(d, fixtureVersion+".mod"), []byte(mod))
	write(t, filepath.Join(d, fixtureVersion+".info"), []byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range []struct{ name, body string }{{"go.mod", mod}, {"dep.go", "package dep\nfunc Value() int {return " + value + "}\n"}} {
		w, e := z.Create(fixtureModule + "@" + fixtureVersion + "/" + f.name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write([]byte(f.body)); e != nil {
			t.Fatal(e)
		}
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	write(t, filepath.Join(d, fixtureVersion+".zip"), buf.Bytes())
	return root
}
func sourceFixture(t *testing.T, proxy string) (string, string) {
	t.Helper()
	src := t.TempDir()
	cache := t.TempDir()
	write(t, filepath.Join(src, "go.mod"), []byte("module example.invalid/consumer\n\ngo 1.23\n\nrequire "+fixtureModule+" "+fixtureVersion+"\n"))
	write(t, filepath.Join(src, "main.go"), []byte("package consumer\n\nimport \""+fixtureModule+"\"\n\nfunc Value() int { return dep.Value() }\n"))
	write(t, filepath.Join(src, "main_test.go"), []byte("package consumer\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) {\n\tif Value() != 42 {\n\t\tt.Fatal(\"bad dependency\")\n\t}\n}\n"))
	goPath := filepath.Join(runtime.GOROOT(), "bin", "go")
	cmd := exec.Command(goPath, "mod", "download", "-json", fixtureModule+"@"+fixtureVersion)
	cmd.Dir = src
	cmd.Env = []string{"PATH=" + filepath.Dir(goPath), "HOME=" + t.TempDir(), "GOMODCACHE=" + cache, "GOCACHE=" + t.TempDir(), "GOPROXY=" + (&url.URL{Scheme: "file", Path: proxy}).String(), "GOSUMDB=off", "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOVCS=*:off", "GOTELEMETRY=off", "GOFLAGS=-modcacherw"}
	out, e := cmd.Output()
	if e != nil {
		t.Fatalf("fixture seed: %v", e)
	}
	var d downloaded
	if e = json.Unmarshal(out, &d); e != nil || d.Sum == "" || d.GoModSum == "" {
		t.Fatalf("missing fixture checksums: %v", e)
	}
	// Record exactly the reviewed selected module hashes, not the unused
	// transitive graph. Go independently computed both values from the local proxy.
	write(t, filepath.Join(src, "go.sum"), []byte(fixtureModule+" "+fixtureVersion+" "+d.Sum+"\n"+fixtureModule+" "+fixtureVersion+"/go.mod "+d.GoModSum+"\n"))
	return src, goPath
}
func capture(t *testing.T, src string) snapshot.Bundle {
	t.Helper()
	git := func(args ...string) string {
		c := exec.Command("git", append([]string{"-C", src}, args...)...)
		out, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("git: %s %v", out, e)
		}
		return strings.TrimSpace(string(out))
	}
	git("init")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	git("add", ".")
	git("commit", "--allow-empty", "-m", "fixture")
	b, e := snapshot.Capture(context.Background(), src, git("rev-parse", "HEAD"))
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func TestSealedProxyDeterministicAndTamper(t *testing.T) {
	good := proxyFixture(t, "42")
	src, goPath := sourceFixture(t, good)
	b := capture(t, src)
	dest := filepath.Join(t.TempDir(), "deps")
	m, d, e := Build(context.Background(), goPath, good, dest, b)
	if e != nil || !ValidDigest(d) || len(m.Files) != 3 {
		t.Fatal(m, d, e)
	}
	_, again, e := Build(context.Background(), goPath, good, filepath.Join(t.TempDir(), "another"), b)
	if e != nil || again != d {
		t.Fatal(again, e)
	}
	if _, _, e := Build(context.Background(), goPath, good, dest, b); e == nil {
		t.Fatal("overwrote artifact")
	}
	if _, got, e := VerifyFor(dest, b); e != nil || got != d {
		t.Fatal(got, e)
	}
	bad := proxyFixture(t, "99")
	failed := filepath.Join(t.TempDir(), "failed")
	if _, _, e = Build(context.Background(), goPath, bad, failed, b); e == nil {
		t.Fatal("accepted changed Go checksum")
	}
	if _, e = os.Stat(failed); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("partial published artifact", e)
	}
	// Extra proxy objects, modified and missing bytes, symlinks and manifest
	// changes must not be accepted even if an attacker leaves the original hash.
	extra := filepath.Join(dest, "proxy", "extra")
	write(t, extra, []byte("bad"))
	if _, _, e = Verify(dest); e == nil {
		t.Fatal("extra accepted")
	}
	os.Remove(extra)
	item := filepath.Join(dest, "proxy", filepath.FromSlash(m.Files[0].Path))
	original, e := os.ReadFile(item)
	if e != nil {
		t.Fatal(e)
	}
	write(t, item, append(bytes.Clone(original), 'x'))
	if _, _, e = Verify(dest); e == nil {
		t.Fatal("tamper accepted")
	}
	write(t, item, original)
	os.Remove(item)
	outside := filepath.Join(t.TempDir(), "outside")
	write(t, outside, original)
	if e = os.Symlink(outside, item); e != nil {
		t.Fatal(e)
	}
	if _, _, e = Verify(dest); e == nil {
		t.Fatal("symlink accepted")
	}
	os.Remove(item)
	write(t, item, original)
	path := filepath.Join(dest, "manifest.json")
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	write(t, path, append(raw, '\n'))
	if _, _, e = Verify(dest); e == nil {
		t.Fatal("noncanonical manifest accepted")
	}
	write(t, path, raw)
	// Source identity is the module lock, not the full checkpoint.
	write(t, filepath.Join(src, "main.go"), []byte("package consumer\n"))
	changed := capture(t, src)
	if _, got, e := VerifyFor(dest, changed); e != nil || got != d {
		t.Fatal(got, e)
	}
	write(t, filepath.Join(src, "go.mod"), []byte("module example.invalid/changed\n\ngo 1.23\n"))
	if _, _, e = VerifyFor(dest, capture(t, src)); !errors.Is(e, ErrIntegrity) {
		t.Fatal(e)
	}
}
func TestRejectMissingLockAndReplacements(t *testing.T) {
	good := proxyFixture(t, "42")
	src, goPath := sourceFixture(t, good)
	if e := os.Remove(filepath.Join(src, "go.sum")); e != nil {
		t.Fatal(e)
	}
	b := capture(t, src)
	dest := filepath.Join(t.TempDir(), "missing")
	if _, _, e := Build(context.Background(), goPath, good, dest, b); e == nil {
		t.Fatal("missing sums accepted")
	}
	write(t, filepath.Join(src, "go.mod"), []byte("module example.invalid/consumer\n\ngo 1.23\n\nreplace "+fixtureModule+" => /etc\n"))
	if _, _, e := Build(context.Background(), goPath, good, filepath.Join(t.TempDir(), "replace"), capture(t, src)); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
}
func TestManifestBounds(t *testing.T) {
	good := Manifest{Version: Version, GoModSHA256: Digest(nil), GoSumSHA256: Digest(nil), Toolchain: "go version go1.27.5 linux/arm64", Files: []File{}}
	if !good.valid() {
		t.Fatal("valid empty manifest rejected")
	}
	for _, name := range []string{"../evil/@v/v1.zip", "evil/@v/../v.zip", "/abs/@v/v.zip", "evil/@v/v.exe", "evil/@v/.zip"} {
		m := good
		m.Files = []File{{Path: name, Size: 1, SHA256: Digest(nil)}}
		if m.valid() {
			t.Fatal(name)
		}
	}
	m := good
	m.Files = []File{{Path: "example.invalid/module/@v/v1.0.0.zip", Size: MaxFile + 1, SHA256: Digest(nil)}}
	if m.valid() {
		t.Fatal("oversize")
	}
	// A complete triplet is required, not just a matching hash.
	m.Files[0].Size = 1
	if m.valid() {
		t.Fatal("incomplete proxy triplet")
	}
	if ToolchainRelease("go version go1.27.5 darwin/arm64") != ToolchainRelease(good.Toolchain) {
		t.Fatal("cross architecture staging rejected")
	}
	if ToolchainRelease("go version devel foo linux/arm64") != "" {
		t.Fatal("development toolchain accepted")
	}
}

// Explicit acceptance compiles the original fixture using only the sealed
// mirror; routine CI still verifies the real Go checksum path without builds.
func TestLocalOfflineDependencyBuild(t *testing.T) {
	if os.Getenv("HOLODECK_LOCAL_DEPENDENCIES") != "1" {
		t.Skip("explicit local dependency acceptance")
	}
	good := proxyFixture(t, "42")
	src, goPath := sourceFixture(t, good)
	b := capture(t, src)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dest := filepath.Join(t.TempDir(), "deps")
	m, _, e := Build(ctx, goPath, good, dest, b)
	if e != nil {
		t.Fatal(e)
	}
	cache := t.TempDir()
	userCache, e := os.UserCacheDir()
	if e != nil {
		t.Fatal(e)
	}
	env := []string{"PATH=" + filepath.Dir(goPath), "HOME=" + t.TempDir(), "GOMODCACHE=" + cache, "GOCACHE=" + filepath.Join(userCache, "go-build"), "GOPROXY=" + (&url.URL{Scheme: "file", Path: filepath.Join(dest, "proxy")}).String(), "GOSUMDB=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOENV=off", "GOFLAGS=-mod=readonly -modcacherw", "GOVCS=*:off", "CGO_ENABLED=0"}
	command := func(args ...string) error {
		c := exec.CommandContext(ctx, goPath, args...)
		c.Dir = src
		c.Env = env
		out, e := c.CombinedOutput()
		if e != nil {
			t.Log(string(out))
		}
		return e
	}
	if e = command("test", "-count=1", "./..."); e != nil {
		t.Fatal(e)
	}
	if e = command("mod", "verify"); e != nil {
		t.Fatal(e)
	}
	// Verify data read from sealed proxy still matches committed sums using native Go.
	for i, v := range env {
		if strings.HasPrefix(v, "GOMODCACHE=") {
			env[i] = "GOMODCACHE=" + t.TempDir()
		}
		if strings.HasPrefix(v, "GOPROXY=") {
			env[i] = "GOPROXY=off"
		}
	}
	if e = command("test", "-count=1", "./..."); e == nil {
		t.Fatal("empty offline cache unexpectedly succeeded")
	}
	raw, _ := json.Marshal(m)
	t.Logf("verified %d proxy objects; manifest bytes %d", len(m.Files), len(raw))
}

// A tidy root need not lock unused dependencies-of-dependencies. Requiring
// "download all" incorrectly forced additional zip sums into real projects.
func TestSealsSelectedRequirementsWithoutUnusedGraph(t *testing.T) {
	proxy := proxyFixtureMod(t, "42", "\nrequire example.invalid/unused v1.0.0\n")
	src, goPath := sourceFixture(t, proxy)
	b := capture(t, src)
	dest := filepath.Join(t.TempDir(), "deps")
	m, _, err := Build(context.Background(), goPath, proxy, dest, b)
	if err != nil || len(m.Files) != 3 {
		t.Fatal(m, err)
	}
	for _, f := range m.Files {
		if strings.Contains(f.Path, "unused") {
			t.Fatal("unselected module sealed")
		}
	}
}
