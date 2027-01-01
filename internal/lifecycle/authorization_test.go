package lifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oorrwullie/holodeck/internal/policy"
)

func TestAuthorizationLifecycle(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "ledger")
	l, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if l != nil {
			l.Close()
		}
	}()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	request := func(key, detail string) Authorization {
		t.Helper()
		r, e := l.RequestAuthorization("agent", key, SyntheticOperation, detail, now)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	denied := func(e error) {
		t.Helper()
		if !errors.Is(e, policy.ErrDenied) {
			t.Fatalf("wanted denial, got %v", e)
		}
	}
	consume := func(r Authorization, owner, detail, key string, at time.Time) (SyntheticIntent, error) {
		return l.ConsumeAuthorization(owner, r.ID, SyntheticOperation, detail, key, at)
	}
	a := request("request", "vanilla")
	if again := request("request", "vanilla"); again.ID != a.ID {
		t.Fatal("different request")
	}
	if _, e = l.RequestAuthorization("agent", "request", SyntheticOperation, "chocolate", now); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	_, e = consume(a, "agent", "vanilla", "execute", now)
	denied(e)
	// Test-only trusted credential fixture; real HTTP authentication is tested separately.
	if e = l.EnrollOperator([]byte("test-credential")); e != nil {
		t.Fatal(e)
	}
	denied(l.EnrollOperator([]byte("replacement")))
	denied(l.DecideAuthorization(a.ID, "approved", []byte("wrong"), []byte("updated"), now))
	approve := func(r Authorization, decision string, at time.Time) error {
		b, e := l.OperatorCredential()
		if e != nil {
			return e
		}
		return l.DecideAuthorization(r.ID, decision, b, b, at)
	}
	if e = approve(a, "approved", now); e != nil {
		t.Fatal(e)
	}
	denied(approve(a, "approved", now))
	_, e = consume(a, "different", "vanilla", "execute", now)
	denied(e)
	_, e = consume(a, "agent", "chocolate", "execute", now)
	denied(e)
	// The durable approved request survives process restart.
	if e = l.Close(); e != nil {
		t.Fatal(e)
	}
	l, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	const attempts = 32
	var wg sync.WaitGroup
	results := make(chan SyntheticIntent, attempts)
	failures := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := consume(a, "agent", "vanilla", "execute", now)
			if e != nil {
				failures <- e
				return
			}
			results <- r
		}()
	}
	wg.Wait()
	close(results)
	close(failures)
	for e := range failures {
		t.Fatal(e)
	}
	var intent SyntheticIntent
	for r := range results {
		if intent.ID != "" && r.ID != intent.ID {
			t.Fatal("duplicate intent")
		}
		intent = r
	}
	if intent.ID == "" {
		t.Fatal("missing durable intent")
	}
	_, e = consume(a, "agent", "vanilla", "fresh-key", now)
	denied(e)
	b := request("request2", "vanilla")
	if e = approve(b, "approved", now); e != nil {
		t.Fatal(e)
	}
	if _, e = consume(b, "agent", "vanilla", "execute", now); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	_, e = consume(b, "agent", "vanilla", "new-execution", now.Add(AuthorizationTTL))
	denied(e)
	c := request("denied", "plain")
	if e = approve(c, "denied", now); e != nil {
		t.Fatal(e)
	}
	_, e = consume(c, "agent", "plain", "deny-execute", now)
	denied(e)
	denied(approve(c, "approved", now))
	d := request("expired", "plain")
	denied(approve(d, "approved", now.Add(AuthorizationTTL)))
	if e = l.Close(); e != nil {
		t.Fatal(e)
	}
	l, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	recovered, e := consume(a, "agent", "vanilla", "execute", now.Add(2*AuthorizationTTL))
	if e != nil || recovered.ID != intent.ID {
		t.Fatalf("retry lost: %+v %v", recovered, e)
	}
}
