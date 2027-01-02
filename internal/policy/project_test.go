package policy

import (
	"strings"
	"testing"
)

func TestDeriveProjectProfiles(t *testing.T) {
	image := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	w := Profile{ID: "workspace-v1", Runtime: "docker", ImageDigest: image("a"), CPUMillicores: 1000, MemoryBytes: 1<<30, DiskBytes: 1<<30, PIDs: 128, MaxExecutionSeconds: 60, MaxOutputBytes: 4096, WorkspaceTTLSeconds: 600}
	v := w
	v.ID = "validator-v1"
	v.WorkspaceTTLSeconds = 0
	v.FixedCommand = "/holodeck-go-validate"
	id := strings.Repeat("b", 64)
	gotW, gotV, err := DeriveProjectProfiles(id, w, v, image("c"), image("d"))
	if err != nil {
		t.Fatal(err)
	}
	if gotW.ID == gotV.ID || gotW.ID == w.ID || gotV.ID == v.ID {
		t.Fatal("profile identities overlap")
	}
	wantW, wantV := w, v
	wantW.ID, wantV.ID = gotW.ID, gotV.ID
	wantW.ImageDigest, wantV.ImageDigest = image("c"), image("d")
	if gotW != wantW || gotV != wantV {
		t.Fatal("template restrictions changed")
	}
	againW, againV, err := DeriveProjectProfiles(id, w, v, image("c"), image("d"))
	if err != nil || againW != gotW || againV != gotV {
		t.Fatal("unstable derivation")
	}
	otherW, _, err := DeriveProjectProfiles(id, w, v, image("e"), image("d"))
	if err != nil || otherW.ID == gotW.ID {
		t.Fatal("image change did not change identity")
	}
	changed := w
	changed.PIDs++
	changedW, changedV, err := DeriveProjectProfiles(id, changed, v, image("c"), image("d"))
	if err != nil || changedW.ID == gotW.ID || changedV.ID == gotV.ID {
		t.Fatal("template change did not version both profiles")
	}
	for _, tc := range []struct {
		name, id, wi, vi string
		w, v            Profile
	}{
		{"invalid manifest", "bad", image("c"), image("d"), w, v},
		{"zero manifest", strings.Repeat("0", 64), image("c"), image("d"), w, v},
		{"same image", id, image("c"), image("c"), w, v},
		{"invalid image", id, "latest", image("d"), w, v},
		{"zero image", id, image("0"), image("d"), w, v},
		{"swapped templates", id, image("c"), image("d"), v, w},
		{"no fixed command", id, image("c"), image("d"), w, func() Profile { p := v; p.FixedCommand = ""; return p }()},
		{"runtime mismatch", id, image("c"), image("d"), w, func() Profile { p := v; p.Runtime = "other"; return p }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, err := DeriveProjectProfiles(tc.id, tc.w, tc.v, tc.wi, tc.vi)
			if err == nil || a != (Profile{}) || b != (Profile{}) {
				t.Fatal("invalid derivation accepted")
			}
		})
	}
}
