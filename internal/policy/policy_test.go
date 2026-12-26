package policy

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func fixture() Config {
	return Config{
		Profiles:     []Profile{{ID: "go-test-v1", Runtime: "docker", ImageDigest: "sha256:" + strings.Repeat("a", 64), CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 128, MaxExecutionSeconds: 60, MaxOutputBytes: 1024}},
		Capabilities: []Capability{{Name: "go-test", ProfileID: "go-test-v1"}, {Name: "side-test", ProfileID: "go-test-v1"}},
		Principals:   []Principal{{ID: "agent-one", CertificateSHA256: []string{strings.Repeat("b", 64)}, Grants: []Grant{{Capability: "go-test", Actions: []Action{Provision, Inspect, Execute}}}}, {ID: "agent-two", CertificateSHA256: []string{strings.Repeat("c", 64)}, Grants: []Grant{{Capability: "side-test", Actions: []Action{Inspect}}}}},
	}
}
func TestPolicy(t *testing.T) {
	cfg := fixture()
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := p.Authorize("agent-one", "go-test", Execute)
	if err != nil || profile != cfg.Profiles[0] {
		t.Fatalf("profile=%+v err=%v", profile, err)
	}
	for _, tc := range []struct {
		principal, capability string
		action                Action
	}{
		{"agent-one", "go-test", Retire}, {"agent-two", "go-test", Execute}, {"unknown", "go-test", Inspect}, {"agent-one", "side-test", Inspect}, {"agent-one", "go-test", "all"},
	} {
		if _, err := p.Authorize(tc.principal, tc.capability, tc.action); !errors.Is(err, ErrDenied) {
			t.Errorf("allowed %+v", tc)
		}
	}
	if id, ok := p.PrincipalForCertificate(strings.Repeat("b", 64)); !ok || id != "agent-one" {
		t.Fatal("fingerprint mapping failed")
	}
	if _, ok := p.PrincipalForCertificate(strings.Repeat("d", 64)); ok {
		t.Fatal("unknown certificate")
	}
	want := []AllowedCapability{{Name: "go-test", ProfileID: "go-test-v1", Actions: []Action{Execute, Inspect, Provision}}}
	if got := p.Discover("agent-one"); !reflect.DeepEqual(got, want) {
		t.Fatalf("discover=%+v want=%+v", got, want)
	}
	// Caller mutation cannot alter compiled grants or profile definition.
	cfg.Profiles[0].PIDs = 1
	cfg.Principals[0].Grants[0].Actions[0] = Retire
	got := p.Discover("agent-one")
	got[0].Actions[0] = Retire
	if !reflect.DeepEqual(p.Discover("agent-one"), want) {
		t.Fatal("policy changed after mutation")
	}
	prof, _ := p.Authorize("agent-one", "go-test", Execute)
	if prof.PIDs != 128 {
		t.Fatal("profile changed")
	}
}
func TestResourceAuthorization(t *testing.T) {
	p, _ := New(fixture())
	r := Resource{Owner: "agent-one", Capability: "go-test", ProfileID: "go-test-v1"}
	if _, err := p.AuthorizeResource("agent-one", r, Execute); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		principal string
		r         Resource
		a         Action
	}{
		{"agent-two", r, Execute}, {"agent-one", r, Retire}, {"agent-one", Resource{Owner: "agent-one", Capability: "go-test", ProfileID: "other-v1"}, Execute}, {"", r, Execute},
	} {
		if _, err := p.AuthorizeResource(tc.principal, tc.r, tc.a); !errors.Is(err, ErrDenied) {
			t.Errorf("allowed %+v", tc)
		}
	}
}
func TestInvalidPolicy(t *testing.T) {
	tests := map[string]func(*Config){
		"empty":                            func(c *Config) { *c = Config{} },
		"floating image":                   func(c *Config) { c.Profiles[0].ImageDigest = "latest" },
		"workspace beyond limit":           func(c *Config) { c.Profiles[0].WorkspaceTTLSeconds = 86401 },
		"workspace below command deadline": func(c *Config) { c.Profiles[0].WorkspaceTTLSeconds = 1 },
		"workspace fixed command":          func(c *Config) { c.Profiles[0].WorkspaceTTLSeconds = 86400; c.Profiles[0].FixedCommand = "/bin/test" },
		"zero cpu":                         func(c *Config) { c.Profiles[0].CPUMillicores = 0 },
		"zero pids":                        func(c *Config) { c.Profiles[0].PIDs = 0 },
		"zero disk":                        func(c *Config) { c.Profiles[0].DiskBytes = 0 },
		"zero memory":                      func(c *Config) { c.Profiles[0].MemoryBytes = 0 },
		"zero timeout":                     func(c *Config) { c.Profiles[0].MaxExecutionSeconds = 0 },
		"excess timeout":                   func(c *Config) { c.Profiles[0].MaxExecutionSeconds = 3601 },
		"excess output":                    func(c *Config) { c.Profiles[0].MaxOutputBytes = 65537 },
		"duplicate profile":                func(c *Config) { c.Profiles = append(c.Profiles, c.Profiles[0]) },
		"unknown profile":                  func(c *Config) { c.Capabilities[0].ProfileID = "missing-v1" },
		"duplicate capability":             func(c *Config) { c.Capabilities = append(c.Capabilities, c.Capabilities[0]) },
		"unknown grant":                    func(c *Config) { c.Principals[0].Grants[0].Capability = "not-known" },
		"duplicate principal":              func(c *Config) { c.Principals = append(c.Principals, c.Principals[0]) },
		"duplicate fingerprint":            func(c *Config) { c.Principals[1].CertificateSHA256 = c.Principals[0].CertificateSHA256 },
		"invalid fingerprint":              func(c *Config) { c.Principals[0].CertificateSHA256 = []string{"abc"} },
		"no fingerprint":                   func(c *Config) { c.Principals[0].CertificateSHA256 = nil },
		"duplicate grant":                  func(c *Config) { c.Principals[0].Grants = append(c.Principals[0].Grants, c.Principals[0].Grants[0]) },
		"duplicate action":                 func(c *Config) { c.Principals[0].Grants[0].Actions = []Action{Inspect, Inspect} },
		"unknown action":                   func(c *Config) { c.Principals[0].Grants[0].Actions = []Action{"admin"} },
		"empty actions":                    func(c *Config) { c.Principals[0].Grants[0].Actions = nil },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := fixture()
			mutate(&cfg)
			if _, err := New(cfg); err == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
}

func TestAggregateCapacityPolicy(t *testing.T) {
	cfg := fixture()
	p, e := New(cfg)
	if e != nil || p.Capacity() != DefaultCapacity() {
		t.Fatal(p, e)
	}
	for _, c := range []Capacity{{}, {MaxActive: 9, CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 128}, {MaxActive: 1, CPUMillicores: 1000, MemoryBytes: 1, DiskBytes: 1 << 30, PIDs: 128}, {MaxActive: 1, CPUMillicores: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, PIDs: 127}} {
		cfg.Capacity = &c
		if _, e := New(cfg); e == nil {
			t.Fatal("accepted invalid capacity", c)
		}
	}
	c := Capacity{MaxActive: 2, CPUMillicores: 2000, MemoryBytes: 2 << 30, DiskBytes: 2 << 30, PIDs: 256}
	cfg.Capacity = &c
	p, e = New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	c.MemoryBytes = 1
	if p.Capacity().MemoryBytes != 2<<30 {
		t.Fatal("mutated compiled capacity")
	}
}
