package postgresfixture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type simulated struct {
	f         fixture
	active    bool
	initFail  bool
	startFail bool
	stopFail  bool
	badReady  bool
	calls     []invocation
}

func createFixture(t *testing.T) *simulated {
	t.Helper()
	s := &simulated{}
	s.f = fixture{root: t.TempDir(), run: s.invoke}
	return s
}
func (s *simulated) invoke(_ context.Context, i invocation) (outcome, error) {
	s.calls = append(s.calls, i)
	switch filepath.Base(i.path) {
	case "initdb":
		if e := os.Mkdir(s.f.data(), 0700); e != nil {
			return outcome{}, e
		}
		if s.initFail {
			return outcome{code: 1}, nil
		}
		return outcome{}, nil
	case "pg_ctl":
		phase := i.args[len(i.args)-1]
		switch phase {
		case "status":
			if s.active {
				return outcome{}, nil
			}
			return outcome{code: 3}, nil
		case "start":
			if s.startFail {
				return outcome{code: 1}, nil
			}
			s.active = true
			return outcome{}, nil
		case "stop":
			if s.stopFail {
				return outcome{code: 1}, nil
			}
			s.active = false
			return outcome{}, nil
		}
	case "psql":
		if s.badReady {
			return outcome{text: "wrong server"}, nil
		}
		return outcome{text: Version + "||" + s.f.socket() + "|5432|holodeck|postgres\n"}, nil
	}
	return outcome{}, errors.New("unexpected command")
}
func (s *simulated) run(action string) (string, error) {
	var out bytes.Buffer
	e := s.f.control(context.Background(), action, &out)
	return out.String(), e
}
func (s *simulated) count(name string) int {
	n := 0
	for _, i := range s.calls {
		if filepath.Base(i.path) == name {
			n++
		}
	}
	return n
}
func TestFixtureLifecycle(t *testing.T) {
	s := createFixture(t)
	if got, e := s.run("stop"); e != nil || got != "stopped\n" {
		t.Fatal(got, e)
	}
	if got, e := s.run("start"); e != nil || got != "ready\n" {
		t.Fatal(got, e)
	}
	// Emulate data surviving ordinary steps and a stop/start cycle.
	p := filepath.Join(s.f.data(), "fixture")
	if e := os.WriteFile(p, []byte("checkpoint"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, action := range []string{"start", "status", "stop", "stop", "start", "status"} {
		if _, e := s.run(action); e != nil {
			t.Fatalf("%s: %v", action, e)
		}
	}
	if s.count("initdb") != 1 {
		t.Fatal("cluster reinitialized")
	}
	data, e := os.ReadFile(p)
	if e != nil || string(data) != "checkpoint" {
		t.Fatal(data, e)
	}
	for _, i := range s.calls {
		if !strings.HasPrefix(i.path, BinaryDir+"/") {
			t.Fatal(i.path)
		}
		for _, env := range i.env {
			if strings.HasPrefix(env, "PGHOST=") && env != "PGHOST="+s.f.socket() {
				t.Fatal(env)
			}
		}
		if filepath.Base(i.path) == "pg_ctl" && i.args[len(i.args)-1] == "start" {
			args := strings.Join(i.args, " ")
			for _, want := range []string{"listen_addresses=", "unix_socket_permissions=0700", "dynamic_shared_memory_type=mmap", "shared_buffers=16MB", "max_connections=32", "-l " + filepath.Join(s.f.state(), "server.log")} {
				if !strings.Contains(args, want) {
					t.Fatal(args, want)
				}
			}
		}
	}
}
func TestFailedInitializationIsNeverRetried(t *testing.T) {
	s := createFixture(t)
	s.initFail = true
	if _, e := s.run("start"); !errors.Is(e, ErrUncertain) {
		t.Fatal(e)
	}
	s.initFail = false
	for _, a := range []string{"start", "stop", "status"} {
		if _, e := s.run(a); !errors.Is(e, ErrUncertain) {
			t.Fatal(a, e)
		}
	}
	if s.count("initdb") != 1 {
		t.Fatal("unexpected reinitialization")
	}
}
func TestReadinessAndStalePIDFailClosed(t *testing.T) {
	s := createFixture(t)
	s.badReady = true
	if _, e := s.run("start"); !errors.Is(e, ErrUncertain) {
		t.Fatal(e)
	}
	s.badReady = false
	if _, e := s.run("start"); e != nil {
		t.Fatal(e)
	}
	s.active = false
	if e := os.WriteFile(filepath.Join(s.f.data(), "postmaster.pid"), []byte("1"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, a := range []string{"start", "stop", "status"} {
		if _, e := s.run(a); !errors.Is(e, ErrUncertain) {
			t.Fatal(a, e)
		}
	}
	if s.count("initdb") != 1 {
		t.Fatal("unexpected reinitialization")
	}
}
func TestStartAndStopFailures(t *testing.T) {
	s := createFixture(t)
	s.startFail = true
	if _, e := s.run("start"); !errors.Is(e, ErrUncertain) {
		t.Fatal(e)
	}
	s.startFail = false
	if _, e := s.run("start"); e != nil {
		t.Fatal(e)
	}
	s.stopFail = true
	if _, e := s.run("stop"); !errors.Is(e, ErrUncertain) {
		t.Fatal(e)
	}
	s.stopFail = false
	if _, e := s.run("stop"); e != nil {
		t.Fatal(e)
	}
	if s.count("initdb") != 1 {
		t.Fatal("unexpected reinitialization")
	}
}
func TestUnexpectedStateAndConcurrentController(t *testing.T) {
	s := createFixture(t)
	release, e := s.f.acquire()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.run("start"); !errors.Is(e, ErrBusy) {
		t.Fatal(e)
	}
	release()
	if e = os.Symlink(t.TempDir(), s.f.data()); e != nil {
		t.Fatal(e)
	}
	if _, e = s.run("start"); !errors.Is(e, ErrUncertain) {
		t.Fatal(e)
	}
	if _, e = s.run("reset"); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if len(s.calls) != 0 {
		t.Fatal("unexpected execution")
	}
}
func TestCommandInputAndDSN(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{nil, {"start", "--host=elsewhere"}, {"reset"}} {
		if e := Run(context.Background(), args, &out); !errors.Is(e, ErrInvalid) {
			t.Fatal(args, e)
		}
	}
	if e := Run(context.Background(), []string{"dsn"}, &out); e != nil || out.String() != DSN+"\n" {
		t.Fatal(out.String(), e)
	}
}

// Explicit local fixture test for an operator machine with PostgreSQL 17.12
// installed. The production helper still refuses non-contained invocation.
// No host database, inherited connection settings or network listener is used.
func TestLocalPostgresFixture(t *testing.T) {
	if os.Getenv("HOLODECK_LOCAL_POSTGRES") != "1" {
		t.Skip("requires explicitly enabled local PostgreSQL 17.12 binaries")
	}
	if os.Geteuid() == 0 {
		t.Fatal("requires an unprivileged test user")
	}
	if _, e := os.Stat(filepath.Join(BinaryDir, "postgres")); e != nil {
		t.Fatal(e)
	}
	f := fixture{root: t.TempDir(), run: execute}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if e := f.control(ctx, "stop", io.Discard); e != nil {
			t.Error(e)
		}
	})
	if e := f.control(ctx, "start", io.Discard); e != nil {
		t.Fatal(e)
	}
	sql := func(q string) string {
		t.Helper()
		r, e := f.command(ctx, "psql", "-X", "-w", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-c", q)
		if e != nil || r.code != 0 {
			t.Fatal(r, e)
		}
		return strings.TrimSpace(r.text)
	}
	sql("CREATE TABLE fixture (id integer primary key); INSERT INTO fixture VALUES (42)")
	if e := f.control(ctx, "stop", io.Discard); e != nil {
		t.Fatal(e)
	}
	if e := f.control(ctx, "start", io.Discard); e != nil {
		t.Fatal(e)
	}
	if got := sql("SELECT id FROM fixture"); got != "42" {
		t.Fatal(got)
	}
	if got := sql("SELECT current_setting('listen_addresses')"); got != "" {
		t.Fatal("unexpected listener", got)
	}
}
