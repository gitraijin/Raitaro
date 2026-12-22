#!/bin/sh
# Fulcrum app setup, run as root by "raitaro app install fulcrum".
# Creates the user, the data dir, the config with the RPC password and the
# .env for docker compose. The image root is read-only, so the app's data
# lives under /data/apps/fulcrum and its root-owned configuration under
# /data/raitaro/apps/fulcrum.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install fulcrum" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }

app_user fulcrum $DATA/fulcrum
install -d -m 0750 -o fulcrum -g fulcrum $DATA/fulcrum
# Config dir: root-owned and outside the container's writable /data mount, so
# the app cannot replace its own configuration (see app-common.sh).
install -d -m 0700 -o root -g root $APPCONF/fulcrum

# The RPC password is raitarod's: same secret file, created once.
rpc=$(app_secret bitcoin-rpc)
# Stage like install.sh does: fill the template in a temp file, then install
# it with the mode and the ownership (install needs source and destination).
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
sed "s|@RPCPASS@|$rpc|" $APPS/fulcrum/fulcrum.conf.in > "$work/fulcrum.conf"
install -m 0640 -o root -g fulcrum "$work/fulcrum.conf" $APPCONF/fulcrum/fulcrum.conf

# docker compose reads this with --env-file (the project dir is read-only).
(umask 077; printf 'FULCRUM_IMAGE=%s\nFULCRUM_UID=%s\nFULCRUM_GID=%s\n' \
  "$FULCRUM_IMAGE" "$(id -u fulcrum)" "$(id -g fulcrum)" > $APPCONF/fulcrum/.env)

echo "fulcrum installed. Start it with: raitaro app start fulcrum"