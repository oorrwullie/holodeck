#!/bin/sh
# Local test of service-scoped trust. No system configuration or service changes.
set -eu
test "$#" = 1
go="$1"
root="$(mktemp -d /tmp/holodeck-trust.XXXXXXXX)"
trap 'rm -rf "$root"' EXIT HUP INT TERM
for label in relay impostor; do
 openssl req -new -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj '/CN=Holodeck temporary loopback relay' -addext 'subjectAltName=IP:127.0.0.1' \
  -addext 'basicConstraints=critical,CA:FALSE' -addext 'keyUsage=critical,digitalSignature' \
  -addext 'extendedKeyUsage=serverAuth' -keyout "$root/$label.key" -out "$root/$label.crt" 2>/dev/null
done
openssl verify -CAfile "$root/relay.crt" -purpose sslserver -verify_ip 127.0.0.1 "$root/relay.crt"
cat /etc/ssl/certs/ca-certificates.crt "$root/relay.crt" > "$root/roots.pem"
cat > "$root/main.go" <<'GO'
package main

import (
 "crypto/tls"
 "crypto/x509"
 "fmt"
 "net/http"
 "net/http/httptest"
 "os"
)

func serve(root,label string) *httptest.Server {
 pair,err:=tls.LoadX509KeyPair(root+"/"+label+".crt",root+"/"+label+".key")
 if err!=nil {panic(err)}
 s:=httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){w.WriteHeader(http.StatusForbidden)}))
 s.TLS=&tls.Config{Certificates:[]tls.Certificate{pair},MinVersion:tls.VersionTLS13}
 s.StartTLS()
 return s
}
func request(url,serverName string,roots *x509.CertPool) bool {
 transport:=&http.Transport{TLSClientConfig:&tls.Config{RootCAs:roots,ServerName:serverName,MinVersion:tls.VersionTLS13}}
 defer transport.CloseIdleConnections()
 r,err:=(&http.Client{Transport:transport}).Get(url)
 if err!=nil {return false}
 defer r.Body.Close()
 return r.StatusCode==403
}
func main(){
 a:=serve(os.Args[1],"relay");defer a.Close()
 b:=serve(os.Args[1],"impostor");defer b.Close()
 if !request(a.URL,"",nil) || request(b.URL,"",nil) || request(a.URL,"incorrect.invalid",nil) || request(a.URL,"",x509.NewCertPool()) {
  panic("scoped certificate acceptance failed")
 }
 fmt.Println("Scoped trust: real TLS accepted exact relay, rejected impostor, wrong name and untrusted root.")
}
GO
SSL_CERT_FILE="$root/roots.pem" GOTOOLCHAIN=local GO111MODULE=off GOFLAGS=-buildvcs=false "$go" run "$root/main.go" "$root"
