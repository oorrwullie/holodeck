package operatorauth

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
)

//go:embed page.html
var page string

//go:embed page.js
var script string
var pageTemplate = template.Must(template.New("operator").Parse(page))

type beginInput struct{ Request, Decision, Secret string }
type finishInput struct {
	Session    string
	Credential json.RawMessage
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}
func reject(w http.ResponseWriter) { http.Error(w, "Authorization rejected.", http.StatusForbidden) }
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	if r.TLS == nil {
		reject(w)
		return
	}
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	default:
		http.Error(w, "Busy", 503)
		return
	}
	if r.Method == http.MethodGet {
		switch {
		case r.URL.Path == "/operator.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			io.WriteString(w, script)
		case r.URL.Path == "/enroll":
			b, e := s.ledger.OperatorCredential()
			if e != nil || len(b) != 0 {
				reject(w)
				return
			}
			render(w, true, lifecycle.Authorization{})
		case strings.HasPrefix(r.URL.Path, "/approve/"):
			id := strings.TrimPrefix(r.URL.Path, "/approve/")
			a, e := s.ledger.Authorization(id)
			if e != nil || a.State != "pending" || !s.now().Before(a.ExpiresAt) {
				reject(w)
				return
			}
			render(w, false, a)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.Method != http.MethodPost || r.Header.Get("Origin") != s.origin {
		reject(w)
		return
	}
	// Serializes ceremony consumption and credential updates; no network I/O
	// beyond the bounded already-received body, no lock held across browser interaction.
	s.mutex.Lock()
	defer s.mutex.Unlock()
	switch r.URL.Path {
	case "/begin":
		s.begin(w, r)
	case "/finish":
		s.finish(w, r)
	default:
		http.NotFound(w, r)
	}
}
func render(w http.ResponseWriter, enroll bool, r lifecycle.Authorization) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = pageTemplate.Execute(w, struct {
		Enroll  bool
		Request lifecycle.Authorization
	}{enroll, r})
}
func (s *Service) begin(w http.ResponseWriter, r *http.Request) {
	var in beginInput
	if !decode(w, r, &in) {
		reject(w)
		return
	}
	var c ceremony
	var data *webauthn.SessionData
	var options any
	var e error
	if in.Decision == "enroll" {
		b, err := s.ledger.OperatorCredential()
		if err != nil || len(b) != 0 || in.Request != "" || !s.bootstrap(in.Secret) {
			reject(w)
			return
		}
		c.user.ID = make([]byte, 32)
		rand.Read(c.user.ID)
		options, data, e = s.auth.BeginRegistration(c.user)
	} else {
		if in.Secret != "" || (in.Decision != "approved" && in.Decision != "denied") {
			reject(w)
			return
		}
		a, err := s.ledger.Authorization(in.Request)
		if err != nil || a.State != "pending" || !s.now().Before(a.ExpiresAt) {
			reject(w)
			return
		}
		c.user, c.previous, e = s.load()
		if e != nil {
			reject(w)
			return
		}
		c.request = in.Request
		options, data, e = s.auth.BeginLogin(c.user, webauthn.WithUserVerification(protocol.VerificationRequired))
	}
	if e != nil || data == nil {
		reject(w)
		return
	}
	c.data = *data
	c.decision = in.Decision
	id, e := s.add(c)
	if e != nil {
		http.Error(w, "Busy", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Session string `json:"session"`
		Options any    `json:"options"`
	}{id, options})
}
func (s *Service) finish(w http.ResponseWriter, r *http.Request) {
	var in finishInput
	if !decode(w, r, &in) {
		reject(w)
		return
	}
	c, e := s.take(in.Session)
	if e != nil {
		reject(w)
		return
	}
	req := r.Clone(r.Context())
	req.Body = io.NopCloser(bytes.NewReader(in.Credential))
	var cred *webauthn.Credential
	if c.decision == "enroll" {
		cred, e = s.auth.FinishRegistration(c.user, c.data, req)
	} else {
		cred, e = s.auth.FinishLogin(c.user, c.data, req)
	}
	if e != nil || cred == nil || !cred.Flags.UserVerified || !cred.Flags.UserPresent || cred.Authenticator.CloneWarning {
		reject(w)
		return
	}
	c.user.Credential = cred
	b, e := json.Marshal(c.user)
	if e != nil {
		reject(w)
		return
	}
	if c.decision == "enroll" {
		e = s.ledger.EnrollOperator(b)
	} else {
		e = s.ledger.DecideAuthorization(c.request, c.decision, c.previous, b, s.now())
	}
	if e != nil {
		reject(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "recorded"})
}

// HTTPServer is a dedicated HTTPS listener; never expose the handler on a
// plaintext listener or trust client-supplied forwarding headers.
func (s *Service) HTTPServer() *http.Server {
	return &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
}
