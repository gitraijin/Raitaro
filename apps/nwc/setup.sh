#!/bin/sh
# Raitaro NWC app setup, run as root by "raitaro app install nwc".
# Needs the Lightning wallet: the relay's macaroon is baked from lnd's admin
# macaroon; with Core Lightning it is a rune. The image root is read-only, so the app's data lives under
# /data/apps/nwc and its root-owned configuration under /data/raitaro/apps/nwc.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install nwc" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }

# The name the relay serves (wss) and that goes into the links.
port=7447
old=$(jq -r .relay_url $DATA/nwc/config.json 2>/dev/null | sed 's#^wss*://##; s#[:/].*##') || true
host=$(app_name nwc "$old" nwc.raijinhub.com $DATA/nwc/tls)
network=$(jq -r .network /var/lib/raitaro/node.json 2>/dev/null || echo mainnet)
cln=$(cln_home)
admin=/data/lnd/data/chain/bitcoin/$network/admin.macaroon
[ -n "$cln" ] || [ -f "$admin" ] || { echo "nwc needs the Lightning wallet first: raitaro wallet" >&2; exit 1; }

app_user nwc $DATA/nwc
install -d -m 0755 $DATA/nwc
install -d -m 0700 -o nwc -g nwc $DATA/nwc/state
install -d -m 0750 -o root -g nwc $DATA/nwc/lnd $DATA/nwc/tls
install -d -m 0700 -o root -g root $APPCONF/nwc

# Own macaroon: pay and make invoices, read channel balance and node info.
# No on-chain funds, no channel opening/closing, no other macaroons.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# A standby of a cluster has no lnd to bake it; it gets the copy of the active
# machine, or runs this again when it takes over before that.
if [ -n "$cln" ]; then
  # The methods of src/cln.go: pay and make invoices, see balance and node info.
  methods='[["method=getinfo","method=decode","method=listpeerchannels","method=xpay","method=listpays","method=invoice","method=listinvoices"]]'
  cln_rune $DATA/nwc/lnd nwc "$methods" nwc
elif [ ! -s $DATA/nwc/lnd/nwc.macaroon ] && [ -z "${RAITARO_STANDBY:-}" ]; then
  lncli --lnddir=/data/lnd --macaroonpath="$admin" bakemacaroon \
    offchain:read offchain:write invoices:read invoices:write info:read --save_to "$work/nwc.macaroon"
  install -m 0640 -o root -g nwc "$work/nwc.macaroon" $DATA/nwc/lnd/nwc.macaroon
fi
[ -n "$cln" ] || install -m 0640 -o root -g nwc /data/lnd/tls.cert $DATA/nwc/lnd/tls.cert

# The service does not start without a certificate, so it makes one until a real
# one is pushed (install-cert). Wallets on phones refuse this one.
app_cert $DATA/nwc/tls "$host" nwc || true

node='"lnd_rest": "https://127.0.0.1:8080",
  "lnd_cert": "/lnd/tls.cert",
  "lnd_macaroon": "/lnd/nwc.macaroon"'
[ -z "$cln" ] || node='"cln_rest": "https://127.0.0.1:3010",
  "cln_cert": "/lnd/ca.pem",
  "cln_rune": "/lnd/nwc.rune"'
if [ ! -s $DATA/nwc/config.json ]; then
  cat > "$work/config.json" <<EOF
{
  "listen": ":$port",
  "relay_url": "wss://$host:$port",
  "tls_cert": "/tls/fullchain.pem",
  "tls_key": "/tls/privkey.pem",
  $node,
  "state_dir": "/data",
  "fee_limit_ppm": 10000,
  "fee_limit_min_sat": 10,
  "pay_timeout_seconds": 60
}
EOF
  install -m 0640 -o root -g nwc "$work/config.json" $DATA/nwc/config.json
elif [ "$old" != "$host" ]; then
  jq --arg url "wss://$host:$port" '.relay_url = $url' $DATA/nwc/config.json > "$work/config.json"
  install -m 0640 -o root -g nwc "$work/config.json" $DATA/nwc/config.json
fi

# Image from the source in the image; the read-only context is fine, docker
# builds from it. The tag follows the source: a changed source changes it.
image=raitaro/nwc:$(cd $APPS/nwc/src && cat go.mod go.sum *.go | sha256sum | cut -c1-12)
app_build 600 -t "$image" --build-arg GO_IMAGE="$NWC_GO_IMAGE" $APPS/nwc

(umask 077; printf 'NWC_IMAGE=%s\nNWC_UID=%s\nNWC_GID=%s\nNWC_HOST=%s\n' \
  "$image" "$(id -u nwc)" "$(id -g nwc)" "$host" > $APPCONF/nwc/.env)

echo "nwc installed. Start it with: raitaro app start nwc"
echo "new connection: sudo raitaro nwc new <app name> --budget <sats>"
if app_cert_own $DATA/nwc/tls; then
  echo "it uses a certificate of its own, which phones refuse: push a real one for $host with install-cert"
fi