#!/bin/sh
# ThunderHub app setup, run as root by "raitaro app install thunderhub".
# Needs the lnd wallet: ThunderHub holds a copy of the admin macaroon. The
# image root is read-only, so the app's data lives under /data/apps/thunderhub
# and its root-owned configuration under /data/raitaro/apps/thunderhub.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install thunderhub" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }

# The name for the certificate (raitaro app name thunderhub ...). The network and the account name come from the node setup.
old=$(sed -n 's/^THUNDERHUB_HOST=//p' $APPCONF/thunderhub/.env 2>/dev/null) || true
host=$(app_name thunderhub "$old" thunderhub.raijinhub.com $DATA/thunderhub/tls)
network=$(jq -r .network /var/lib/raitaro/node.json 2>/dev/null || echo mainnet)
name=$(jq -r .name /var/lib/raitaro/node.json 2>/dev/null || echo raitaro)
mac=/data/lnd/data/chain/bitcoin/$network/admin.macaroon
[ -f "$mac" ] || { echo "thunderhub needs the lnd wallet first: raitaro wallet" >&2; exit 1; }

app_user thunderhub $DATA/thunderhub
install -d -m 0755 $DATA/thunderhub
install -d -m 0700 -o thunderhub -g thunderhub $DATA/thunderhub/config
install -d -m 0750 -o root -g thunderhub $DATA/thunderhub/lnd
install -d -m 0700 $DATA/thunderhub/tls $DATA/thunderhub/caddy
install -d -m 0700 -o root -g root $APPCONF/thunderhub
# lnd's folders are lnd-only: give ThunderHub copies (re-run this step if
# lnd's tls.cert changes).
install -m 0640 -o root -g thunderhub /data/lnd/tls.cert $DATA/thunderhub/lnd/tls.cert
install -m 0640 -o root -g thunderhub "$mac" $DATA/thunderhub/lnd/admin.macaroon
# Until a real certificate is pushed (install-cert) it serves one of its own, and
# is opened by the address of the node instead of the name.
open=https://$host
if app_cert $DATA/thunderhub/tls "$host" root; then open="https://{host}:8443"; fi
app_cert $DATA/thunderhub/tls/btcpay "${BTCPAY_ADMIN_HOST:-btcpay.raijinhub.com}" root || true
# Login password: kept in the secrets folder; ThunderHub hashes it in its own
# file on first start.
pass=$(app_secret thunderhub-password)
if [ ! -s $DATA/thunderhub/config/thubConfig.yaml ]; then
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  (umask 077; cat > "$work/thubConfig.yaml" <<EOF
masterPassword: '$pass'
defaultNetwork: $network
backupsEnabled: false
accounts:
  - name: $name
    serverUrl: 127.0.0.1:10009
    macaroonPath: /lnd/admin.macaroon
    certificatePath: /lnd/tls.cert
EOF
)
  install -m 0600 -o thunderhub -g thunderhub "$work/thubConfig.yaml" $DATA/thunderhub/config/thubConfig.yaml
fi

(umask 077; printf 'THUNDERHUB_IMAGE=%s\nCADDY_IMAGE=%s\nTHUNDERHUB_HOST=%s\nTHUNDERHUB_UID=%s\nTHUNDERHUB_GID=%s\nTHUNDERHUB_OPEN=%s\n' \
  "$THUNDERHUB_IMAGE" "$CADDY_IMAGE" "$host" "$(id -u thunderhub)" "$(id -g thunderhub)" "$open" > $APPCONF/thunderhub/.env)

echo "thunderhub installed. Start it with: raitaro app start thunderhub"
if app_cert_own $DATA/thunderhub/tls; then
  echo "it uses a certificate of its own; push a real one with install-cert"
fi
echo "login password: sudo raitaro secret show thunderhub-password"