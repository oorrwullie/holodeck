// Package operatorauth is the isolated browser-only S1 operator authority.
package operatorauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/oorrwullie/holodeck/internal/lifecycle"
	"github.com/oorrwullie/holodeck/internal/policy"
)

type Service struct {
	ledger        *lifecycle.Ledger
	agent, origin string
	digest        [32]byte
	auth          *webauthn.WebAuthn
	mutex         sync.Mutex
	sessions      map[string]ceremony
	now           func() time.Time
	gate          chan struct{}
}
type operator struct {
	ID         []byte
	Credential *webauthn.Credential
}

func (o operator) WebAuthnID() []byte          { return o.ID }
func (o operator) WebAuthnName() string        { return "operator" }
func (o operator) WebAuthnDisplayName() string { return "Holodeck operator" }
func (o operator) WebAuthnCredentials() []webauthn.Credential {
	if o.Credential == nil {
		return nil
	}
	return []webauthn.Credential{*o.Credential}
}

type ceremony struct {
	user              operator
	data              webauthn.SessionData
	request, decision string
	previous          []byte
	expires           time.Time
}

var principalPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func New(l *lifecycle.Ledger, agent, origin, digest string) (*Service, error) {
	u, e := url.Parse(origin)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || origin != "https://"+u.Host || !principalPattern.MatchString(agent) || l == nil {
		return nil, errors.New("invalid operator configuration")
	}
	raw, e := hex.DecodeString(digest)
	if e != nil || len(raw) != 32 {
		return nil, errors.New("operator enrollment SHA-256 required")
	}
	a, e := webauthn.New(&webauthn.Config{RPID: u.Hostname(), RPDisplayName: "Holodeck S1", RPOrigins: []string{origin}, AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired, ResidentKey: protocol.ResidentKeyRequirementRequired}})
	if e != nil {
		return nil, e
	}
	s := &Service{ledger: l, agent: agent, origin: origin, auth: a, sessions: make(map[string]ceremony), now: time.Now, gate: make(chan struct{}, 8)}
	copy(s.digest[:], raw)
	return s, nil
}
func (s *Service) Allowed(owner string) bool { return s != nil && owner == s.agent }
func (s *Service) Ready(owner string) bool {
	if !s.Allowed(owner) {
		return false
	}
	b, e := s.ledger.OperatorCredential()
	return e == nil && len(b) > 0
}
func (s *Service) Request(owner, key, op, detail string) (lifecycle.Authorization, string, error) {
	if !s.Ready(owner) {
		return lifecycle.Authorization{}, "", policy.ErrDenied
	}
	r, e := s.ledger.RequestAuthorization(owner, key, op, detail, s.now())
	if e != nil {
		return r, "", e
	}
	return r, s.origin + "/approve/" + r.ID, nil
}
func (s *Service) Consume(owner, id, op, detail, key string) (lifecycle.SyntheticIntent, error) {
	if !s.Ready(owner) {
		return lifecycle.SyntheticIntent{}, policy.ErrDenied
	}
	return s.ledger.ConsumeAuthorization(owner, id, op, detail, key, s.now())
}
func (s *Service) bootstrap(secret string) bool {
	raw, e := hex.DecodeString(secret)
	if e != nil || len(raw) != 32 {
		return false
	}
	hash := sha256.Sum256(raw)
	return subtle.ConstantTimeCompare(hash[:], s.digest[:]) == 1
}
func (s *Service) add(c ceremony) (string, error) {
	now := s.now()
	for id, v := range s.sessions {
		if !now.Before(v.expires) {
			delete(s.sessions, id)
		}
	}
	if len(s.sessions) >= 32 {
		return "", lifecycle.ErrCapacity
	}
	var b [32]byte
	rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	if _, exists := s.sessions[id]; exists {
		return "", lifecycle.ErrConflict
	}
	c.expires = now.Add(2 * time.Minute)
	s.sessions[id] = c
	return id, nil
}
func (s *Service) take(id string) (ceremony, error) {
	c, ok := s.sessions[id]
	delete(s.sessions, id)
	if !ok || !s.now().Before(c.expires) {
		return ceremony{}, policy.ErrDenied
	}
	return c, nil
}
func (s *Service) load() (operator, []byte, error) {
	var u operator
	b, e := s.ledger.OperatorCredential()
	if e != nil {
		return u, nil, e
	}
	if len(b) == 0 {
		return u, nil, policy.ErrDenied
	}
	if e = json.Unmarshal(b, &u); e != nil || len(u.ID) != 32 || u.Credential == nil || len(u.Credential.ID) == 0 {
		return operator{}, nil, fmt.Errorf("invalid stored operator credential")
	}
	return u, b, nil
}
