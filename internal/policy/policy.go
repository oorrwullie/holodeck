// Package policy compiles administrator-controlled, immutable authorization
// policy. No consumer request can set runtime configuration.
package policy

import (
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Action string

const (
	Provision       Action = "provision"
	Inspect         Action = "inspect"
	Retire          Action = "retire"
	Execute         Action = "execute"
	GetOperation    Action = "get_operation"
	CancelOperation Action = "cancel_operation"
)

var ErrDenied = errors.New("access denied")
var commandPattern = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)
var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}[a-z0-9]$`)

func validName(s string) bool { return namePattern.MatchString(s) }
func validHex(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func validAction(a Action) bool {
	switch a {
	case Provision, Inspect, Retire, Execute, GetOperation, CancelOperation:
		return true
	}
	return false
}

// Profile describes a disconnected, unprivileged execution environment.
// Network access, privileged mode, host mounts and runtime sockets are not
// configurable in this version. A runtime adapter must enforce this policy.
type Profile struct {
	ID                  string `json:"id"`
	Runtime             string `json:"runtime"`
	ImageDigest         string `json:"image_digest"`
	CPUMillicores       uint32 `json:"cpu_millicores"`
	MemoryBytes         uint64 `json:"memory_bytes"`
	DiskBytes           uint64 `json:"disk_bytes"`
	PIDs                uint32 `json:"pids"`
	MaxExecutionSeconds uint32 `json:"max_execution_seconds"`
	MaxOutputBytes      uint32 `json:"max_output_bytes"`
	FixedCommand        string `json:"fixed_command,omitempty"`
	WorkspaceTTLSeconds uint32 `json:"workspace_ttl_seconds,omitempty"`
}

func (p Profile) validate() error {
	if !validName(p.ID) || !validName(p.Runtime) || !strings.HasPrefix(p.ImageDigest, "sha256:") || !validHex(strings.TrimPrefix(p.ImageDigest, "sha256:")) {
		return errors.New("invalid profile identity or image digest")
	}
	if p.FixedCommand != "" && (!path.IsAbs(p.FixedCommand) || path.Clean(p.FixedCommand) != p.FixedCommand || p.FixedCommand == "/" || len(p.FixedCommand) > 256 || !commandPattern.MatchString(p.FixedCommand)) {
		return errors.New("invalid fixed command")
	}
	if p.WorkspaceTTLSeconds != 0 && (p.WorkspaceTTLSeconds < p.MaxExecutionSeconds || p.WorkspaceTTLSeconds > 86400 || p.FixedCommand != "") {
		return errors.New("invalid workspace lifetime or fixed command")
	}
	if p.CPUMillicores == 0 || p.MemoryBytes == 0 || p.DiskBytes == 0 || p.PIDs == 0 || p.MaxExecutionSeconds == 0 || p.MaxExecutionSeconds > 3600 || p.MaxOutputBytes == 0 || p.MaxOutputBytes > 65536 {
		return errors.New("invalid or unbounded profile limits")
	}
	return nil
}

type Capability struct {
	Name      string `json:"name"`
	ProfileID string `json:"profile_id"`
}
type Grant struct {
	Capability string   `json:"capability"`
	Actions    []Action `json:"actions"`
}
type Principal struct {
	ID                string   `json:"id"`
	CertificateSHA256 []string `json:"certificate_sha256"`
	Grants            []Grant  `json:"grants"`
}
type Config struct {
	Capacity     *Capacity    `json:"capacity,omitempty"`
	Profiles     []Profile    `json:"profiles"`
	Capabilities []Capability `json:"capabilities"`
	Principals   []Principal  `json:"principals"`
}
type AllowedCapability struct {
	Name      string
	ProfileID string
	Actions   []Action
	Workspace bool
}
type Resource struct {
	Owner      string
	Capability string
	ProfileID  string
}
type Policy struct {
	capacity         Capacity
	explicitCapacity bool
	profiles         map[string]Profile
	capabilities     map[string]string
	identities       map[string]string
	grants           map[string]map[string]map[Action]bool
}

// New copies and validates all inputs before exposing any authorization decision.
func New(cfg Config) (*Policy, error) {
	p := &Policy{profiles: map[string]Profile{}, capabilities: map[string]string{}, identities: map[string]string{}, grants: map[string]map[string]map[Action]bool{}}
	p.capacity = DefaultCapacity()
	if cfg.Capacity != nil {
		p.capacity = *cfg.Capacity
		p.explicitCapacity = true
	}
	if err := p.capacity.validate(); err != nil {
		return nil, err
	}
	if len(cfg.Profiles) == 0 || len(cfg.Capabilities) == 0 || len(cfg.Principals) == 0 {
		return nil, errors.New("empty policy")
	}
	for _, v := range cfg.Profiles {
		if err := v.validate(); err != nil {
			return nil, fmt.Errorf("profile: %w", err)
		}
		if !p.capacity.Fits(v) {
			return nil, errors.New("profile exceeds aggregate capacity")
		}
		if _, ok := p.profiles[v.ID]; ok {
			return nil, errors.New("duplicate profile")
		}
		p.profiles[v.ID] = v
	}
	for _, v := range cfg.Capabilities {
		if !validName(v.Name) {
			return nil, errors.New("invalid capability name")
		}
		if _, ok := p.profiles[v.ProfileID]; !ok {
			return nil, errors.New("unknown capability profile")
		}
		if _, ok := p.capabilities[v.Name]; ok {
			return nil, errors.New("duplicate capability")
		}
		p.capabilities[v.Name] = v.ProfileID
	}
	for _, v := range cfg.Principals {
		if !validName(v.ID) || len(v.CertificateSHA256) == 0 {
			return nil, errors.New("invalid principal")
		}
		if _, ok := p.grants[v.ID]; ok {
			return nil, errors.New("duplicate principal")
		}
		p.grants[v.ID] = map[string]map[Action]bool{}
		for _, f := range v.CertificateSHA256 {
			if !validHex(f) {
				return nil, errors.New("invalid certificate fingerprint")
			}
			if _, ok := p.identities[f]; ok {
				return nil, errors.New("duplicate certificate fingerprint")
			}
			p.identities[f] = v.ID
		}
		for _, g := range v.Grants {
			if _, ok := p.capabilities[g.Capability]; !ok {
				return nil, errors.New("unknown grant capability")
			}
			if _, ok := p.grants[v.ID][g.Capability]; ok {
				return nil, errors.New("duplicate grant")
			}
			if len(g.Actions) == 0 {
				return nil, errors.New("empty grant")
			}
			actions := map[Action]bool{}
			for _, a := range g.Actions {
				if !validAction(a) || actions[a] {
					return nil, errors.New("invalid or duplicate action")
				}
				actions[a] = true
			}
			p.grants[v.ID][g.Capability] = actions
		}
	}
	return p, nil
}
func (p *Policy) PrincipalForCertificate(fingerprint string) (string, bool) {
	id, ok := p.identities[fingerprint]
	return id, ok
}
func (p *Policy) Authorize(principal, capability string, action Action) (Profile, error) {
	if !p.grants[principal][capability][action] {
		return Profile{}, ErrDenied
	}
	return p.profiles[p.capabilities[capability]], nil
}

// AuthorizeResource uses authoritative resource data, never caller-supplied
// ownership. Profile drift fails closed rather than reassigning a resource.
func (p *Policy) AuthorizeResource(principal string, r Resource, action Action) (Profile, error) {
	if principal == "" || principal != r.Owner {
		return Profile{}, ErrDenied
	}
	profile, err := p.Authorize(principal, r.Capability, action)
	if err != nil || profile.ID != r.ProfileID {
		return Profile{}, ErrDenied
	}
	return profile, nil
}
func (p *Policy) Discover(principal string) []AllowedCapability {
	var out []AllowedCapability
	for name, actions := range p.grants[principal] {
		c := AllowedCapability{Name: name, ProfileID: p.capabilities[name], Workspace: p.profiles[p.capabilities[name]].WorkspaceTTLSeconds != 0}
		for a := range actions {
			c.Actions = append(c.Actions, a)
		}
		slices.Sort(c.Actions)
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b AllowedCapability) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// HasPrincipal reports whether the static policy recognizes a principal.
func (p *Policy) HasPrincipal(id string) bool {
	for _, principal := range p.identities {
		if principal == id {
			return true
		}
	}
	return false
}
