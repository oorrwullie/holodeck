package mcpbridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func siteTestKey() []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return key
}
func bodyDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func TestSiteSchemaMatchesCanonicalTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := NewSiteSession(ctx, NewServer(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw, err := s.SiteTools()
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.ReadFile("../integrations/chatgpt-site/tools.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, bytes.TrimSpace(expected)) || len(s.tools) != 19 {
		t.Fatal("Site tool manifest drifted; regenerate from canonical MCP server")
	}
}

func TestSiteSignatureAndReplay(t *testing.T) {
	key := siteTestKey()
	body := []byte(`{"name":"holodeck_capabilities","arguments":{}}`)
	stamp := "1800000000"
	nonce := "0123456789abcdef0123456789abcdef"
	digest := bodyDigest(body)
	sig := hex.EncodeToString(signSite(key, stamp, nonce, digest))
	if sig != "e680608b2914843147010fd07af582cf06aa749d399deb93bbcb94d1e8d77060" {
		t.Fatal("cross-language signature mismatch")
	}
	now := time.Unix(1800000000, 0)
	g := &siteGate{key: key, now: func() time.Time { return now }, nonces: make(map[string]time.Time)}
	if g.authenticate(stamp, nonce, sig, strings.Repeat("a", 64)) {
		t.Fatal("tampered body digest accepted")
	}
	// Concurrent attempts may reserve the signed nonce once only.
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			if g.authenticate(stamp, nonce, sig, digest) {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("accepted %d", accepted.Load())
	}
	now = now.Add(61 * time.Second)
	if g.authenticate(stamp, nonce, sig, digest) {
		t.Fatal("expired signature accepted")
	}
	future := strconv.FormatInt(now.Add(61*time.Second).Unix(), 10)
	if g.authenticate(future, nonce, hex.EncodeToString(signSite(key, future, nonce, digest)), digest) {
		t.Fatal("future signature accepted")
	}
	valid := strconv.FormatInt(now.Unix(), 10)
	if !g.authenticate(valid, nonce, hex.EncodeToString(signSite(key, valid, nonce, digest)), digest) {
		t.Fatal("expired nonce not reaped")
	}
	for n := 0; n < maxSiteNonces; n++ {
		g.nonces[fmt.Sprintf("%032x", n)] = now.Add(time.Minute)
	}
	fresh := strings.Repeat("f", 32)
	if g.authenticate(valid, fresh, hex.EncodeToString(signSite(key, valid, fresh, digest)), digest) {
		t.Fatal("full replay window did not fail closed")
	}
}

func TestSiteSignedHTTPToMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := new(fakeAuthority)
	s, err := NewSiteSession(ctx, NewServer(f))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key := siteTestKey()
	if _, err = s.SiteHandler(make([]byte, 32)); err == nil {
		t.Fatal("placeholder key accepted")
	}
	h, err := s.SiteHandler(key)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	ts.StartTLS()
	defer ts.Close()
	c := ts.Client()
	c.Timeout = 5 * time.Second
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	request := func(path, nonce, body string, mutate func(*http.Request), want int) string {
		t.Helper()
		r, e := http.NewRequestWithContext(ctx, "POST", ts.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Holodeck-Timestamp", stamp)
		r.Header.Set("X-Holodeck-Nonce", nonce)
		digest := bodyDigest([]byte(body))
		r.Header.Set("X-Holodeck-Content-SHA256", digest)
		r.Header.Set("X-Holodeck-Signature", hex.EncodeToString(signSite(key, stamp, nonce, digest)))
		if mutate != nil {
			mutate(r)
		}
		resp, e := c.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("status %d want %d: %s", resp.StatusCode, want, raw)
		}
		return string(raw)
	}
	nonce := func(n int) string { return fmt.Sprintf("%032x", n) }
	capabilities := `{"name":"holodeck_capabilities","arguments":{}}`
	got := request(SitePath, nonce(1), capabilities, nil, 200)
	var result map[string]any
	if json.Unmarshal([]byte(got), &result) != nil || !strings.Contains(got, "go-workspace") {
		t.Fatalf("invalid MCP result: %s", got)
	}
	request(SitePath, nonce(1), capabilities, nil, 403)
	request(SitePath, nonce(2), capabilities, func(r *http.Request) { r.Header.Del("X-Holodeck-Signature") }, 403)
	request(SitePath, nonce(3), capabilities, func(r *http.Request) { r.Header.Set("X-Holodeck-Signature", strings.Repeat("a", 64)) }, 403)
	request(SitePath, nonce(4), capabilities, func(r *http.Request) { r.Header.Add("X-Holodeck-Nonce", nonce(5)) }, 403)
	request(SitePath, nonce(5), capabilities, func(r *http.Request) { r.Header.Set("Origin", "https://untrusted.example") }, 403)
	request(SitePath+"?x=1", nonce(6), capabilities, nil, 404)
	request(SitePath, nonce(7), `{"name":"host_exec","arguments":{}}`, nil, 400)
	request(SitePath, nonce(8), `{"name":"holodeck_run","arguments":{"step_id":"x","step_id":"y"}}`, nil, 400)
	request(SitePath, nonce(9), capabilities, func(r *http.Request) {
		// Same length, different bytes: valid signed header is not enough.
		r.Body = io.NopCloser(strings.NewReader(strings.Replace(capabilities, "capabilities", "capabilitiex", 1)))
	}, 403)
	run := `{"name":"holodeck_run","arguments":{"sandbox_id":"` + sid + `","generation":1,"step_id":"stable","argv":["go","test","./..."]}}`
	got = request(SitePath, nonce(10), run, nil, 200)
	if !strings.Contains(got, oid) || len(f.steps) != 1 || f.steps[0] != "stable" {
		t.Fatalf("operation was not routed to canonical authority: %s", got)
	}
	request(SitePath, nonce(10), run, nil, 403)
	if len(f.steps) != 1 {
		t.Fatal("replay reached the authority")
	}
	poll := `{"name":"holodeck_poll","arguments":{"operation_id":"` + oid + `","include_output":true}}`
	got = request(SitePath, nonce(11), poll, nil, 200)
	if !strings.Contains(got, "OPERATION_STATE_SUCCEEDED") {
		t.Fatal(got)
	}
}
