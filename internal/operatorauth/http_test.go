package operatorauth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
)

const testOrigin = "https://operator.example.org"

func TestBrowserAuthorization(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	l, e := lifecycle.Open(filepath.Join(dir, "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	secret := bytes.Repeat([]byte{42}, 32)
	digest := sha256.Sum256(secret)
	s, e := New(l, "agent", testOrigin, hex.EncodeToString(digest[:]))
	if e != nil {
		t.Fatal(e)
	}
	clock := time.Now()
	s.now = func() time.Time { return clock }
	call := func(path, origin string, value any, expected int) *httptest.ResponseRecorder {
		t.Helper()
		data, e := json.Marshal(value)
		if e != nil {
			t.Fatal(e)
		}
		r := httptest.NewRequest(http.MethodPost, testOrigin+path, bytes.NewReader(data))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != expected {
			t.Fatalf("%s got %d want %d: %s", path, w.Code, expected, w.Body.String())
		}
		return w
	}
	type start struct {
		Session string
		Options struct {
			PublicKey struct {
				Challenge        string
				UserVerification string
			}
		}
	}
	begin := func(v beginInput) start {
		t.Helper()
		w := call("/begin", testOrigin, v, 200)
		var out start
		if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		if out.Session == "" || out.Options.PublicKey.Challenge == "" {
			t.Fatal("missing ceremony")
		}
		return out
	}
	finish := func(c start, cred any, code int) {
		t.Helper()
		b, e := json.Marshal(cred)
		if e != nil {
			t.Fatal(e)
		}
		call("/finish", testOrigin, finishInput{Session: c.Session, Credential: b}, code)
	}
	if _, _, e = s.Request("agent", "r", lifecycle.SyntheticOperation, "vanilla"); e == nil {
		t.Fatal("request before enrollment")
	}
	call("/begin", testOrigin, beginInput{Decision: "enroll", Secret: "agent-credential"}, 403)
	call("/begin", "https://evil.example.org", beginInput{Decision: "enroll", Secret: hex.EncodeToString(secret)}, 403)
	call("/finish", testOrigin, finishInput{Session: "agent", Credential: json.RawMessage("{}")}, 403)
	// Exercise library verification with a software test authenticator, not a simulated live operator.
	private, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	id := []byte("test-credential-identifier")
	encode := base64.RawURLEncoding.EncodeToString
	key, e := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: private.X.FillBytes(make([]byte, 32)), -3: private.Y.FillBytes(make([]byte, 32))})
	if e != nil {
		t.Fatal(e)
	}
	rp := sha256.Sum256([]byte("operator.example.org"))
	authData := func(flags byte, counter uint32) []byte {
		b := append([]byte{}, rp[:]...)
		b = append(b, flags)
		return binary.BigEndian.AppendUint32(b, counter)
	}
	clientData := func(kind, challenge, origin string) []byte {
		b, e := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": origin, "crossOrigin": false})
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	credential := func(response map[string]any) map[string]any {
		return map[string]any{"id": encode(id), "rawId": encode(id), "type": "public-key", "response": response, "clientExtensionResults": map[string]any{}}
	}
	register := begin(beginInput{Decision: "enroll", Secret: hex.EncodeToString(secret)})
	ad := authData(0x45, 0)
	ad = append(ad, make([]byte, 16)...)
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(id)))
	ad = append(ad, id...)
	ad = append(ad, key...)
	attestation, e := webauthncbor.Marshal(map[string]any{"fmt": "none", "authData": ad, "attStmt": map[string]any{}})
	if e != nil {
		t.Fatal(e)
	}
	reg := credential(map[string]any{"clientDataJSON": encode(clientData("webauthn.create", register.Options.PublicKey.Challenge, testOrigin)), "attestationObject": encode(attestation), "transports": []string{"internal"}})
	finish(register, reg, 200)
	finish(register, reg, 403)
	call("/begin", testOrigin, beginInput{Decision: "enroll", Secret: hex.EncodeToString(secret)}, 403)
	a, link, e := s.Request("agent", "r", lifecycle.SyntheticOperation, "vanilla")
	if e != nil || link != testOrigin+"/approve/"+a.ID {
		t.Fatalf("request: %v", e)
	}
	if _, _, e = s.Request("other", "r", lifecycle.SyntheticOperation, "vanilla"); e == nil {
		t.Fatal("other principal")
	}
	if _, e = s.Consume("agent", a.ID, lifecycle.SyntheticOperation, "vanilla", "x"); e == nil {
		t.Fatal("preapproval consume")
	}
	r := httptest.NewRequest(http.MethodGet, link, nil)
	r.TLS = &tls.ConnectionState{}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(a.ID)) {
		t.Fatal("approval page missing exact request")
	}
	assertion := func(c start, flags byte, count uint32, origin string, signer *ecdsa.PrivateKey) any {
		ad := authData(flags, count)
		cd := clientData("webauthn.get", c.Options.PublicKey.Challenge, origin)
		hash := sha256.Sum256(cd)
		signed := sha256.Sum256(append(append([]byte{}, ad...), hash[:]...))
		sig, e := ecdsa.SignASN1(rand.Reader, signer, signed[:])
		if e != nil {
			t.Fatal(e)
		}
		return credential(map[string]any{"clientDataJSON": encode(cd), "authenticatorData": encode(ad), "signature": encode(sig)})
	}
	input := beginInput{Request: a.ID, Decision: "approved"}
	bad := begin(input)
	// UP without UV is not authorization, even with a valid signature.
	finish(bad, assertion(bad, 1, 1, testOrigin, private), 403)
	bad = begin(input)
	finish(bad, assertion(bad, 5, 1, "https://evil.example.org", private), 403)
	wrong, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	bad = begin(input)
	finish(bad, assertion(bad, 5, 1, testOrigin, wrong), 403)
	good := begin(input)
	if good.Options.PublicKey.UserVerification != "required" {
		t.Fatal("UV not required")
	}
	stale := begin(input)
	goodAssertion := assertion(good, 5, 1, testOrigin, private)
	finish(good, goodAssertion, 200)
	finish(good, goodAssertion, 403)
	finish(stale, assertion(stale, 5, 2, testOrigin, private), 403)
	if _, e = s.Consume("agent", a.ID, lifecycle.SyntheticOperation, "vanilla", "x"); e != nil {
		t.Fatal(e)
	}
	b, _, e := s.Request("agent", "r2", lifecycle.SyntheticOperation, "plain")
	if e != nil {
		t.Fatal(e)
	}
	d := begin(beginInput{Request: b.ID, Decision: "denied"})
	finish(d, assertion(d, 5, 2, testOrigin, private), 200)
	if _, e = s.Consume("agent", b.ID, lifecycle.SyntheticOperation, "plain", "y"); e == nil {
		t.Fatal("denied consumed")
	}
	c, _, e := s.Request("agent", "r3", lifecycle.SyntheticOperation, "plain")
	if e != nil {
		t.Fatal(e)
	}
	expired := begin(beginInput{Request: c.ID, Decision: "approved"})
	clock = clock.Add(2 * time.Minute)
	finish(expired, assertion(expired, 5, 3, testOrigin, private), 403)
}
