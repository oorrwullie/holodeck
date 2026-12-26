package mcpbridge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const SitePath = "/v1/tools/call"
const siteWindow = 60 * time.Second
const maxSiteNonces = 4096

// SiteSession uses the same SDK tool schemas and handlers as stdio and private
// mTLS. It does not have a second implementation of any Holodeck operation.
type SiteSession struct {
	client *mcp.ClientSession
	server *mcp.ServerSession
	tools  []*mcp.Tool
}

func NewSiteSession(ctx context.Context, server *mcp.Server) (*SiteSession, error) {
	if server == nil {
		return nil, errors.New("MCP server required")
	}
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "holodeck-site-relay", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		_ = ss.Close()
		return nil, err
	}
	s := &SiteSession{client: cs, server: ss}
	list, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil || list == nil || list.NextCursor != "" || len(list.Tools) == 0 || len(list.Tools) > 64 {
		s.Close()
		return nil, errors.New("could not enumerate bounded MCP tool surface")
	}
	s.tools = list.Tools
	return s, nil
}

func (s *SiteSession) Close() {
	_ = s.client.Close()
	_ = s.server.Close()
}

// SiteTools returns the canonical MCP tool definitions; schema export does not
// contact the upstream authority or require credentials.
func (s *SiteSession) SiteTools() ([]byte, error) {
	return json.MarshalIndent(s.tools, "", "  ")
}

type siteCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type siteGate struct {
	key    []byte
	now    func() time.Time
	mu     sync.Mutex
	nonces map[string]time.Time
}

func lowerHex(s string, n int) bool {
	if len(s) != n*2 || s != strings.ToLower(s) {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}

func signSite(key []byte, stamp, nonce, digest string) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = io.WriteString(h, "holodeck-site-v1\nPOST\n"+SitePath+"\n"+stamp+"\n"+nonce+"\n"+digest)
	return h.Sum(nil)
}

// authenticate reserves a verified nonce before any authority call. Never
// evict still-live nonces to make room. The replay cache is per process;
// request identities remain durable and must not change across retries.
func (g *siteGate) authenticate(stamp, nonce, signature, digest string) bool {
	if !lowerHex(nonce, 16) || !lowerHex(signature, 32) || !lowerHex(digest, 32) {
		return false
	}
	sec, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || strconv.FormatInt(sec, 10) != stamp {
		return false
	}
	now := g.now()
	at := time.Unix(sec, 0)
	if at.Before(now.Add(-siteWindow)) || at.After(now.Add(siteWindow)) {
		return false
	}
	sig, _ := hex.DecodeString(signature)
	if !hmac.Equal(sig, signSite(g.key, stamp, nonce, digest)) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for n, expiry := range g.nonces {
		if expiry.Before(now) {
			delete(g.nonces, n)
		}
	}
	if _, exists := g.nonces[nonce]; exists || len(g.nonces) >= maxSiteNonces {
		return false
	}
	g.nonces[nonce] = at.Add(siteWindow)
	return true
}

func oneHeader(r *http.Request, name string) string {
	if v := r.Header.Values(name); len(v) == 1 {
		return v[0]
	}
	return ""
}

// SiteHandler is deliberately separate from the mTLS MCP endpoint. It accepts
// only signed, timestamped tool calls over TLS, with a dedicated secret and
// fixed upstream principal. No forwarded identity is trusted.
func (s *SiteSession) SiteHandler(key []byte) (http.Handler, error) {
	if len(key) != sha256.Size || hmac.Equal(key, make([]byte, sha256.Size)) {
		return nil, errors.New("independent random 32-byte Site signing key required")
	}
	g := &siteGate{key: append([]byte(nil), key...), now: time.Now, nonces: make(map[string]time.Time)}
	allowed := make(map[string]bool, len(s.tools))
	for _, t := range s.tools {
		allowed[t.Name] = true
	}
	gate := make(chan struct{}, MaxInFlight)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.TLS == nil || r.TLS.Version < tls.VersionTLS13 || r.Header.Get("Origin") != "" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path != SitePath || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		typ, _, err := mime.ParseMediaType(oneHeader(r, "Content-Type"))
		if err != nil || typ != "application/json" || r.Header.Get("Content-Encoding") != "" {
			http.Error(w, "Unsupported content", http.StatusUnsupportedMediaType)
			return
		}
		stamp := oneHeader(r, "X-Holodeck-Timestamp")
		nonce := oneHeader(r, "X-Holodeck-Nonce")
		signature := oneHeader(r, "X-Holodeck-Signature")
		digest := oneHeader(r, "X-Holodeck-Content-SHA256")
		if len(stamp) == 0 || len(stamp) > 20 || !g.authenticate(stamp, nonce, signature, digest) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		default:
			http.Error(w, "Busy", http.StatusServiceUnavailable)
			return
		}
		if r.ContentLength > MaxMessage {
			http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxMessage))
		if err != nil {
			http.Error(w, "Invalid or oversized request", http.StatusRequestEntityTooLarge)
			return
		}
		sum := sha256.Sum256(body)
		if hex.EncodeToString(sum[:]) != digest {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		call, err := strict[siteCall](body)
		if err != nil || !allowed[call.Name] {
			http.Error(w, "Invalid tool call", http.StatusBadRequest)
			return
		}
		// Preserve raw JSON through the SDK, including numeric precision.
		if _, err = strict[map[string]json.RawMessage](call.Arguments); err != nil {
			http.Error(w, "Invalid tool arguments", http.StatusBadRequest)
			return
		}
		if len(call.Arguments) == 0 {
			call.Arguments = json.RawMessage("{}")
		}
		ctx, cancel := context.WithTimeout(r.Context(), CallBudget)
		defer cancel()
		out, err := s.client.CallTool(ctx, &mcp.CallToolParams{Name: call.Name, Arguments: call.Arguments})
		if err != nil || out == nil {
			http.Error(w, "Tool outcome unavailable; preserve original identity", http.StatusBadGateway)
			return
		}
		raw, err := json.Marshal(out)
		if err != nil || len(raw) > MaxMessage {
			http.Error(w, "Tool outcome unavailable; preserve original identity", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}), nil
}
