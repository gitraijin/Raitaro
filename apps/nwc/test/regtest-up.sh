#!/bin/bash
# Regtest: bitcoind + A (our node, runs raitaro-nwc: lnd, or Core Lightning with
# LIGHTNING=cln) + lnd B (the shop), channel A->B.
set -e
N=nwcrt
podman network exists $N || podman network create $N >/dev/null
podman rm -f nwc-btc nwc-lnda nwc-lndb >/dev/null 2>&1 || true
podman run -d --name nwc-btc --network $N docker.io/bitcoin/bitcoin:28.1 bitcoind -regtest -server -rpcuser=u -rpcpassword=p \
  -rpcbind=0.0.0.0 -rpcallowip=0.0.0.0/0 -fallbackfee=0.0002 -txindex -zmqpubrawblock=tcp://0.0.0.0:28332 -zmqpubrawtx=tcp://0.0.0.0:28333 -printtoconsole=0 >/dev/null
CLN=$([ "$LIGHTNING" = cln ] && echo 1 || true)
for n in $([ $CLN ] && echo b || echo a b); do
  port=$([ $n = a ] && echo 18080 || echo 18081)
  podman run -d --name nwc-lnd$n --network $N -p 127.0.0.1:$port:8080 docker.io/lightninglabs/lnd:v0.21.8-beta \
    --bitcoin.regtest --bitcoin.node=bitcoind --bitcoind.rpchost=nwc-btc --bitcoind.rpcuser=u --bitcoind.rpcpass=p \
    --bitcoind.zmqpubrawblock=tcp://nwc-btc:28332 --bitcoind.zmqpubrawtx=tcp://nwc-btc:28333 \
    --noseedbackup --restlisten=0.0.0.0:8080 --rpclisten=0.0.0.0:10009 --listen=0.0.0.0:9735 \
    --tlsextradomain=nwc-lnd$n --alias=node-$n --accept-keysend --allow-circular-route >/dev/null
done
if [ $CLN ]; then
  podman run -d --name nwc-lnda --network $N -p 127.0.0.1:18080:3010 --entrypoint lightningd docker.io/elementsproject/lightningd:v26.12.1 \
    --network=regtest --lightning-dir=/cln --bitcoin-rpcconnect=nwc-btc --bitcoin-rpcuser=u --bitcoin-rpcpassword=p --alias=node-a \
    --clnrest-host=0.0.0.0 --clnrest-port=3010 --xpay-slow-mode=true --bind-addr=0.0.0.0:9735 --disable-plugin=cln-grpc >/dev/null
fi
cln() { podman exec nwc-lnda lightning-cli --lightning-dir=/cln --network=regtest "$@"; }
btc() { podman exec nwc-btc bitcoin-cli -regtest -rpcuser=u -rpcpassword=p "$@"; }
lnc() { local n=$1; shift; podman exec nwc-lnd$n lncli --network=regtest "$@"; }
sleep 3
btc createwallet w >/dev/null
addr=$(btc getnewaddress)
btc generatetoaddress 101 $addr >/dev/null
if [ $CLN ]; then
. ./regtest-cln.sh
exit
fi
for i in $(seq 1 60); do lnc a getinfo >/dev/null 2>&1 && lnc b getinfo >/dev/null 2>&1 && break; sleep 2; done
for n in a b; do
  a=$(lnc $n newaddress p2wkh | jq -r .address)
  btc sendtoaddress $a 1 >/dev/null
done
btc generatetoaddress 6 $addr >/dev/null
sleep 5
B=$(lnc b getinfo | jq -r .identity_pubkey)
lnc a connect $B@nwc-lndb:9735 >/dev/null
for i in $(seq 1 30); do lnc a walletbalance | jq -e '.confirmed_balance|tonumber > 0' >/dev/null && break; sleep 2; done
lnc a openchannel --node_key $B --local_amt 2000000 --push_amt 500000 >/dev/null
btc generatetoaddress 6 $addr >/dev/null
for i in $(seq 1 60); do [ "$(lnc a listchannels | jq '.channels|length')" = 1 ] && break; sleep 2; done
lnc a listchannels | jq -c '.channels[0] | {active, local_balance, remote_balance}'
# Macaroon for the service: pay + invoices + info, nothing else.
lnc a bakemacaroon offchain:read offchain:write invoices:read invoices:write info:read | tr -d '\n' | xxd -r -p > nwc.macaroon
podman cp nwc-lnda:/root/.lnd/tls.cert lnda-tls.cert
echo ready
