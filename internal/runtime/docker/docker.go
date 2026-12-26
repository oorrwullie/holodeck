// Package docker implements a deliberately narrow rootless Docker adapter.
// Consumers cannot supply socket paths, image names, mounts or Docker options.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oorrwullie/holodeck/internal/runtime"
)

const api = "/v1.44"
const mib = 1 << 20

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var backendPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var errConflict = errors.New("docker conflict")

type Backend struct {
	client *http.Client
	dial   func(context.Context) (net.Conn, error)
}

// Open connects only to a locally configured Unix socket, never DOCKER_HOST.
func Open(ctx context.Context, socket string) (*Backend, error) {
	if !filepath.IsAbs(socket) {
		return nil, runtime.ErrUnavailable
	}
	info, err := os.Stat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return nil, runtime.ErrUnavailable
	}
	dial := func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", socket) }
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }, DisableCompression: true}
	b := &Backend{dial: dial, client: &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if err := b.preflight(ctx); err != nil {
		b.Close()
		return nil, err
	}
	return b, nil
}
func (b *Backend) Close() { b.client.CloseIdleConnections() }
func (b *Backend) call(ctx context.Context, method, path string, body, out any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+api+path, payload)
	if err != nil {
		return runtime.ErrUnavailable
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := b.client.Do(req)
	if err != nil {
		return runtime.ErrUnavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 404:
		return runtime.ErrNotFound
	case 409:
		return errConflict
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return runtime.ErrUnavailable
	}
	if out == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 2*mib+1))
	if err != nil || len(data) > 2*mib {
		return runtime.ErrUnavailable
	}
	if json.Unmarshal(data, out) != nil {
		return runtime.ErrUnavailable
	}
	return nil
}
func (b *Backend) preflight(ctx context.Context) error {
	var info struct {
		OSType, CgroupVersion, CgroupDriver            string
		SecurityOptions                                []string
		MemoryLimit, SwapLimit, CpuCfsQuota, PidsLimit bool
	}
	if err := b.call(ctx, http.MethodGet, "/info", nil, &info); err != nil {
		return runtime.ErrUnavailable
	}
	rootless, seccomp := false, false
	for _, opt := range info.SecurityOptions {
		rootless = rootless || opt == "name=rootless"
		seccomp = seccomp || opt == "name=seccomp,profile=builtin" || opt == "name=seccomp,profile=default"
	}
	if info.OSType != "linux" || info.CgroupVersion != "2" || info.CgroupDriver != "systemd" || !rootless || !seccomp || !info.MemoryLimit || !info.SwapLimit || !info.CpuCfsQuota || !info.PidsLimit {
		return runtime.ErrIsolationUnverified
	}
	return nil
}

type config struct {
	Image, User, WorkingDir string
	Entrypoint, Cmd         []string
	Labels                  map[string]string
	NetworkDisabled         bool
	Healthcheck             *healthcheck
	Volumes                 map[string]json.RawMessage
	OnBuild                 []string
}
type healthcheck struct{ Test []string }
type hostConfig struct {
	NetworkMode, PidMode, IpcMode, UTSMode, UsernsMode, CgroupnsMode       string
	ReadonlyRootfs, Privileged, AutoRemove                                 bool
	CapAdd, CapDrop, SecurityOpt, Binds, VolumesFrom, ExtraHosts, GroupAdd []string
	Devices, DeviceRequests, DeviceCgroupRules, Mounts                     []json.RawMessage
	PortBindings, Sysctls                                                  map[string]json.RawMessage
	PublishAllPorts                                                        bool
	Memory, MemorySwap, NanoCpus, PidsLimit, ShmSize                       int64
	Tmpfs                                                                  map[string]string
	RestartPolicy                                                          struct {
		Name              string
		MaximumRetryCount int
	}
	LogConfig struct {
		Type   string
		Config map[string]string
	}
}
type createConfig struct {
	config
	HostConfig hostConfig
}
type inspected struct {
	ID          string `json:"Id"`
	Name, Image string
	Config      *config
	HostConfig  *hostConfig
	State       *struct {
		Running, Paused, Restarting, Dead bool
		StartedAt                         string
	}
	Mounts          []struct{ Type, Destination string }
	NetworkSettings *struct{ Networks map[string]json.RawMessage }
}

