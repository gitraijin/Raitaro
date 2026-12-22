#!/bin/sh
# BTCPay app setup, run as root by "raitaro app install btcpay".
# The network the node runs on decides the BTCPay/NBXplorer network, the
# database names and the lnd chain directory they mount. The image root is
# read-only, so the app's data lives under /data/apps/btcpay and its
# root-owned configuration under /data/raitaro/apps/btcpay.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install btcpay" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }

network=$(jq -r .network /var/lib/raitaro/node.json 2>/dev/null || echo mainnet)
pg=$(app_secret postgres)
rpc=$(app_secret bitcoin-rpc)

install -d $DATA/btcpay
install -d $DATA/btcpay/nbxplorer $DATA/btcpay/btcpay $DATA/btcpay/plugins $DATA/btcpay/log
install -d -m 0700 -o root -g root $APPCONF/btcpay

# The node's own Postgres, unless there is data in the one that BTCPay brought
# along in earlier versions. In a cluster where BTCPay moves with the active
# machine, what an old installation left here does not count: it stays, unused.
own=$DATA/btcpay/postgres
if [ -n "$(ls -A $own 2>/dev/null)" ] && [ ! -e $own.unused ] && [ "${RAITARO_PLACE:-}" = follow ]; then
  echo "BTCPay follows the active machine" > $own.unused
fi
database="COMPOSE_FILE=compose.yml:compose.shared.yml
DB_PORT=5433
DB_POOL=30"
if [ -n "$(ls -A $own 2>/dev/null)" ] && [ ! -e $own.unused ]; then
  database="COMPOSE_FILE=compose.yml"
fi

(umask 077; cat > $APPCONF/btcpay/.env <<EOF
BTCPAY_IMAGE=$BTCPAY_IMAGE
NBXPLORER_IMAGE=$NBXPLORER_IMAGE
POSTGRES_IMAGE=$POSTGRES_IMAGE
RAITARO_NETWORK=$network
POSTGRES_PASSWORD=$pg
BITCOIN_RPC_PASSWORD=$rpc
$database
EOF
)

# BTCPay mounts the lnd macaroons; without the wallet it waits for it.
if [ ! -f /data/lnd/data/chain/bitcoin/$network/admin.macaroon ]; then
  echo "note: btcpay needs the lnd wallet first (raitaro wallet); it waits for it"
fi

echo "btcpay installed. Start it with: raitaro app start btcpay"