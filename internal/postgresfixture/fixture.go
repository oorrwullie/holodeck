// Package postgresfixture controls a disposable PostgreSQL cluster inside a
// single accepted Holodeck workspace. The container, not this helper or its
// database, is the security boundary. Same-UID workload code owns the cluster.
package postgresfixture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	Workspace = "/workspace"
	BinaryDir = "/usr/lib/postgresql/17/bin"
	Version   = "170012"
	Role      = "holodeck"
	Database  = "postgres"
	Socket    = Workspace + "/.holodeck-postgres/socket"
	DSN       = "postgresql://holodeck@/postgres?host=%2Fworkspace%2F.holodeck-postgres%2Fsocket&port=5432&sslmode=disable"
)

var ErrUncertain = errors.New("postgres fixture state uncertain; preserve diagnostics and retire workspace rather than reinitialize")
var ErrBusy = errors.New("postgres fixture controller busy")
var ErrInvalid = errors.New("expected start, status, stop or dsn")

type invocation struct {
	path string
	args []string
	env  []string
}
type outcome struct {
	code int
	text string
}
type runner func(context.Context, invocation) (outcome, error)

// Limit diagnostics even if a broken installation produces unexpected output.
type limitedOutput struct {
	b         strings.Builder
	truncated bool
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	n := min(len(p), 4096-w.b.Len())
	_, _ = w.b.Write(p[:n])
	w.truncated = w.truncated || n != len(p)
	return len(p), nil
}
func execute(ctx context.Context, i invocation) (outcome, error) {
	cmd := exec.CommandContext(ctx, i.path, i.args...)
	cmd.Env = i.env
	cmd.WaitDelay = 2 * time.Second
	var out limitedOutput
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	r := outcome{code: 0, text: out.b.String()}
	if out.truncated {
		return r, ErrUncertain
	}
	if err == nil {
		return r, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 && ctx.Err() == nil {
		r.code = exit.ExitCode()
		return r, nil
	}
	return r, err
}

type fixture struct {
	root string
	run  runner
}

func (f fixture) state() string  { return filepath.Join(f.root, ".holodeck-postgres") }
func (f fixture) data() string   { return filepath.Join(f.state(), "data") }
func (f fixture) socket() string { return filepath.Join(f.state(), "socket") }
func (f fixture) env() []string {
	return []string{"PATH=" + BinaryDir + ":/usr/bin:/bin", "HOME=" + f.root, "LC_ALL=C", "TZ=UTC", "TMPDIR=/tmp", "PGHOST=" + f.socket(), "PGPORT=5432", "PGUSER=" + Role, "PGDATABASE=" + Database, "PGCONNECT_TIMEOUT=5", "PGSSLMODE=disable"}
}
func (f fixture) command(ctx context.Context, name string, args ...string) (outcome, error) {
	return f.run(ctx, invocation{path: filepath.Join(BinaryDir, name), args: args, env: f.env()})
}
func (f fixture) ctl(ctx context.Context, args ...string) (outcome, error) {
	return f.command(ctx, "pg_ctl", append([]string{"-D", f.data()}, args...)...)
}
func (f fixture) required(ctx context.Context, name string, args ...string) error {
	r, e := f.command(ctx, name, args...)
	if e != nil || r.code != 0 {
		return ErrUncertain
	}
	return nil
}
func directory(path string) error {
	if e := os.Mkdir(path, 0700); e != nil && !errors.Is(e, os.ErrExist) {
		return e
	}
	st, e := os.Lstat(path)
	if e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return ErrUncertain
	}
	return nil
}
func exists(path string) (bool, error) {
	_, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return false, nil
	}
	return e == nil, e
}
func (f fixture) acquire() (func(), error) {
	if e := directory(f.state()); e != nil {
		return nil, e
	}
	lock, e := os.OpenFile(filepath.Join(f.state(), "controller.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if e != nil {
		return nil, e
	}
	st, e := lock.Stat()
	if e != nil || !st.Mode().IsRegular() {
		lock.Close()
		return nil, ErrUncertain
	}
	if e = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		lock.Close()
		if errors.Is(e, unix.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, e
	}
	return func() { _ = lock.Close() }, nil
}
func (f fixture) initialized() (bool, error) {
	initializing, e := exists(filepath.Join(f.state(), "initializing"))
	if e != nil || initializing {
		return false, ErrUncertain
	}
	marker := filepath.Join(f.state(), "initialized")
	present, e := exists(marker)
	if e != nil {
		return false, ErrUncertain
	}
	data, e := exists(f.data())
	if e != nil || present != data {
		return false, ErrUncertain
	}
	if !present {
		return false, nil
	}
	st, e := os.Lstat(marker)
	if e != nil || !st.Mode().IsRegular() || st.Size() != int64(len(Version)) {
		return false, ErrUncertain
	}
	value, e := os.ReadFile(marker)
	if e != nil || string(value) != Version {
		return false, ErrUncertain
	}
	st, e = os.Lstat(f.data())
	if e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return false, ErrUncertain
	}
	return true, nil
}
func (f fixture) init(ctx context.Context) error {
	marker := filepath.Join(f.state(), "initializing")
	file, e := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return ErrUncertain
	}
	_, e = file.WriteString(Version)
	closeErr := file.Close()
	if e != nil || closeErr != nil {
		return ErrUncertain
	}
	// No automatic deletion on failure, and no import of an existing data dir.
	if e = f.required(ctx, "initdb", "-D", f.data(), "--username="+Role, "--encoding=UTF8", "--locale=C", "--auth-local=trust", "--auth-host=scram-sha-256", "--no-instructions", "--set=shared_buffers=16MB", "--set=max_connections=32", "--set=dynamic_shared_memory_type=mmap", "--set=listen_addresses=", "--set=unix_socket_directories="+f.socket()); e != nil {
		return e
	}
	return os.Rename(marker, filepath.Join(f.state(), "initialized"))
}
func (f fixture) running(ctx context.Context) (bool, error) {
	r, e := f.ctl(ctx, "status")
	if e != nil {
		return false, ErrUncertain
	}
	if r.code == 0 {
		return true, nil
	}
	// pg_ctl status 3 means stopped. A left-behind PID file is an uncertain
	// crash/startup outcome; never remove it or start over automatically.
	if r.code != 3 {
		return false, ErrUncertain
	}
	present, e := exists(filepath.Join(f.data(), "postmaster.pid"))
	if e != nil || present {
		return false, ErrUncertain
	}
	return false, nil
}
func (f fixture) ready(ctx context.Context) error {
	query := "SELECT current_setting('server_version_num'), current_setting('listen_addresses'), current_setting('unix_socket_directories'), current_setting('port'), current_user, current_database()"
	r, e := f.command(ctx, "psql", "-X", "-w", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-c", query)
	want := Version + "||" + f.socket() + "|5432|" + Role + "|" + Database
	if e != nil || r.code != 0 || strings.TrimSpace(r.text) != want {
		return ErrUncertain
	}
	return nil
}
func (f fixture) start(ctx context.Context) error {
	// Paths and server settings are fixed by the image, never supplied by an
	// agent. pg_ctl redirects the detached server's output away from the exec.
	opts := "-c listen_addresses= -c unix_socket_directories=" + f.socket() + " -c unix_socket_permissions=0700 -c port=5432 -c shared_buffers=16MB -c max_connections=32 -c work_mem=2MB -c maintenance_work_mem=16MB -c dynamic_shared_memory_type=mmap -c max_wal_size=128MB -c min_wal_size=32MB -c temp_file_limit=64MB -c jit=off -c logging_collector=off"
	r, e := f.ctl(ctx, "-w", "-t", "30", "-l", filepath.Join(f.state(), "server.log"), "-o", opts, "start")
	if e != nil || r.code != 0 {
		return ErrUncertain
	}
	return f.ready(ctx)
}
func (f fixture) control(ctx context.Context, action string, out io.Writer) error {
	if action != "start" && action != "status" && action != "stop" {
		return ErrInvalid
	}
	// No caller-controlled paths; test fixture roots must not contain shell
	// metacharacters because pg_ctl parses its fixed -o string as shell options.
	if strings.ContainsAny(f.root, " \t\r\n'\";|&<>$\x60\\(){}[]*?!") {
		return ErrInvalid
	}
	unlock, e := f.acquire()
	if e != nil {
		return e
	}
	defer unlock()
	ok, e := f.initialized()
	if e != nil {
		return e
	}
	if !ok {
		if action == "stop" {
			_, e = fmt.Fprintln(out, "stopped")
			return e
		}
		if action == "status" {
			return errors.New("postgres fixture is not initialized")
		}
		if e = directory(f.socket()); e != nil {
			return e
		}
		if e = f.init(ctx); e != nil {
			return e
		}
	}
	active, e := f.running(ctx)
	if e != nil {
		return e
	}
	switch action {
	case "start":
		if e = directory(f.socket()); e != nil {
			return e
		}
		if active {
			e = f.ready(ctx)
		} else {
			e = f.start(ctx)
		}
		if e != nil {
			return e
		}
	case "status":
		if !active {
			return errors.New("postgres fixture is stopped")
		}
		if e = f.ready(ctx); e != nil {
			return e
		}
	case "stop":
		if active {
			r, e := f.ctl(ctx, "-w", "-t", "30", "-m", "fast", "stop")
			if e != nil || r.code != 0 {
				return ErrUncertain
			}
			if active, e = f.running(ctx); e != nil || active {
				return ErrUncertain
			}
		}
		_, e = fmt.Fprintln(out, "stopped")
		return e
	}
	_, e = fmt.Fprintln(out, "ready")
	return e
}

// Run accepts exactly one fixed action. The command binary separately checks
// the expected containment before invoking this image-local helper.
func Run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 {
		return ErrInvalid
	}
	if args[0] == "dsn" {
		_, e := fmt.Fprintln(out, DSN)
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	return (fixture{root: Workspace, run: execute}).control(ctx, args[0], out)
}
