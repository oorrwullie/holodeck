package docker

import (
	"context"
	"errors"
	"github.com/oorrwullie/holodeck/internal/policy"
	"net/http"
	"strconv"
	"strings"

	"github.com/oorrwullie/holodeck/internal/runtime"
)

// Inventory includes stopped containers and considers both managed names and
// labels. A malformed managed item is an inconsistency, not a safe absence.
func (b *Backend) Inventory(ctx context.Context) ([]runtime.InventoryItem, error) {
	if e := b.preflight(ctx); e != nil {
		return nil, e
	}
	var list []struct {
		ID     string `json:"Id"`
		Names  []string
		Labels map[string]string
	}
	if e := b.call(ctx, http.MethodGet, "/containers/json?all=true", nil, &list); e != nil {
		return nil, e
	}
	if list == nil || len(list) > 4096 {
		return nil, runtime.ErrIsolationUnverified
	}
	out := make([]runtime.InventoryItem, 0)
	for _, c := range list {
		managed := false
		for _, name := range c.Names {
			managed = managed || strings.HasPrefix(name, "/holodeck-")
		}
		for k := range c.Labels {
			managed = managed || strings.HasPrefix(k, "io.holodeck.")
		}
		if !managed {
			return nil, runtime.ErrOwnershipMismatch
		}
		l := c.Labels
		generation, e := strconv.ParseUint(l["io.holodeck.generation"], 10, 64)
		id := runtime.Identity{SandboxID: l["io.holodeck.sandbox"], Generation: generation, OperationID: l["io.holodeck.operation"], Owner: l["io.holodeck.owner"], Capability: l["io.holodeck.capability"], ProfileID: l["io.holodeck.profile"]}
		if e != nil || generation != 1 || l["io.holodeck.generation"] != "1" || !backendPattern.MatchString(c.ID) || !idPattern.MatchString(id.SandboxID) || !idPattern.MatchString(id.OperationID) || id.Owner == "" || id.Capability == "" || id.ProfileID == "" || len(c.Names) != 1 || c.Names[0] != "/"+name(id) {
			return nil, runtime.ErrOwnershipMismatch
		}
		out = append(out, runtime.InventoryItem{Identity: id, BackendID: c.ID})
	}
	return out, nil
}

var _ runtime.InventoryReader = (*Backend)(nil)

// CheckCapacity rejects clearly oversized reservations relative to Docker's
// reported host CPU/memory. The operator must additionally budget the
// delegated parent cgroup, other services, kernel and image storage.
func (b *Backend) CheckCapacity(ctx context.Context, c policy.Capacity) error {
	var info struct {
		MemTotal int64
		NCPU     int
	}
	if e := b.call(ctx, http.MethodGet, "/info", nil, &info); e != nil {
		return e
	}
	if info.MemTotal <= 0 || info.NCPU <= 0 {
		return runtime.ErrIsolationUnverified
	}
	mem := uint64(info.MemTotal)
	reserve := max(uint64(512<<20), mem/8)
	if mem <= reserve || c.MemoryBytes > mem-reserve || (c.CPUMillicores+999)/1000 > uint64(info.NCPU) {
		return errors.New("configured sandbox capacity exceeds reported host CPU or memory headroom")
	}
	return nil
}
