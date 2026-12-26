// Command holodeck-mcp provides a single-principal MCP bridge to Holodeck.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oorrwullie/holodeck/client"
	"github.com/oorrwullie/holodeck/mcpbridge"
)

func roots(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid CA certificate")
	}
	return pool, nil
}

func run(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("holodeck-mcp", flag.ContinueOnError)
	address := f.String("address", "127.0.0.1:9443", "upstream Holodeck host:port")
	name := f.String("server-name", "", "upstream TLS server name")
	cert := f.String("cert", "", "upstream client certificate PEM")
	key := f.String("key", "", "upstream client key PEM")
	ca := f.String("ca", "", "upstream server CA PEM")
	listen := f.String("http-listen", "", "private HTTPS host:port (empty selects stdio)")
	serverCert := f.String("http-cert", "", "HTTPS server certificate PEM")
	serverKey := f.String("http-key", "", "HTTPS server key PEM")
	clientCA := f.String("http-client-ca", "", "HTTPS client CA PEM")
	siteListen := f.String("site-listen", "", "explicit HTTPS Site relay host:port")
	siteCert := f.String("site-cert", "", "Site relay server certificate PEM")
	siteKey := f.String("site-key", "", "Site relay TLS private key PEM")
	signingKey := f.String("site-signing-key", "", "private file containing 64 lowercase hexadecimal characters")
	printTools := f.Bool("print-site-tools", false, "export Site tool schema without connecting")
	fingerprint := f.String("http-client-sha256", "", "authorized client leaf certificate SHA-256 (lowercase hex)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *printTools {
		if f.NArg() != 0 || f.NFlag() != 1 {
			return errors.New("schema export must be used alone")
		}
		session, err := mcpbridge.NewSiteSession(ctx, mcpbridge.NewServer(nil))
		if err != nil {
			return err
		}
		defer session.Close()
		raw, err := session.SiteTools()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, string(raw))
		return err
	}
	if *siteListen == "" && (*siteCert != "" || *siteKey != "" || *signingKey != "") {
		return errors.New("Site settings require -site-listen")
	}
	if *siteListen != "" && (*listen != "" || *siteCert == "" || *siteKey == "" || *signingKey == "") {
		return errors.New("Site relay requires independent HTTPS certificate, key and signing key; cannot share mTLS listener")
	}
	if f.NArg() != 0 || *cert == "" || *key == "" || *ca == "" {
		return errors.New("upstream certificate, key and CA required")
	}
	if *listen == "" && (*serverCert != "" || *serverKey != "" || *clientCA != "" || *fingerprint != "") {
		return errors.New("HTTP settings require -http-listen")
	}
	if *listen != "" && (*serverCert == "" || *serverKey == "" || *clientCA == "" || *fingerprint == "") {
		return errors.New("HTTPS requires server certificate, key, client CA and exact client fingerprint")
	}
	pair, err := tls.LoadX509KeyPair(*cert, *key)
	if err != nil {
		return err
	}
	pool, err := roots(*ca)
	if err != nil {
		return err
	}
	c, err := client.Dial(client.TLSConfig{Address: *address, ServerName: *name, Certificate: pair, Roots: pool})
	if err != nil {
		return err
	}
	defer c.Close()
	s := mcpbridge.NewServer(c)
	if *siteListen != "" {
		info, err := os.Lstat(*signingKey)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() < 64 || info.Size() > 65 {
			return errors.New("Site signing key must be a private regular 0600 file")
		}
		raw, err := os.ReadFile(*signingKey)
		if err != nil {
			return errors.New("unable to read Site signing key")
		}
		value := strings.TrimSuffix(string(raw), "\n")
		secret, err := hex.DecodeString(value)
		if err != nil || value != strings.ToLower(value) || len(secret) != 32 {
			return errors.New("invalid Site signing key")
		}
		session, err := mcpbridge.NewSiteSession(ctx, s)
		if err != nil {
			return err
		}
		defer session.Close()
		handler, err := session.SiteHandler(secret)
		if err != nil {
			return err
		}
		return serveHTTPS(ctx, *siteListen, *siteCert, *siteKey, handler, &tls.Config{MinVersion: tls.VersionTLS13})
	}
	if *listen == "" {
		return s.Run(ctx, &mcp.StdioTransport{MaxLineLength: mcpbridge.MaxMessage})
	}
	handler, err := mcpbridge.HTTPHandler(s, *fingerprint)
	if err != nil {
		return err
	}
	incoming, err := roots(*clientCA)
	if err != nil {
		return err
	}
	return serveHTTPS(ctx, *listen, *serverCert, *serverKey, handler, &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: incoming})
}

func serveHTTPS(ctx context.Context, address, cert, key string, handler http.Handler, config *tls.Config) error {
	srv := &http.Server{Addr: address, Handler: handler, TLSConfig: config, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServeTLS(cert, key) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
