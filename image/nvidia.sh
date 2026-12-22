#!/bin/bash
# NVIDIA's open kernel modules and the parts of the driver a program in a
# container needs (node/internal/node/devices.go), into cache/nvidia/tree.
# Runs in the builder: built against the kernel the image gets, signed with the
# key of the build, which the firmware trusts, so they load with Secure Boot.
#   nvidia.sh KEY CERT
set -euo pipefail
cd "$(dirname "$0")"
key=$(realpath "$1") cert=$(realpath "$2")
sed -i 's/^Components: .*/Components: main contrib non-free non-free-firmware/' /etc/apt/sources.list.d/debian.sources
apt-get update -q >/dev/null
kernel=$(apt-cache depends linux-image-amd64 | sed -n 's/^ *Depends: linux-image-//p')
driver=$(apt-cache show --no-all-versions nvidia-open-kernel-source | sed -n 's/^Version: //p')
want="$kernel $driver $(sha256sum < "$cert" | cut -c1-16)"
[ "$(cat cache/nvidia/.version 2>/dev/null)" = "$want" ] && exit 0
rm -rf cache/nvidia; mkdir -p cache/nvidia
tree=$PWD/cache/nvidia/tree; mkdir -p "$tree"
apt-get install -y -q --no-install-recommends "linux-headers-$kernel" make gcc g++ dkms >/dev/null
work=$(mktemp -d); chmod 755 "$work"; cd "$work"
apt-get download -q nvidia-open-kernel-dkms firmware-nvidia-gsp nvidia-modprobe libcuda1 libnvidia-ml1 libnvidia-ptxjitcompiler1 \
  libnvidia-gpucomp libnvidia-encode1 libnvcuvid1 libnvidia-nvvm4 >/dev/null
for d in *.deb; do dpkg-deb -x "$d" x; done
src=$(dirname "$(find x/usr/src -name dkms.conf | head -1)")
# Kernels since 6.12.12x want to know which BARs to leave alone (none), as in the
# later drivers of NVIDIA; only with NVreg_EnableResizableBar=1 is it called.
if grep -A1 'pci_resize_resource(' "/usr/src/linux-headers-${kernel%-*}-common/include/linux/pci.h" | grep -q exclude; then
  sed -i 's/pci_resize_resource(pci_dev, NV_GPU_BAR1, requested_size)/pci_resize_resource(pci_dev, NV_GPU_BAR1, requested_size, 0)/' "$src/nvidia/nv-pci.c"
fi
make -C "$src" -j"$(nproc)" modules KERNEL_UNAME="$kernel" SYSSRC="/lib/modules/$kernel/source" SYSOUT="/lib/modules/$kernel/build" >build.log 2>&1 \
  || { tail -30 build.log; exit 1; }
mods=$tree/usr/lib/modules/$kernel/updates; mkdir -p "$mods"
for m in $(find "$src" -name 'nvidia*.ko'); do
  strip --strip-debug "$m"
  "/lib/modules/$kernel/build/scripts/sign-file" sha256 "$key" "$cert" "$m"
  install -m 0644 "$m" "$mods/"
done
ls "$mods"/nvidia.ko "$mods"/nvidia-uvm.ko >/dev/null
fw=$(find x -type d -path '*firmware/nvidia/*' -name '[0-9]*' | head -1)
mkdir -p "$tree/usr/lib/firmware/nvidia"; cp -rL "$fw" "$tree/usr/lib/firmware/nvidia/"
install -D -m 0755 "$(find x -type f -path '*bin/nvidia-modprobe' | head -1)" "$tree/usr/lib/raitaro/nvidia-modprobe"
# Under the names programs ask for: the soname, or the full one where the
# driver's own parts do.
libs=$tree/usr/lib/raitaro/nvidia; mkdir -p "$libs"
for l in $(find x -type f -name 'lib*.so.[0-9]*'); do
  so=$(objdump -p "$l" | sed -n 's/^ *SONAME *//p')
  install -m 0644 "$l" "$libs/${so:-$(basename "$l")}"
done
for f in libcuda.so.1 libnvidia-ml.so.1 libnvidia-encode.so.1 libnvcuvid.so.1; do test -s "$libs/$f"; done
cd - >/dev/null
echo "$want" > cache/nvidia/.version
du -sh cache/nvidia/tree; ls "$libs"
