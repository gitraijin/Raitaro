#!/bin/sh
# BlindBit Oracle app setup, run as root by "raitaro app install blindbit".
# Builds the oracle from the pinned commit (versions.env) unless that image is
# already there, writes the config with the RPC password and the .env. The
# image root is read-only, so the index lives under /data/apps/blindbit and the
# root-owned configuration under /data/raitaro/apps/blindbit.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install blindbit" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }

app_user blindbit $DATA/blindbit
install -d -m 0750 -o blindbit -g blindbit $DATA/blindbit
install -d -m 0700 -o root -g root $APPCONF/blindbit

# The chain the node runs (Core's name for mainnet is "main").
network=$(jq -r .network /var/lib/raitaro/node.json 2>/dev/null || echo mainnet)
case $network in mainnet) chain=main; start=709632 ;; *) chain=$network; start=0 ;; esac

rpc=$(app_secret bitcoin-rpc)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
sed "s|@RPCPASS@|$rpc|; s|^chain = .*|chain = \"$chain\"|; s|^sync_start_height = .*|sync_start_height = $start|" \
  $APPS/blindbit/blindbit.toml.in > "$work/blindbit.toml"
install -m 0640 -o root -g blindbit "$work/blindbit.toml" $APPCONF/blindbit/blindbit.toml

image=raitaro/blindbit-oracle:$(printf %s "$BLINDBIT_COMMIT" | cut -c1-12)
if ! docker image inspect "$image" >/dev/null 2>&1; then
  echo "building BlindBit Oracle at ${BLINDBIT_COMMIT} (a few minutes)"
  app_build 1800 -t "$image" -f $APPS/blindbit/fetch.Dockerfile \
    --build-arg BLINDBIT_COMMIT="$BLINDBIT_COMMIT" \
    --build-arg GO_IMAGE="$BLINDBIT_GO_IMAGE" --build-arg RUN_IMAGE="$BLINDBIT_RUN_IMAGE" $APPS/blindbit
fi

(umask 077; printf 'BLINDBIT_IMAGE=%s\nBLINDBIT_UID=%s\nBLINDBIT_GID=%s\n' \
  "$image" "$(id -u blindbit)" "$(id -g blindbit)" > $APPCONF/blindbit/.env)

echo "blindbit installed. Start it with: raitaro app start blindbit"