func name(i runtime.Identity) string { return "holodeck-" + i.SandboxID }
func labels(i runtime.Identity) map[string]string {
	return map[string]string{
		"io.holodeck.sandbox": i.SandboxID, "io.holodeck.generation": fmt.Sprint(i.Generation),
		"io.holodeck.operation": i.OperationID, "io.holodeck.owner": i.Owner,
		"io.holodeck.capability": i.Capability, "io.holodeck.profile": i.ProfileID,
	}
}
func desired(i runtime.Intent) (createConfig, error) {
	p := i.Profile
	if !idPattern.MatchString(i.Identity.SandboxID) || !idPattern.MatchString(i.Identity.OperationID) || i.Identity.Generation != 1 || p.Runtime != "docker" || p.ID != i.Identity.ProfileID || !strings.HasPrefix(p.ImageDigest, "sha256:") || !backendPattern.MatchString(strings.TrimPrefix(p.ImageDigest, "sha256:")) || p.MemoryBytes < 32*mib || p.MemoryBytes > 1<<40 || p.DiskBytes < 32*mib || p.DiskBytes > 1<<40 || p.CPUMillicores == 0 || p.PIDs == 0 {
		return createConfig{}, runtime.ErrProfileMismatch
	}
	c := createConfig{config: config{Image: p.ImageDigest, User: "10001:10001", WorkingDir: "/workspace", Entrypoint: []string{"/bin/sleep"}, Cmd: []string{fmt.Sprint(runtime.DisposableIdleSeconds + uint64(p.MaxExecutionSeconds) + runtime.DisposableCleanupSeconds)}, Labels: labels(i.Identity), NetworkDisabled: true, Healthcheck: &healthcheck{Test: []string{"NONE"}}}}
	// Bound workspace lifetime at the runtime too, even if the supervisor is down.
	if p.WorkspaceTTLSeconds != 0 {
		if p.WorkspaceTTLSeconds > 86400 || p.WorkspaceTTLSeconds < p.MaxExecutionSeconds || p.FixedCommand != "" {
			return createConfig{}, runtime.ErrProfileMismatch
		}
		c.Cmd = []string{fmt.Sprint(p.WorkspaceTTLSeconds)}
	}
	h := &c.HostConfig
	h.NetworkMode = "none"
	h.IpcMode = "private"
	h.CgroupnsMode = "private"
	h.ReadonlyRootfs = true
	h.CapDrop = []string{"ALL"}
	h.SecurityOpt = []string{"no-new-privileges:true"}
	h.Memory = int64(p.MemoryBytes)
	h.MemorySwap = h.Memory
	h.NanoCpus = int64(p.CPUMillicores) * 1000000
	h.PidsLimit = int64(p.PIDs)
	h.ShmSize = 8 * mib
	h.Tmpfs = map[string]string{"/workspace": fmt.Sprintf("rw,nosuid,nodev,exec,size=%d,uid=10001,gid=10001,mode=0700", p.DiskBytes-24*mib), "/tmp": "rw,nosuid,nodev,noexec,size=16777216,mode=1777"}
	h.RestartPolicy.Name = "no"
	h.LogConfig.Type = "none"
	return c, nil
}
func (b *Backend) observe(ctx context.Context, i runtime.Intent, lookup string) (runtime.Observation, error) {
	want, err := desired(i)
	if err != nil {
		return runtime.Observation{}, err
	}
	var got inspected
	if err := b.call(ctx, http.MethodGet, "/containers/"+lookup+"/json", nil, &got); err != nil {
		return runtime.Observation{}, err
	}
	if !backendPattern.MatchString(got.ID) || got.Name != "/"+name(i.Identity) || got.Config == nil {
		return runtime.Observation{}, runtime.ErrOwnershipMismatch
	}
	for k, v := range want.Labels {
		if got.Config.Labels[k] != v {
			return runtime.Observation{}, runtime.ErrOwnershipMismatch
		}
	}
	g, h := got.Config, got.HostConfig
	w := want.HostConfig
	if got.Image != want.Image || g.Image != want.Image || g.User != want.User || g.WorkingDir != want.WorkingDir || !slices.Equal(g.Entrypoint, want.Entrypoint) || !slices.Equal(g.Cmd, want.Cmd) || !g.NetworkDisabled || g.Healthcheck == nil || !slices.Equal(g.Healthcheck.Test, []string{"NONE"}) || len(g.Volumes) != 0 || h == nil {
		return runtime.Observation{}, runtime.ErrIsolationUnverified
	}
	if h.Memory != w.Memory || h.MemorySwap != w.MemorySwap || h.NanoCpus != w.NanoCpus || h.PidsLimit != w.PidsLimit || h.ShmSize != w.ShmSize || !maps.Equal(h.Tmpfs, w.Tmpfs) {
		return runtime.Observation{}, runtime.ErrProfileMismatch
	}
	if h.NetworkMode != "none" || h.PidMode != "" || h.IpcMode != "private" || h.UTSMode != "" || h.UsernsMode != "" || h.CgroupnsMode != "private" || !h.ReadonlyRootfs || h.Privileged || h.AutoRemove || !slices.Equal(h.CapDrop, w.CapDrop) || !slices.Equal(h.SecurityOpt, w.SecurityOpt) || len(h.CapAdd)+len(h.Binds)+len(h.VolumesFrom)+len(h.ExtraHosts)+len(h.GroupAdd)+len(h.Devices)+len(h.DeviceRequests)+len(h.DeviceCgroupRules)+len(h.Mounts)+len(h.PortBindings)+len(h.Sysctls) != 0 || h.PublishAllPorts || h.RestartPolicy.Name != "no" || h.LogConfig.Type != "none" || got.State == nil || got.NetworkSettings == nil {
		return runtime.Observation{}, runtime.ErrIsolationUnverified
	}
	for network := range got.NetworkSettings.Networks {
		if network != "none" {
			return runtime.Observation{}, runtime.ErrIsolationUnverified
		}
	}
	for _, m := range got.Mounts {
		if m.Type != "tmpfs" || (m.Destination != "/workspace" && m.Destination != "/tmp") {
			return runtime.Observation{}, runtime.ErrIsolationUnverified
		}
	}
	ready := got.State.Running && !got.State.Paused && !got.State.Restarting && !got.State.Dead
	epoch := ""
	if i.Profile.WorkspaceTTLSeconds != 0 && ready {
		stamp, e := time.Parse(time.RFC3339Nano, got.State.StartedAt)
		if e != nil || stamp.IsZero() {
			return runtime.Observation{}, runtime.ErrIsolationUnverified
		}
		epoch = stamp.UTC().Format(time.RFC3339Nano)
	}
	return runtime.Observation{Identity: i.Identity, BackendID: got.ID, RunEpoch: epoch, Profile: i.Profile, Ready: ready, IsolationVerified: true}, nil
}
func (b *Backend) Inspect(ctx context.Context, i runtime.Intent, expectedID string) (runtime.Observation, error) {
	if err := b.preflight(ctx); err != nil {
		return runtime.Observation{}, err
	}
	if !idPattern.MatchString(i.Identity.SandboxID) {
		return runtime.Observation{}, runtime.ErrOwnershipMismatch
	}
	if expectedID != "" {
		if !backendPattern.MatchString(expectedID) {
			return runtime.Observation{}, runtime.ErrOwnershipMismatch
		}
		obs, err := b.observe(ctx, i, expectedID)
		if !errors.Is(err, runtime.ErrNotFound) {
			if err == nil && obs.BackendID != expectedID {
				return runtime.Observation{}, runtime.ErrOwnershipMismatch
			}
			return obs, err
		}
		// A replacement under the old name is not proof of safe absence.
		obs, err = b.observe(ctx, i, name(i.Identity))
		if err == nil {
			return runtime.Observation{}, runtime.ErrOwnershipMismatch
		}
		return obs, err
	}
	return b.observe(ctx, i, name(i.Identity))
}
func (b *Backend) Create(ctx context.Context, i runtime.Intent) (runtime.Observation, error) {
	want, err := desired(i)
	if err != nil {
		return runtime.Observation{}, err
	}
	obs, err := b.Inspect(ctx, i, "")
	if errors.Is(err, runtime.ErrNotFound) {
		// Only use an administrator-preloaded image ID; never pull or interpolate a tag.
		var image struct {
			ID     string `json:"Id"`
			Config *config
			Os     string
		}
		if err = b.call(ctx, http.MethodGet, "/images/"+want.Image+"/json", nil, &image); err != nil {
			return runtime.Observation{}, runtime.ErrUnavailable
		}
		if image.ID != want.Image || image.Os != "linux" || image.Config == nil || len(image.Config.Volumes) != 0 {
			return runtime.Observation{}, runtime.ErrProfileMismatch
		}
		err = b.call(ctx, http.MethodPost, "/containers/create?name="+name(i.Identity), want, nil)
		if err != nil && !errors.Is(err, errConflict) {
			return runtime.Observation{}, runtime.ErrUnavailable
		}
		obs, err = b.Inspect(ctx, i, "")
	}
	if err != nil {
		return runtime.Observation{}, err
	}
	return obs, nil
}
func (b *Backend) Start(ctx context.Context, i runtime.Intent, obs runtime.Observation) (runtime.Observation, error) {
	if err := runtime.Verify(i, obs); err != nil {
		return runtime.Observation{}, err
	}
	if !backendPattern.MatchString(obs.BackendID) {
		return runtime.Observation{}, runtime.ErrOwnershipMismatch
	}
	current, err := b.Inspect(ctx, i, obs.BackendID)
	if err != nil {
		return runtime.Observation{}, err
	}
	if current.BackendID != obs.BackendID {
		return runtime.Observation{}, runtime.ErrOwnershipMismatch
	}
	if current.Ready {
		return current, nil
	}
	if err = b.call(ctx, http.MethodPost, "/containers/"+obs.BackendID+"/start", nil, nil); err != nil {
		return runtime.Observation{}, runtime.ErrUnavailable
	}
	after, err := b.Inspect(ctx, i, obs.BackendID)
	if err == nil && after.BackendID != obs.BackendID {
		return runtime.Observation{}, runtime.ErrOwnershipMismatch
	}
	return after, err
}
func (b *Backend) Retire(ctx context.Context, i runtime.Intent, obs runtime.Observation) error {
	if err := runtime.Verify(i, obs); err != nil {
		return err
	}
	if !backendPattern.MatchString(obs.BackendID) {
		return runtime.ErrOwnershipMismatch
	}
	current, err := b.Inspect(ctx, i, obs.BackendID)
	if err != nil {
		return err
	}
	if current.BackendID != obs.BackendID {
		return runtime.ErrOwnershipMismatch
	}
	// Delete by full immutable container ID, never by mutable name.
	err = b.call(ctx, http.MethodDelete, "/containers/"+obs.BackendID+"?force=true&v=false", nil, nil)
	if errors.Is(err, runtime.ErrNotFound) {
		return nil
	}
	if err != nil {
		return runtime.ErrUnavailable
	}
	return nil
}

var _ runtime.Backend = (*Backend)(nil)
