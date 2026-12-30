#!/usr/bin/env bash
# The map of the Lightning network for Core Lightning on prune nodes
# (node/internal/node/clnmap.go), to run before a release:
#
#   ./netmap.sh SSH-HOST        writes cache/network-map.gz, build.sh takes it along
#
# SSH-HOST is a machine with a full, synced mainnet bitcoind (rest=1). It is only
# read, through a tunnel, without a password. A Core Lightning without money runs
# here and checks every channel there. The first time takes one to two hours, later
# it goes on from cache/netmap. PROXY=127.0.0.1:9050 reaches the peers over Tor.
set -euo pipefail
cd "$(dirname "$0")"
host=${1:?which machine has the blocks?}
export REST_PORT=${REST_PORT:-18332}
dir=$PWD/cache/netmap; mkdir -p "$dir"; chmod 700 "$dir"
cli() { cache/cln/bin/lightning-cli --lightning-dir="$dir" "$@"; }
[[ -x cache/cln/bin/lightningd ]] || { echo "./fetch.sh first" >&2; exit 1; }

ssh -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=20 -L "127.0.0.1:$REST_PORT:127.0.0.1:8332" "$host" & tunnel=$!
daemon=
finish() { [[ -z $daemon ]] || { cli stop >/dev/null 2>&1 || kill "$daemon"; wait "$daemon"; } 2>/dev/null || true; kill "$tunnel" 2>/dev/null || true; }
trap finish EXIT
for _ in $(seq 20); do curl -sf -o /dev/null "http://127.0.0.1:$REST_PORT/rest/chaininfo.json" && break; sleep 1; done

cat > "$dir/config" <<C
network=bitcoin
alias=netmap
autolisten=false
announce-addr-discovered=false
disable-plugin=bcli
plugin=$PWD/netmap/restbcli.py
disable-plugin=clnrest
disable-plugin=cln-grpc
disable-plugin=wss-proxy
log-file=$dir/log
C
[[ -z ${PROXY:-} ]] || printf 'proxy=%s\nalways-use-proxy=true\n' "$PROXY" >> "$dir/config"
nice -n 10 cache/cln/bin/lightningd --lightning-dir="$dir" >/dev/null & daemon=$!
for _ in $(seq 60); do cli getinfo >/dev/null 2>&1 && break; sleep 1; done
cli getinfo >/dev/null

# Large, long-lived nodes; any will do, the map is checked against the chain.
for peer in 03864ef025fde8fb587d989186ce6a4a186895ee44a926bfc370e2c366597a3f8f@3.33.236.230:9735 \
  0217890e3aad8d35bc054f43acc00084b25229ecff0ab68debd82883ad65ee8266@66.109.24.41:9735 \
  02dfb4c1dd59216fa6a28d0f012e188516f63517db68c4e4b82c3af41343a05bc4@34.174.164.241:9735 \
  033d8656219478701227199cbd6f670335c8d408a92ae88b962c49d4dc0e83e025@34.65.85.39:9735; do
  timeout 60 cache/cln/bin/lightning-cli --lightning-dir="$dir" connect "$peer" >/dev/null 2>&1 || echo "not reached: ${peer#*@}"
done

# Done when it has stopped growing for ten minutes.
count() { cli listchannels | grep -c '"source"' || true; }
old=0
while :; do
  sleep 600
  kill -0 "$daemon" || { echo "Core Lightning stopped, see $dir/log" >&2; exit 1; }
  now=$(count); echo "$(date +%T) $now entries"
  (( now > 20000 && now - old < now / 200 )) && break
  old=$now
done
cli stop >/dev/null; wait "$daemon" || true; daemon=
gzip -9nc "$dir/bitcoin/gossip_store" > cache/network-map.gz.new
mv cache/network-map.gz.new cache/network-map.gz
date -u +%F > cache/network-map.date
ls -lh cache/network-map.gz
