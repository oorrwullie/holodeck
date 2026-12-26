package docker

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestExecStdinFullDuplex(t *testing.T) {
	for _, mode := range []string{"ok", "reject", "stall"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture()
			f.execInputMode = mode
			b, e := fixtureBackend(t, f)
			if e != nil {
				t.Fatal(e)
			}
			defer b.Close()
			i := intent()
			obs, e := b.Create(context.Background(), i)
			if e != nil {
				t.Fatal(e)
			}
			obs, e = b.Start(context.Background(), i, obs)
			if e != nil {
				t.Fatal(e)
			}
			duration := 3 * time.Second
			if mode == "stall" {
				duration = 50 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), duration)
			defer cancel()
			input := bytes.Repeat([]byte("a\x00b"), 130000)
			result, e := b.Execute(ctx, i, obs, []string{"probe"}, input)
			f.mu.Lock()
			defer f.mu.Unlock()
			if mode == "ok" {
				if e != nil || result.ExitCode != 7 || !result.Truncated || string(result.Stdout) != "before" || !bytes.Equal(f.execInput, input) || !f.execBody.AttachStdin || len(result.Stdout)+len(result.Stderr) != 1024 {
					t.Fatalf("result=%+v error=%v input length=%d", result, e, len(f.execInput))
				}
			} else if e == nil {
				t.Fatal("uncertain transport accepted")
			}
		})
	}
}
