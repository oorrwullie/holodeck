package policy

import "errors"

// Capacity is an administrator-owned aggregate reservation budget, not a
// consumer request parameter or a claim about available physical resources.
type Capacity struct {
	MaxActive     uint32 `json:"max_active"`
	CPUMillicores uint64 `json:"cpu_millicores"`
	MemoryBytes   uint64 `json:"memory_bytes"`
	DiskBytes     uint64 `json:"disk_bytes"`
	PIDs          uint64 `json:"pids"`
}

const MaxActive = 8

func DefaultCapacity() Capacity {
	return Capacity{MaxActive: MaxActive, CPUMillicores: 4000, MemoryBytes: 4 << 30, DiskBytes: 4 << 30, PIDs: 512}
}
func (c Capacity) validate() error {
	if c.MaxActive == 0 || c.MaxActive > MaxActive || c.CPUMillicores == 0 || c.CPUMillicores > 256000 || c.MemoryBytes == 0 || c.MemoryBytes > 1<<40 || c.DiskBytes == 0 || c.DiskBytes > 1<<40 || c.PIDs == 0 || c.PIDs > 1<<20 {
		return errors.New("invalid aggregate capacity")
	}
	return nil
}
func (c Capacity) Fits(p Profile) bool {
	return uint64(p.CPUMillicores) <= c.CPUMillicores && p.MemoryBytes <= c.MemoryBytes && p.DiskBytes <= c.DiskBytes && uint64(p.PIDs) <= c.PIDs
}
func (p *Policy) Capacity() Capacity { return p.capacity }

// ExplicitCapacity reports whether the operator declared a host budget.
func (p *Policy) ExplicitCapacity() bool { return p.explicitCapacity }
