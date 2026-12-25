package mcpbridge

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTPHandler binds the entire bridge to exactly one verified client leaf
// certificate. Its listener must require and verify client certificates.
// Do not terminate TLS at a reverse proxy or trust forwarded identities.
func HTTPHandler(s *mcp.Server, fingerprint string) (http.Handler, error) {
	pin, err := hex.DecodeString(fingerprint)
	if s == nil || err != nil || len(pin) != sha256.Size || fingerprint != strings.ToLower(fingerprint) {
		return nil, errors.New("a lowercase SHA-256 client certificate fingerprint is required")
	}
	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: MaxMessage,
		PropagateRequestCancellation: true,
	})
	gate := make(chan struct{}, MaxInFlight)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		sum := sha256.Sum256(r.TLS.PeerCertificates[0].Raw)
		if subtle.ConstantTimeCompare(sum[:], pin) != 1 || r.Header.Get("Origin") != "" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength > MaxMessage {
			http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
			return
		}
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		default:
			http.Error(w, "Busy", http.StatusServiceUnavailable)
			return
		}
		sdk.ServeHTTP(w, r)
	}), nil
}
