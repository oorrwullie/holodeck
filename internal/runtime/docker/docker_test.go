package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
	"github.com/oorrwullie/holodeck/internal/runtime"
)

func intent() runtime.Intent {
	return runtime.Intent{Identity: runtime.Identity{SandboxID: strings.Repeat("a", 32), Generation: 1, OperationID: strings.Repeat("b", 32), Owner: "agent-one", Capability: "go-test", ProfileID: "test-v1"}, Profile: policy.Profile{ID: "test-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("c", 64), CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 64, MaxExecutionSeconds: 60, MaxOutputBytes: 1024}}
}

type fixture struct {
	mu             sync.Mutex
	info           map[string]any
	object         *inspected
	requests       []string
	createBody     createConfig
	imageVolumes   bool
	inventoryExtra []map[string]any
	execBody       execConfig
	execStarted    bool
	execMismatch   bool
	execMalformed  bool
	execInput      []byte
	execInputMode  string
}

func newFixture() *fixture {
	return &fixture{info: map[string]any{"OSType": "linux", "CgroupVersion": "2", "CgroupDriver": "systemd", "SecurityOptions": []string{"name=rootless", "name=seccomp,profile=builtin"}, "MemoryLimit": true, "SwapLimit": true, "CpuCfsQuota": true, "PidsLimit": true}}
}
func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, api)
	f.requests = append(f.requests, r.Method+" "+path)
	i := intent()
	id := strings.Repeat("d", 64)
	execID := strings.Repeat("e", 64)
	switch {
	case path == "/containers/json" && r.Method == "GET":
		if r.URL.Query().Get("all") != "true" {
			w.WriteHeader(400)
			return
		}
		items := append([]map[string]any{}, f.inventoryExtra...)
		if f.object != nil {
			items = append(items, map[string]any{"Id": f.object.ID, "Names": []string{f.object.Name}, "Labels": f.object.Config.Labels})
		}
		json.NewEncoder(w).Encode(items)
	case path == "/containers/"+id+"/exec" && r.Method == "POST" && f.object != nil:
		if json.NewDecoder(r.Body).Decode(&f.execBody) != nil {
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"Id": execID})
	case path == "/exec/"+execID+"/json":
		container := id
		if f.execMismatch {
			container = strings.Repeat("f", 64)
		}
		var exit *int32
		if f.execStarted {
			code := int32(7)
			exit = &code
		}
		json.NewEncoder(w).Encode(execInfo{ID: execID, ContainerID: container, ExitCode: exit})
	case path == "/exec/"+execID+"/start" && r.Method == "POST":
		f.execStarted = true
		if f.execBody.AttachStdin {
			if f.execInputMode == "reject" {
				w.WriteHeader(200)
				return
			}
			if r.Header.Get("Upgrade") != "tcp" {
				w.WriteHeader(400)
				return
			}
			io.Copy(io.Discard, r.Body)
			conn, rw, e := w.(http.Hijacker).Hijack()
			if e != nil {
				return
			}
			defer conn.Close()
			rw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			rw.Write(frame(1, "before"))
			rw.Flush()
			if f.execInputMode == "stall" {
				<-time.After(200 * time.Millisecond)
				return
			}
			f.execInput, e = io.ReadAll(rw)
			if e != nil {
				return
			}
			rw.Write(frame(2, string(bytes.ToUpper(f.execInput))))
			rw.Flush()
			return
		}
		if f.execMalformed {
			w.Write([]byte{1, 0, 0})
			return
		}
		w.Write(frame(1, "hello"))
		w.Write(frame(2, "world"))
	case path == "/info":
		json.NewEncoder(w).Encode(f.info)
	case path == "/images/"+i.Profile.ImageDigest+"/json":
		c := config{}
		if f.imageVolumes {
			c.Volumes = map[string]json.RawMessage{"/data": json.RawMessage("{}")}
		}
		json.NewEncoder(w).Encode(map[string]any{"Id": i.Profile.ImageDigest, "Os": "linux", "Config": c})
	case path == "/containers/create" && r.Method == "POST":
		if r.URL.Query().Get("name") != name(i.Identity) {
			http.Error(w, "name", 400)
			return
		}
		if f.object != nil {
			w.WriteHeader(409)
			return
		}
		if json.NewDecoder(r.Body).Decode(&f.createBody) != nil {
			w.WriteHeader(400)
			return
		}
		f.object = &inspected{ID: id, Name: "/" + name(i.Identity), Image: i.Profile.ImageDigest, Config: &f.createBody.config, HostConfig: &f.createBody.HostConfig, State: &struct {
			Running, Paused, Restarting, Dead bool
			StartedAt                         string
		}{}, NetworkSettings: &struct{ Networks map[string]json.RawMessage }{Networks: map[string]json.RawMessage{"none": json.RawMessage("{}")}}}
		w.WriteHeader(201)
	case path == "/containers/"+id+"/start" && r.Method == "POST" && f.object != nil:
		f.object.State.Running = true
		f.object.State.StartedAt = "2026-12-25T10:00:00.123456789Z"
		w.WriteHeader(204)
	case r.Method == "GET" && strings.HasSuffix(path, "/json") && (path == "/containers/"+name(i.Identity)+"/json" || path == "/containers/"+id+"/json"):
		if f.object == nil || (path == "/containers/"+id+"/json" && f.object.ID != id) {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(f.object)
	case r.Method == "DELETE" && path == "/containers/"+id && f.object != nil:
		if r.URL.Query().Get("v") != "false" || r.URL.Query().Get("force") != "true" {
			w.WriteHeader(400)
			return
		}
		f.object = nil
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}
func socket(t *testing.T, f *fixture) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "holodeck-docker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := filepath.Join(dir, "api.sock")
	l, err := net.Listen("unix", p)
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: f}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	return p
}
func TestLifecycleOverUnixSocket(t *testing.T) {
	ctx := context.Background()
	f := newFixture()
	b, err := fixtureBackend(t, f)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	i := intent()
	if _, err := b.Inspect(ctx, i, ""); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatal(err)
	}
	o, err := b.Create(ctx, i)
	if err != nil || o.Ready || runtime.Verify(i, o) != nil {
		t.Fatalf("%+v %v", o, err)
	}
	f.mu.Lock()
	h := f.createBody.HostConfig
	f.mu.Unlock()
	if !h.ReadonlyRootfs || h.Privileged || h.NetworkMode != "none" || h.MemorySwap != h.Memory || h.NanoCpus != 1000000000 || h.PidsLimit != 64 || len(h.Binds) != 0 || h.LogConfig.Type != "none" || len(h.Tmpfs) != 2 {
		t.Fatalf("unsafe create: %+v", h)
	}
	if h.Tmpfs["/workspace"] != "rw,nosuid,nodev,exec,size=1048576000,uid=10001,gid=10001,mode=0700" || h.Tmpfs["/tmp"] != "rw,nosuid,nodev,noexec,size=16777216,mode=1777" {
		t.Fatalf("unexpected tmpfs execution policy: %v", h.Tmpfs)
	}
	o, err = b.Start(ctx, i, o)
	if err != nil || !o.Ready {
		t.Fatalf("%+v %v", o, err)
	}
	if err = b.Retire(ctx, i, o); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Inspect(ctx, i, o.BackendID); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, r := range f.requests {
		if r == "POST /containers/create" {
			count++
		}
	}
	if count != 1 {
		t.Fatal(f.requests)
	}
}
func TestPreflightRejectsUnsupportedHosts(t *testing.T) {
	for _, field := range []string{"CgroupVersion", "CgroupDriver", "SecurityOptions", "MemoryLimit", "SwapLimit", "CpuCfsQuota", "PidsLimit"} {
		t.Run(field, func(t *testing.T) {
			f := newFixture()
			delete(f.info, field)
			b, err := fixtureBackend(t, f)
			if b != nil || !errors.Is(err, runtime.ErrIsolationUnverified) {
				t.Fatalf("%v %v", b, err)
			}
		})
	}
}
func TestMismatchNeverDeletes(t *testing.T) {
	for _, drift := range []string{"owner", "image", "memory", "mount", "network", "privileged", "security", "replacement", "renamed"} {
		t.Run(drift, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture()
			b, e := fixtureBackend(t, f)
			if e != nil {
				t.Fatal(e)
			}
			defer b.Close()
			i := intent()
			obs, e := b.Create(ctx, i)
			if e != nil {
				t.Fatal(e)
			}
			f.mu.Lock()
			switch drift {
			case "owner":
				f.object.Config.Labels["io.holodeck.owner"] = "other"
			case "image":
				f.object.Image = "other"
			case "memory":
				f.object.HostConfig.Memory++
			case "mount":
				f.object.HostConfig.Binds = []string{"/:/host"}
			case "network":
				f.object.HostConfig.NetworkMode = "bridge"
			case "privileged":
				f.object.HostConfig.Privileged = true
			case "security":
				f.object.HostConfig.SecurityOpt = nil
			case "replacement":
				f.object.ID = strings.Repeat("e", 64)
			case "renamed":
				f.object.Name = "/other"
			}
			f.mu.Unlock()
			if e = b.Retire(ctx, i, obs); e == nil {
				t.Fatal("drift accepted")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, r := range f.requests {
				if strings.HasPrefix(r, "DELETE") {
					t.Fatal("unsafe deletion")
				}
			}
		})
	}
}
func TestImageVolumeRejectedBeforeCreate(t *testing.T) {
	f := newFixture()
	f.imageVolumes = true
	b, err := fixtureBackend(t, f)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err = b.Create(context.Background(), intent()); !errors.Is(err, runtime.ErrProfileMismatch) {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.object != nil {
		t.Fatal("container created")
	}
}

// The HTTP protocol fixture uses loopback in restricted test environments.
// Production transport is independently exercised over a Unix socket when permitted.
type rewriteTransport struct {
	url       *url.URL
	transport http.RoundTripper
}

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme = r.url.Scheme
	req.URL.Host = r.url.Host
	return r.transport.RoundTrip(req)
}
func fixtureBackend(t *testing.T, f *fixture) (*Backend, error) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	b := &Backend{dial: func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", u.Host) }, client: &http.Client{Transport: rewriteTransport{u, srv.Client().Transport}, Timeout: time.Second}}
	if err = b.preflight(context.Background()); err != nil {
		return nil, err
	}
	return b, nil
}
func TestProductionUnixTransport(t *testing.T) {
	f := newFixture()
	b, err := Open(context.Background(), socket(t, f))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err = b.Inspect(context.Background(), intent(), ""); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestWorkspaceFiniteLifetimeAndIncarnation(t *testing.T) {
	ctx := context.Background()
	f := newFixture()
	b, e := fixtureBackend(t, f)
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	i := intent()
	i.Profile.WorkspaceTTLSeconds = 600
	o, e := b.Create(ctx, i)
	if e != nil || o.Ready {
		t.Fatal(o, e)
	}
	o, e = b.Start(ctx, i, o)
	if e != nil || !o.Ready || o.RunEpoch == "" {
		t.Fatal(o, e)
	}
	f.mu.Lock()
	if len(f.createBody.Cmd) != 1 || f.createBody.Cmd[0] != "600" {
		t.Error("unbounded runtime lifetime")
	}
	f.object.State.StartedAt = "2026-12-25T10:00:01Z"
	f.mu.Unlock()
	after, e := b.Inspect(ctx, i, o.BackendID)
	if e != nil || after.RunEpoch == o.RunEpoch {
		t.Fatal(after, e)
	}
	if _, e = b.Execute(ctx, i, o, []string{"true"}, nil); !errors.Is(e, runtime.ErrIsolationUnverified) {
		t.Fatal(e)
	}
}

func TestPostgresWorkspaceExampleRemainsDisconnected(t *testing.T) {
	raw, err := os.ReadFile("../../../deploy/policy.go-postgres-workspace.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg policy.Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	p, err := policy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := p.Authorize("development-agent", "go-postgres-workspace", policy.Provision)
	if err != nil {
		t.Fatal(err)
	}
	i := intent()
	i.Profile = profile
	i.Identity.ProfileID = profile.ID
	i.Identity.Capability = "go-postgres-workspace"
	got, err := desired(i)
	if err != nil {
		t.Fatal(err)
	}
	h := got.HostConfig
	if !got.NetworkDisabled || got.User != "10001:10001" || h.NetworkMode != "none" || h.IpcMode != "private" || !h.ReadonlyRootfs || h.Privileged || len(h.Binds) != 0 || len(h.Mounts) != 0 || len(h.PortBindings) != 0 || h.PublishAllPorts || len(h.CapAdd) != 0 || len(h.CapDrop) != 1 || h.CapDrop[0] != "ALL" || h.Memory != int64(profile.MemoryBytes) || h.MemorySwap != h.Memory || h.PidsLimit != int64(profile.PIDs) || len(got.Cmd) != 1 || got.Cmd[0] != "14400" || len(h.Tmpfs) != 2 || h.ShmSize != 8*mib {
		t.Fatalf("postgres profile weakened runtime constraints: %+v", got)
	}
	if _, err = p.Authorize("other-agent", "go-postgres-workspace", policy.Provision); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
}

func TestInventoryIncludesStoppedAndRejectsForeign(t *testing.T) {
	f := newFixture()
	b, e := fixtureBackend(t, f)
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	ctx := context.Background()
	if items, e := b.Inventory(ctx); e != nil || len(items) != 0 {
		t.Fatal(items, e)
	}
	i := intent()
	o, e := b.Create(ctx, i)
	if e != nil {
		t.Fatal(e)
	}
	if o.Ready {
		t.Fatal("expected stopped")
	}
	items, e := b.Inventory(ctx)
	if e != nil || len(items) != 1 || items[0].Identity != i.Identity || items[0].BackendID != o.BackendID {
		t.Fatal(items, e)
	}
	f.mu.Lock()
	f.inventoryExtra = []map[string]any{{"Id": strings.Repeat("f", 64), "Names": []string{"/foreign"}, "Labels": map[string]string{}}}
	f.mu.Unlock()
	if _, e = b.Inventory(ctx); !errors.Is(e, runtime.ErrOwnershipMismatch) {
		t.Fatal(e)
	}
	f.mu.Lock()
	f.inventoryExtra = nil
	f.object.Config.Labels["io.holodeck.generation"] = "01"
	f.mu.Unlock()
	if _, e = b.Inventory(ctx); !errors.Is(e, runtime.ErrOwnershipMismatch) {
		t.Fatal(e)
	}
}
func TestDisposableRuntimeLifetimeBound(t *testing.T) {
	i := intent()
	c, e := desired(i)
	if e != nil || len(c.Cmd) != 1 || c.Cmd[0] != "420" {
		t.Fatal(c.Cmd, e)
	}
}

func TestHostCapacityHeadroom(t *testing.T) {
	f := newFixture()
	f.info["MemTotal"] = int64(4) << 30
	f.info["NCPU"] = 4
	b, e := fixtureBackend(t, f)
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	c := policy.Capacity{MaxActive: 2, CPUMillicores: 4000, MemoryBytes: 3 << 30, DiskBytes: 2 << 30, PIDs: 384}
	if e = b.CheckCapacity(context.Background(), c); e != nil {
		t.Fatal(e)
	}
	c.MemoryBytes = 4 << 30
	if e = b.CheckCapacity(context.Background(), c); e == nil {
		t.Fatal("no host memory reserve")
	}
	c.MemoryBytes = 1 << 30
	c.CPUMillicores = 5000
	if e = b.CheckCapacity(context.Background(), c); e == nil {
		t.Fatal("oversubscribed CPU")
	}
	f.mu.Lock()
	delete(f.info, "MemTotal")
	f.mu.Unlock()
	if e = b.CheckCapacity(context.Background(), c); !errors.Is(e, runtime.ErrIsolationUnverified) {
		t.Fatal(e)
	}
}
