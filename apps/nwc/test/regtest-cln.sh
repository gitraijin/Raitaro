# The second half of regtest-up.sh when A is Core Lightning.
for i in $(seq 1 60); do cln getinfo >/dev/null 2>&1 && lnc b getinfo >/dev/null 2>&1 && break; sleep 1; done
btc sendtoaddress $(cln newaddr p2tr | jq -r .p2tr) 1 >/dev/null
btc generatetoaddress 6 $addr >/dev/null
for i in $(seq 1 30); do cln listfunds | jq -e '.outputs[0].status == "confirmed"' >/dev/null && break; sleep 1; done
B=$(lnc b getinfo | jq -r .identity_pubkey)
cln connect $B@nwc-lndb:9735 >/dev/null
cln -k fundchannel id=$B amount=2000000 push_msat=500000000 feerate=2000perkb >/dev/null
for i in $(seq 1 60); do
  cln listpeerchannels | jq -e '.channels[0].state == "CHANNELD_NORMAL"' >/dev/null && [ "$(lnc b listchannels | jq '[.channels[]|select(.active)]|length')" = 1 ] && break
  btc generatetoaddress 1 $addr >/dev/null; sleep 1
done
cln listpeerchannels | jq -c '.channels[0] | {state, spendable_msat, receivable_msat}'
# The rune of setup.sh, taken from there so that both stay the same.
cln createrune null "$(sed -n "s/^ *methods='\(.*\)'$/\1/p" setup.sh)" | jq -r .rune > nwc.rune
podman cp nwc-lnda:/cln/regtest/ca.pem ca.pem
echo ready
