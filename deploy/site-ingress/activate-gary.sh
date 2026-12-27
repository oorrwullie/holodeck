#!/bin/sh
set -eu
cd "$(dirname "$0")"
test "$(id -u)" = 0
test "$(hostname -s | tr '[:upper:]' '[:lower:]')" = gary
test "$#" = 3
# Arguments: trusted Reg host public key file, independently verified SHA256 fingerprint, and verified relay certificate path.
test "$(ssh-keygen -lf "$1" -E sha256 | awk '{print $2}')" = "$2"
test "$(awk 'NR==1 {print $1}' "$1")" = ssh-ed25519
test "$(wc -l < "$1")" -eq 1
dir=/etc/holodeck-site-tunnel
test -f "$dir/id_ed25519"
test ! -e "$dir/known_hosts"
test ! -e /etc/systemd/system/holodeck-site-tunnel.service
test -z "$(ss -H -ltn 'sport = :9445')"
umask 077
printf '192.168.68.85 %s\n' "$(awk '{print $1, $2}' "$1")" > "$dir/known_hosts"
chgrp holodeck-site-tunnel "$dir/known_hosts"
chmod 0640 "$dir/known_hosts"
install -m 0644 holodeck-site-tunnel.service /etc/systemd/system/
systemd-analyze verify /etc/systemd/system/holodeck-site-tunnel.service
systemctl daemon-reload
systemctl enable --now holodeck-site-tunnel.service
for i in 1 2 3 4 5; do
  code=$(curl --cacert "$3" --max-time 3 -s -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' --data '{}' https://127.0.0.1:9445/v1/tools/call || true)
  if [ "$code" = 403 ]; then echo "Tunnel reached TLS-verified relay; unsigned request rejected"; exit 0; fi
  sleep 2
done
systemctl disable --now holodeck-site-tunnel.service
echo "Tunnel acceptance failed; service stopped. Inspect journal before retry." >&2
exit 1
