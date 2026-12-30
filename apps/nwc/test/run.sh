#!/bin/bash
# End-to-end test of raitaro-nwc on regtest (podman, no real money):
# bitcoind + A (runs the service; lnd, or Core Lightning with LIGHTNING=cln) + lnd B (the shop), channel A->B,
# then @getalby/sdk (a third-party NWC client) and a raw NIP-04 request.
#   apps/nwc/test/run.sh        # from the raitaro repo; needs go, podman, node
# Node packages (@getalby/sdk, nostr-tools, ws) are taken from ~/claude/Fujin-Air.
set -e
cd "$(dirname "$0")"
W=$(mktemp -d)
trap 'kill $(cat $W/serve.pid) 2>/dev/null; podman rm -f nwc-btc nwc-lnda nwc-lndb >/dev/null 2>&1' EXIT
(cd ../src && go build -o $W/raitaro-nwc .)
cp regtest-up.sh regtest-cln.sh e2e.mjs ../setup.sh $W/
cd $W && mkdir -p state
./regtest-up.sh
node="\"lnd_rest\":\"https://127.0.0.1:18080\",\"lnd_cert\":\"$W/lnda-tls.cert\",\"lnd_macaroon\":\"$W/nwc.macaroon\""
[ "$LIGHTNING" != cln ] || node="\"cln_rest\":\"https://127.0.0.1:18080\",\"cln_cert\":\"$W/ca.pem\",\"cln_rune\":\"$W/nwc.rune\""
cat > config.json <<C
{"name":"Test node","listen":"127.0.0.1:17447","relay_url":"ws://127.0.0.1:17447",
 $node,
 "state_dir":"$W/state","pay_timeout_seconds":30}
C
sed -i "s|'../raitaro-nwc'|'./raitaro-nwc'|" e2e.mjs
(setsid ./raitaro-nwc serve --config config.json > serve.log 2>&1 & echo $! > serve.pid)
sleep 1
# A link that gets revoked: the relay must refuse it.
./raitaro-nwc new Probe --budget 100 --config config.json > probe.txt
./raitaro-nwc revoke Probe --config config.json >/dev/null
node e2e.mjs
