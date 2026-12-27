#!/bin/sh
# Stage a service-local trust bundle only; do NOT restart Routy.
set -eu
test "$(id -u)" = 0
test "$(hostname -s | tr '[:upper:]' '[:lower:]')" = gary
test "$#" = 2
test "$(sha256sum "$1" | awk '{print $1}')" = "$2"
test "$(grep -c '^-----BEGIN CERTIFICATE-----$' "$1")" = 1
test "$(grep -c '^-----END CERTIFICATE-----$' "$1")" = 1
openssl x509 -in "$1" -checkend 86400 -noout
openssl x509 -in "$1" -noout -text | grep -q 'CA:FALSE'
test "$(openssl x509 -in "$1" -noout -ext subjectAltName | tail -n 1 | tr -d '[:space:]')" = 'IPAddress:127.0.0.1'
openssl verify -CAfile "$1" -purpose sslserver -verify_ip 127.0.0.1 "$1"
# Abort if a prior service-specific trust override exists.
! systemctl show routy.service --property=Environment --value | grep -q 'SSL_CERT_FILE='
! systemctl show routy.service --property=EnvironmentFiles --value | grep -q .
dir=/etc/routy-holodeck-temporary
drop=/etc/systemd/system/routy.service.d/90-holodeck-relay-trust.conf
test ! -e "$dir"
test ! -e "$drop"
test -s /etc/ssl/certs/ca-certificates.crt
install -d -m 0755 "$dir" /etc/systemd/system/routy.service.d
install -m 0644 "$1" "$dir/relay.crt"
cat /etc/ssl/certs/ca-certificates.crt "$dir/relay.crt" > "$dir/roots.pem"
chmod 0644 "$dir/roots.pem"
printf '[Service]\nEnvironment=SSL_CERT_FILE=%s/roots.pem\n' "$dir" > "$drop"
echo "Routy-only trust staged; no restart, no global CA install. Review config and trust before authorized service restart."
