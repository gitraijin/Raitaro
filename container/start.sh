#!/usr/bin/env bash
# Starts Raitaro in a virtual machine. The first start loads the newest version;
# later ones never touch it: the system updates itself.
set -euo pipefail
source=${RAITARO_SOURCE:-https://raijinhub.com/raitaro/release}
d=/raitaro disk=/raitaro/disk.raw
say() { echo "raitaro: $*"; }
die() { say "$*" >&2; sleep 5; exit 1; } # not faster: Docker starts it again

[[ -c /dev/kvm ]] || die "/dev/kvm is missing. This host needs KVM (virtualization switched on in its firmware)."
[[ -c /dev/net/tun ]] || die "/dev/net/tun is missing."

# --- the first start: load, check, unpack ---------------------------------------
get() { curl -fsSL --retry 5 --retry-delay 3 --connect-timeout 20 "$@"; }
if [[ ! -e $disk ]]; then
  say "looking for the newest version at $source"
  w=$d/new; mkdir -p $w
  get -o $w/latest.json "$source/latest.json" || die "the release cannot be loaded"
  get -o $w/latest.json.sig "$source/latest.json.sig" || die "the release cannot be loaded"
  openssl x509 -in /usr/share/raitaro/release.crt -noout -pubkey > $w/key.pub
  base64 -d $w/latest.json.sig > $w/sig || die "the signature of the release is wrong"
  { printf 'raitaro-release-1\n'; cat $w/latest.json; } > $w/signed
  openssl dgst -sha256 -verify $w/key.pub -signature $w/sig $w/signed >/dev/null || die "the signature of the release is wrong"
  read -r name size sum < <(jq -r '.images[] | select(.name | endswith(".qcow2")) | "\(.name) \(.size) \(.sum)"' $w/latest.json) ||
    die "the release has no image"
  [[ $name =~ ^raitaro_[0-9A-Za-z.-]+\.qcow2$ ]] || die "the release has a bad file"
  say "loading $name, $((size / 1000000)) MB"
  # An interrupted download goes on where it stopped.
  if [[ $(stat -c %s "$w/$name" 2>/dev/null || echo 0) != "$size" ]]; then
    get -C - -o "$w/$name" "$source/$name" || die "the download broke off; the next start goes on"
  fi
  if ! echo "$sum  $w/$name" | sha256sum --check --status; then
    rm -f "$w/$name"
    die "the download is damaged; the next start loads it again"
  fi
  say "unpacking"
  qemu-img convert -O raw "$w/$name" $w/disk.raw
  # Without a wish it gets nine tenths of the free space. The file only takes what
  # is in it.
  want=${RAITARO_DISK:-$(( $(stat -f -c '%a * %S' $d) * 9 / 10 / 1073741824 ))G}
  qemu-img resize -q -f raw $w/disk.raw "$want" || die "RAITARO_DISK must be a size of 24G or more, like 1000G"
  (( $(stat -c %s $w/disk.raw) >= 24 << 30 )) || die "Raitaro needs a disk of 24G or more"
  # The machine is known by these for good.
  cat /proc/sys/kernel/random/uuid > $d/uuid
  printf '52:54:00:%02x:%02x:%02x\n' $((RANDOM % 256)) $((RANDOM % 256)) $((RANDOM % 256)) > $d/mac
  cp /usr/share/OVMF/OVMF_VARS_4M.fd $d/firmware.fd
  sync
  mv $w/disk.raw $disk
  rm -rf $w
elif [[ -n ${RAITARO_DISK:-} ]]; then
  # It can grow; the system takes the new space at its next start.
  new=$(numfmt --from=iec "$RAITARO_DISK") || die "RAITARO_DISK must be a size like 1000G"
  if (( new > $(stat -c %s $disk) )); then qemu-img resize -q -f raw $disk "$new"; fi
fi

# --- the network: the machine stands behind the container -----------------------
# Everything that reaches the container goes on to the machine, with the address
# it came from: Raitaro's own firewall decides by it.
in=$(ip -4 route show default | awk '{print $5; exit}')
[[ -n $in ]] || die "the container has no network"
mtu=$(cat "/sys/class/net/$in/mtu"); ((mtu > 1500)) && mtu=1500
own=$(ip -4 -o addr show dev "$in" | awk '{split($4, a, "/"); print a[1]; exit}')
ip tuntap add rt0 mode tap 2>/dev/null || die "the container needs the capability NET_ADMIN"
ip addr add 172.31.255.1/30 dev rt0
ip link set rt0 mtu "$mtu" up
[[ $(cat /proc/sys/net/ipv4/ip_forward) == 1 ]] || die "the container needs the sysctl net.ipv4.ip_forward=1"
nft -f - <<N
table ip raitaro
delete table ip raitaro
table ip raitaro {
  chain in {
    type nat hook prerouting priority dstnat;
    iifname "$in" fib daddr type local meta l4proto { tcp, udp } dnat to 172.31.255.2
  }
  chain here { # rootless podman hands connections over inside the container
    type nat hook output priority dstnat;
    ip daddr $own meta l4proto { tcp, udp } dnat to 172.31.255.2
  }
  chain out {
    type nat hook postrouting priority srcnat;
    ip saddr 172.31.255.2 oifname "$in" masquerade
  }
}
N
dnsmasq --interface=rt0 --bind-interfaces --except-interface=lo --no-hosts --user=root --log-facility=- --quiet-dhcp \
  --dhcp-range=172.31.255.2,172.31.255.2,255.255.255.252,12h --dhcp-option=option:mtu,"$mtu" --dhcp-leasefile=/run/leases

# --- the machine ----------------------------------------------------------------
total=$(awk '/^MemTotal/ {print int($2 / 1024)}' /proc/meminfo)
half=$((total / 2)); ((half < 4096)) && half=4096; ((half > 16384)) && half=16384
memory=${RAITARO_MEMORY:-$half} cpus=${RAITARO_CPUS:-$(nproc)}
[[ $memory =~ ^[0-9]+$ && $cpus =~ ^[0-9]+$ ]] || die "RAITARO_MEMORY (in MB) and RAITARO_CPUS must be numbers"
extra=()
[[ -n ${RAITARO_SSH_KEY:-} ]] &&
  extra+=(-smbios "type=11,value=io.systemd.credential.binary:raitaro.ssh_key=$(base64 -w0 <<<"$RAITARO_SSH_KEY")")
if [[ -n ${RAITARO_ADDRESS:-} ]]; then
  extra+=(-smbios "type=11,value=io.systemd.credential.binary:raitaro.address=$(printf %s "$RAITARO_ADDRESS" | base64 -w0)")
else
  say "RAITARO_ADDRESS is not set: open https://ADDRESS-OF-THIS-HOST instead of the address shown below"
fi
say "starting with $memory MB of memory and $cpus CPUs"
rm -f /run/qmp
qemu-system-x86_64 -name raitaro -machine q35,accel=kvm -cpu host -smp "$cpus" -m "$memory" -uuid "$(cat $d/uuid)" \
  -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd \
  -drive if=pflash,format=raw,file=$d/firmware.fd \
  -drive if=virtio,format=raw,file=$disk,discard=unmap,detect-zeroes=unmap,cache=none,aio=threads \
  -netdev tap,id=n,ifname=rt0,script=no,downscript=no -device "virtio-net-pci,netdev=n,mac=$(cat $d/mac)" \
  -device virtio-rng-pci -vga none -display none -monitor none \
  -chardev stdio,id=screen,signal=off -serial chardev:screen \
  -qmp unix:/run/qmp,server=on,wait=off "${extra[@]}" </dev/null &
vm=$!

# docker stop: the machine shuts down in order, then the container ends.
stop() {
  say "shutting down"
  printf '%s\n' '{"execute":"qmp_capabilities"}' '{"execute":"system_powerdown"}' | socat -t 2 - UNIX-CONNECT:/run/qmp >/dev/null || true
}
trap stop TERM INT
while kill -0 $vm 2>/dev/null; do wait $vm && code=0 || code=$?; done
exit "${code:-0}"
