#!/bin/sh
# Tailscale app setup, run as root by "raitaro app install tailscale".
# With an auth key in the secrets it joins by itself:
# echo KEY | sudo raitaro secret set tailscale-auth-key
# The image root is read-only, so the app's data lives under
# /data/apps/tailscale and its root-owned configuration under
# /data/raitaro/apps/tailscale.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install tailscale" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }

# The container needs the TUN device; the image loads the module at boot,
# but load it here as well so an install on a running machine works.
[ -e /dev/net/tun ] || modprobe tun

# Without an auth key the user lets the machine in at a link, which the desktop
# (or "raitaro app status tailscale") shows. A machine that is in stays in.
key=$(cat "$SECRETS/tailscale-auth-key" 2>/dev/null || true)
files=compose.yml
[ -n "$key" ] || files=compose.yml:compose.login.yml

install -d -m 0700 -o root -g root $DATA/tailscale
install -d -m 0700 -o root -g root $APPCONF/tailscale

# The hostname on the tailnet is the node's name. Tailscale hostnames are
# DNS labels -- letters, digits and dashes, no spaces -- and a node named
# "Test 1" would make "tailscale up" fail, so sanitize the name.
name=$(jq -r .name /var/lib/raitaro/node.json 2>/dev/null || echo raitaro)
name=$(printf "%s" "$name" | tr -cs "A-Za-z0-9" "-" | sed "s/^-*//; s/-*$//")
[ -n "$name" ] || name=raitaro

(umask 077; printf 'TS_IMAGE=%s\nTS_HOSTNAME=%s\nTS_AUTHKEY=%s\nCOMPOSE_FILE=%s\n' \
  "$TS_IMAGE" "$name" "$key" "$files" > $APPCONF/tailscale/.env)

echo "tailscale installed. Start it with: raitaro app start tailscale"