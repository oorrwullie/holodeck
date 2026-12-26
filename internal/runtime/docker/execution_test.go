package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
)

func frame(stream byte, s string) []byte {
	b := make([]byte, 8+len(s))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(s)))
	copy(b[8:], s)
	return b
}
func TestExecProtocol(t *testing.T) {
	for _, mode := range []string{"valid", "binding mismatch", "truncated transport"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture()
			f.execMismatch = mode == "binding mismatch"
			f.execMalformed = mode == "truncated transport"
			ctx := context.Background()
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
			obs, e = b.Start(ctx, i, obs)
			if e != nil {
				t.Fatal(e)
			}
			res, e := b.Execute(ctx, i, obs, []string{"echo", "literal ; argument"}, nil)
			f.mu.Lock()
			defer f.mu.Unlock()
			if mode == "valid" {
				if e != nil || res.ExitCode != 7 || string(res.Stdout) != "hello" || string(res.Stderr) != "world" {
					t.Fatalf("%+v %v", res, e)
				}
				c := f.execBody
				if c.Privileged || c.AttachStdin || c.Tty || !c.AttachStdout || !c.AttachStderr || c.User != "10001:10001" || c.WorkingDir != "/workspace" || len(c.Cmd) != 2 || c.Cmd[1] != "literal ; argument" {
					t.Fatalf("%+v", c)
				}
			} else {
				if e == nil {
					t.Fatal("invalid response accepted")
				}
				if mode == "binding mismatch" && f.execStarted {
					t.Fatal("mismatched exec started")
				}
			}
		})
	}
}
func TestFramesBoundedAndMalformed(t *testing.T) {
	b := append(frame(2, "first"), frame(1, strings.Repeat("x", 100000))...)
	r, e := readFrames(bytes.NewReader(b), 8)
	if e != nil || !r.Truncated || string(r.Stderr) != "first" || string(r.Stdout) != "xxx" {
		t.Fatalf("%+v %v", r, e)
	}
	for _, bad := range [][]byte{{1, 0, 0}, frame(3, "error"), {1, 0, 0, 0, 255, 255, 255, 255, 1}} {
		if _, e := readFrames(bytes.NewReader(bad), 8); e == nil {
			t.Fatal("malformed accepted")
		}
	}
}
