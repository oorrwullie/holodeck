#!/bin/sh
# Run only on Reg, after verified release and dedicated principal approval.
set -eu
cd "$(dirname "$0")"
test "$(id -u)" = 0
test "$(hostname -s | tr '[:upper:]' '[:lower:]')" = reg
test "$#" = 5
# Args: verified staged binary, expected binary SHA256, dedicated client crt/key, upstream server CA.
binary=$1
expected=$2
shift 2
for p in "$binary" "$@"; do case "$p" in /*) ;; *) exit 2;; esac; test -f "$p"; done
test "$(sha256sum "$binary" | awk '{print $1}')" = "$expected"
name=holodeck-site-relay
dir=/etc/holodeck-site-relay
test ! -e "$dir"
test ! -e /usr/local/bin/holodeck-site-relay
test ! -e /etc/systemd/system/holodeck-site-relay.service
! getent passwd "$name" >/dev/null
test -z "$(ss -H -ltn 'sport = :9445')"
# Validate matching client certificate/key without exporting the private key.
openssl x509 -in "$1" -noout -checkend 0
openssl pkey -in "$2" -check -noout
test "$(openssl x509 -in "$1" -pubkey -noout | openssl sha256)" = "$(openssl pkey -in "$2" -pubout | openssl sha256)"
useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$name"
install -d -o root -g "$name" -m 0750 "$dir"
install -m 0640 -o root -g "$name" "$1" "$dir/client.crt"
install -m 0600 -o "$name" -g "$name" "$2" "$dir/client.key"
install -m 0640 -o root -g "$name" "$3" "$dir/upstream-ca.crt"
umask 077
openssl req -new -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 90 \
 -subj '/CN=Holodeck temporary loopback relay' -addext 'subjectAltName=IP:127.0.0.1' \
 -addext 'basicConstraints=critical,CA:FALSE' -addext 'keyUsage=critical,digitalSignature' \
 -addext 'extendedKeyUsage=serverAuth' -keyout "$dir/relay.key" -out "$dir/relay.crt"
openssl verify -CAfile "$dir/relay.crt" -purpose sslserver -verify_ip 127.0.0.1 "$dir/relay.crt"
openssl rand -hex 32 > "$dir/signing.key"
chown "$name:$name" "$dir/relay.key" "$dir/signing.key"
chmod 0600 "$dir/relay.key" "$dir/signing.key"
chgrp "$name" "$dir/relay.crt"
chmod 0640 "$dir/relay.crt"
install -m 0755 "$binary" /usr/local/bin/holodeck-site-relay
install -m 0644 holodeck-site-relay.service /etc/systemd/system/
systemd-analyze verify /etc/systemd/system/holodeck-site-relay.service
systemctl daemon-reload
# This explicitly authorized test service is separate from the rootless daemon.
systemctl enable --now holodeck-site-relay.service
for i in 1 2 3 4 5; do
 code=$(curl --cacert "$dir/relay.crt" --max-time 3 -s -o /dev/null -w '%{http_code}' \
   -H 'Content-Type: application/json' --data '{}' https://127.0.0.1:9445/v1/tools/call || true)
 if [ "$code" = 403 ]; then
  echo "Relay TLS verified; unsigned request rejected."
  sha256sum "$dir/relay.crt"
  echo "Transfer only relay.crt to Gary through a trusted administrative channel."
  exit 0
 fi
 sleep 2
done
systemctl disable --now holodeck-site-relay.service
echo "Relay failed acceptance; inspect service before retry." >&2
exit 1
