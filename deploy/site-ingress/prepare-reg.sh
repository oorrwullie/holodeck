#!/bin/sh
set -eu
cd "$(dirname "$0")"
test "$(id -u)" = 0
test "$(hostname -s | tr '[:upper:]' '[:lower:]')" = reg
test "$#" = 1
key=$1
case "$key" in /*) ;; *) echo "Use absolute public key path" >&2; exit 1;; esac
test "$(wc -l < "$key")" -eq 1
test "$(awk '{print $1}' "$key")" = ssh-ed25519
ssh-keygen -lf "$key"
name=holodeck-site-tunnel
home=/var/lib/$name
conf=/etc/ssh/sshd_config.d/90-holodeck-site-tunnel.conf
! getent passwd "$name" >/dev/null
test ! -e "$home"
test ! -e "$conf"
/usr/sbin/sshd -t
useradd --system --user-group --home-dir "$home" --no-create-home --shell /usr/sbin/nologin "$name"
install -d -o "$name" -g "$name" -m 0700 "$home" "$home/.ssh"
umask 077
printf 'from="192.168.68.66",restrict,port-forwarding,permitopen="127.0.0.1:9445" %s\n' "$(awk '{print $1, $2}' "$key")" > "$home/.ssh/authorized_keys"
chown "$name:$name" "$home/.ssh/authorized_keys"
chmod 0600 "$home/.ssh/authorized_keys"
install -m 0644 sshd-holodeck-site-tunnel.conf "$conf"
if ! /usr/sbin/sshd -t; then rm "$conf"; exit 1; fi
effective=$(/usr/sbin/sshd -T -C user="$name",host=gary,addr=192.168.68.66)
for expected in 'authenticationmethods publickey' 'passwordauthentication no' 'kbdinteractiveauthentication no' 'allowtcpforwarding local' 'allowstreamlocalforwarding no' 'permitopen 127.0.0.1:9445' 'permitlisten none' 'allowagentforwarding no' 'x11forwarding no' 'permittty no' 'permittunnel no' 'maxsessions 0'; do
 if ! printf '%s\n' "$effective" | grep -Fxq "$expected"; then
  rm "$conf"
  echo "Effective SSH policy mismatch: $expected" >&2
  exit 1
 fi
done
echo "SSH policy validated. Keep current admin session open; operator must reload ssh and verify a second admin connection."
ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub -E sha256
cat /etc/ssh/ssh_host_ed25519_key.pub
