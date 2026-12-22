#!/bin/sh
# Give the installer its ssh identity: the key the VM host handed over and a
# host key of its own, both on /run because the root is read-only.
set -eu
d=/run/raitaro/ssh
install -d -m 0700 -o raitaro -g raitaro "$d"
k="${CREDENTIALS_DIRECTORY:-}/raitaro.ssh_key"
if [ -s "$k" ]; then
	cat "$k" >> "$d/authorized_keys"
	chown raitaro:raitaro "$d/authorized_keys"
	chmod 0600 "$d/authorized_keys"
fi
f="$d/ssh_host_ed25519_key"
[ -s "$f" ] || ssh-keygen -q -t ed25519 -N "" -C raitaro -f "$f"