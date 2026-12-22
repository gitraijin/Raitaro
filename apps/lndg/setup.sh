#!/bin/sh
# LNDg app setup, run as root by "raitaro app install lndg". Needs the lnd
# wallet: LNDg holds a copy of the admin macaroon.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install lndg" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }
network=$(jq -r .network /var/lib/raitaro/node.json 2>/dev/null || echo mainnet)
mac=/data/lnd/data/chain/bitcoin/$network/admin.macaroon
[ -f "$mac" ] || { echo "lndg needs the lnd wallet first: raitaro wallet" >&2; exit 1; }

install -d -m 0700 -o root -g root $DATA/lndg $DATA/lndg/data $DATA/lndg/lnd $APPCONF/lndg
install -m 0600 -o root -g root /data/lnd/tls.cert $DATA/lndg/lnd/tls.cert
install -m 0600 -o root -g root "$mac" $DATA/lndg/lnd/admin.macaroon

(umask 077; printf 'LNDG_IMAGE=%s\nLNDG_NETWORK=%s\nLNDG_PASSWORD=%s\n' \
  "$LNDG_IMAGE" "$network" "$(app_secret lndg-password)" > $APPCONF/lndg/.env)

echo "lndg installed. Start it with: raitaro app start lndg"
