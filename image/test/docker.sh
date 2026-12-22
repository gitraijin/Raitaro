#!/usr/bin/env bash
# Raitaro as a container (container/): ./test.sh docker FROM TO, with two test builds in
# out/ (qcow2, efi and partitions; FROM also needs the iso). The first start loads the newest
# version and checks it; the system inside then updates itself to the next one; the container
# is stopped, made anew and still the same node. With podman, in networks of its own.
set -euo pipefail
cd "$(dirname "$0")/../.."
FROM=$1 TO=$2 w=$PWD/image/cache/docker-test n=0
box=raitaro-docker-test web=raitaro-docker-web net=raitaro-docker-net
ok() { n=$((n + 1)); echo "ok   ${SECONDS}s $*"; }
fail() { echo "FAILED: $*"; podman logs --tail 30 $box 2>&1 | tr -d '\000' | tail -30; exit 1; }
wait_for() { # SECONDS WHAT COMMAND...
  local end=$((SECONDS + $1)) what=$2; shift 2
  until "$@" >/dev/null 2>&1; do ((SECONDS < end)) || fail "$what"; sleep 2; done
}
clean() { podman rm -f -t 0 $box $web >/dev/null 2>&1 || true; podman volume rm -f $box >/dev/null 2>&1 || true; podman network rm -f $net >/dev/null 2>&1 || true; }
trap clean EXIT; clean
rm -rf "$w"; mkdir -p "$w"
ssh-keygen -q -t ed25519 -N '' -f "$w/key"
node() { ssh -i "$w/key" -p 2232 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 raitaro@127.0.0.1 "$@"; }
no_wallet() { node raitaro status --json | jq -e '.lightning.state == "no-wallet"'; }
up() { [[ $(podman inspect -f "{{.State.Running}}" $box) == true ]] || fail "the container ended"; node true; }
runs() { [[ $(node raitaro version) == "$1"* ]]; }
proven() { node raitaro update --status | grep -i "done"; }

release() { rm -rf "$w/new"; RAITARO_VERSION=$1 scripts/make-release.sh "$w/new" --test --key image/keys/test-secureboot.key --cert image/keys/test-secureboot.crt >/dev/null; rsync -a --delete "$w/new/" "$w/www/"; }
release "$FROM"
tar -C "$w" -xzf "$w/www/raitaro-docker.tar.gz"
podman build -q --format docker -t raitaro-docker-test "$w/raitaro-docker" >/dev/null
podman network create --subnet 10.78.0.0/24 $net >/dev/null
podman run -d --name $web --network $net --ip 10.78.0.2 --security-opt label=disable -v "$w/www:/www:ro" raitaro-builder \
  python3 -m http.server -d /www 80 >/dev/null
start() { podman run -d --name $box --network $net --security-opt label=disable --device /dev/kvm --device /dev/net/tun --cap-add NET_ADMIN --cap-add NET_RAW \
  --sysctl net.ipv4.ip_forward=1 -v $box:/raitaro -e RAITARO_SOURCE=http://10.78.0.2 -e RAITARO_DISK=40G -e RAITARO_MEMORY=3072 -e RAITARO_CPUS=4 -e RAITARO_ADDRESS=raitaro.test \
  -e RAITARO_SSH_KEY="$(cat "$w/key.pub")" -p 127.0.0.1:2232:22 -p 127.0.0.1:4452:443 raitaro-docker-test >/dev/null; }

# A release somebody changed does not start.
sed -i 's/"time": 1/"time": 2/' "$w/www/latest.json"
start; wait_for 60 "a wrong signature is noticed" sh -c "podman logs $box 2>&1 | grep -q 'signature of the release is wrong'"
podman rm -f -t 0 $box >/dev/null; podman volume rm $box >/dev/null
ok "a changed release is refused"

rsync -a "$w/new/" "$w/www/"
start; wait_for 420 "the first start" up
ok "the first start loads $FROM and runs it"
[[ $(node raitaro version) == "$FROM"* ]] || fail "version"
wait_for 60 "the desktop" curl -fsSk -o /dev/null https://127.0.0.1:4452/
ok "the desktop answers"
[[ $(node 'echo $SSH_CLIENT') != 172.31.* ]] || fail "all visitors look the same"
ok "Raitaro sees where visitors come from"
size=$(node 'df -BG --output=size /data | tail -1'); ((${size//[^0-9]/} > 14)) || fail "disk $size"
node raitaro setup --chain prune --prune-gb 5 --network regtest --name box >/dev/null
wait_for 180 "the node is set up" no_wallet
id=$(node cat /etc/machine-id)
ok "it is set up"

# The update comes from the system itself, the container stays as it is.
made=$(podman inspect -f '{{.State.StartedAt}}' $box)
release "$TO"
node sudo raitaro update source http://10.78.0.2 >/dev/null
node sudo raitaro update check >/dev/null
node raitaro update | grep -q "$TO is there" || fail "the new version is not offered"
node sudo raitaro update install >/dev/null
wait_for 600 "the update" runs "$TO"
wait_for 300 "the update proves itself" proven
[[ $(podman inspect -f '{{.State.StartedAt}}' $box) == "$made" ]] || fail "the container was started again"
ok "it updated itself to $TO, in the same container"
[[ $(node raitaro status --json | jq -r '.addresses[0]') == raitaro.test ]] || fail "address"
ok "it shows the address of its host"

began=$SECONDS; podman stop -t 240 $box >/dev/null
[[ $(podman inspect -f '{{.State.ExitCode}}' $box) == 0 ]] || fail "exit code"
ok "it shuts down in order, in $((SECONDS - began)) s"
podman rm $box >/dev/null; start; wait_for 180 "the second container" node true
[[ $(node raitaro version) == "$TO"* && $(node cat /etc/machine-id) == "$id" ]] || fail "not the same node"
last=$(node sudo journalctl -b -1 --no-pager -o cat -u bitcoind -u raitaro-postgres)
grep -q "Shutdown.*done" <<<"$last" && grep -q "database system is shut down" <<<"$last" || fail "the last shutdown was not clean: $(tail -15 <<<"$last")"
wait_for 120 "the node runs" no_wallet
ok "a new container with the same volume is the same node"
echo; echo "$n checks passed"
