package checkpoint

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oorrwullie/holodeck/snapshot"
	"github.com/oorrwullie/holodeck/validation"
)

func TestPrepareBindsTrustedSource(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("%v %s", e, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	if e := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package fixture\n"), 0600); e != nil {
		t.Fatal(e)
	}
	git("add", ".")
	git("commit", "-m", "fixture")
	commit, tree := git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
	b, e := snapshot.Capture(context.Background(), repo, commit)
	if e != nil {
		t.Fatal(e)
	}
	data, e := b.Encode()
	if e != nil {
		t.Fatal(e)
	}
	expectedToolchain := "go version go1.27.5 linux/arm64"
	expectedDeps := strings.Repeat("d", 64)
	r, want, e := Prepare("job", "go-validation", data, commit, tree, expectedToolchain, expectedDeps)
	if e != nil || r.JobID != "job" || r.Capability != "go-validation" || len(r.Argv) != 1 || r.Argv[0] != Command || !bytes.Equal(r.Stdin, data) || want.BundleSHA256 != digest(data) || want.DependencySHA256 != expectedDeps {
		t.Fatalf("%+v %v", want, e)
	}
	if _, _, e = Prepare("job", "go-validation", data, strings.Repeat("a", 40), tree, expectedToolchain, expectedDeps); e == nil {
		t.Fatal("accepted wrong commit")
	}
	if _, _, e = Prepare("job", "go-validation", data, commit, strings.Repeat("a", 40), expectedToolchain, expectedDeps); e == nil {
		t.Fatal("accepted wrong tree")
	}
	pg, expectation, e := PrepareForProfile("pg-job", "go-project-postgres-validation", data, commit, tree, expectedToolchain, expectedDeps, validation.PostgresProfile)
	if e != nil || len(pg.Argv) != 1 || pg.Argv[0] != "/holodeck-go-postgres-validate" || expectation.Profile != validation.PostgresProfile || expectation.BundleSHA256 != want.BundleSHA256 || !bytes.Equal(pg.Stdin, data) {
		t.Fatalf("postgres request mismatch: %+v %v", expectation, e)
	}
	if _, _, e = PrepareForProfile("job", "go-validation", data, commit, tree, expectedToolchain, expectedDeps, "unknown-profile"); e == nil {
		t.Fatal("unknown profile accepted")
	}
	data[0] ^= 0xff
	if bytes.Equal(r.Stdin, data) {
		t.Fatal("prepared request aliases source data")
	}
}
