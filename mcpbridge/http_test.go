package mcpbridge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPrivateHTTP(t *testing.T) {
	makeKey := func() *ecdsa.PrivateKey {
		t.Helper()
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		return k
	}
	rootKey := makeKey()
	now := time.Now()
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, e := x509.CreateCertificate(rand.Reader, root, root, &rootKey.PublicKey, rootKey)
	if e != nil {
		t.Fatal(e)
	}
	ca, e := x509.ParseCertificate(der)
	if e != nil {
		t.Fatal(e)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	issue := func(serial int64) tls.Certificate {
		k := makeKey()
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "test client"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
		der, e := x509.CreateCertificate(rand.Reader, cert, ca, &k.PublicKey, rootKey)
		if e != nil {
			t.Fatal(e)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
	}
	approved, other := issue(2), issue(3)
	sum := sha256.Sum256(approved.Certificate[0])
	server := NewServer(new(fakeAuthority))
	h, e := HTTPHandler(server, hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}
	if _, e := HTTPHandler(server, ""); e == nil {
		t.Fatal("accepted missing pin")
	}
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	ts.StartTLS()
	defer ts.Close()
	httpClient := func(certs ...tls.Certificate) *http.Client {
		tr := ts.Client().Transport.(*http.Transport).Clone()
		tr.TLSClientConfig.Certificates = certs
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr, Timeout: 5 * time.Second}
	}
	valid := httpClient(approved)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cs, e := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", HTTPClient: valid, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer cs.Close()
	res, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "holodeck_capabilities", Arguments: map[string]any{}})
	if e != nil || res.IsError {
		t.Fatalf("MCP http: %v %v", res, e)
	}
	request := func(c *http.Client, method, path, origin string, size int, want int) {
		t.Helper()
		r, e := http.NewRequestWithContext(ctx, method, ts.URL+path, strings.NewReader(strings.Repeat("x", size)))
		if e != nil {
			t.Fatal(e)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		response, e := c.Do(r)
		if want == 0 {
			if e == nil {
				response.Body.Close()
				t.Fatal("missing certificate accepted")
			}
			return
		}
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("%s %s: %d want %d", method, path, response.StatusCode, want)
		}
	}
	request(httpClient(other), "POST", "/mcp", "", 0, 403)
	request(httpClient(), "POST", "/mcp", "", 0, 0)
	request(valid, "POST", "/mcp", "https://untrusted.example", 0, 403)
	request(valid, "GET", "/mcp", "", 0, 405)
	request(valid, "POST", "/elsewhere", "", 0, 404)
	request(valid, "POST", "/mcp", "", MaxMessage+1, 413)
}
