#!/usr/bin/env bash
# Build the installer: image/out/raitaro_<version>.iso, for a USB stick, a disc or
# a virtual machine. It starts a small system in memory, asks for a disk and
# writes the seed image to it -- the normal Raitaro build, which keeps itself
# up to date from then on.
# Needs podman. Usage: ./build-installer.sh [profile]
#   profile selects which normal build is the seed, as in build.sh; the test
#   uses "test". With release keys set (RAITARO_SIGN_KEY, RAITARO_SIGN_CERT)
#   the installer is signed with them, as the system image is.
set -euo pipefail
cd "$(dirname "$0")"
VERSION=$(cat VERSION)
PROFILE=${1:-}
NAME="raitaro_$VERSION${PROFILE:+-$PROFILE}"
SEED="out/$NAME.raw"
# Without a profile the seed is a product image, and the installer has to be one too.
if [[ -z $PROFILE && -z ${RAITARO_SIGN_KEY:-} ]]; then
  echo "a product build signs with the release keys, see build.sh" >&2
  exit 1
fi
[[ -f $SEED ]] || { echo "no seed image at $SEED; run ./build.sh $PROFILE first" >&2; exit 1; }

run() {
  podman run --rm --privileged -v "$PWD/..:/work" --security-opt label=disable -w /work/image \
    -e GOCACHE=/work/image/cache/go-build -e GOMODCACHE=/work/image/cache/go-mod -e GOFLAGS=-modcacherw raitaro-builder "$@"
}
podman build -q -t raitaro-builder builder >/dev/null
mkdir -p cache/{packages,work-installer}

# Sign like the system image when release keys are given.
key=keys/test-secureboot.key crt=keys/test-secureboot.crt
trap 'rm -rf cache/sign.key cache/sign.crt cache/iso cache/esp.img' EXIT
if [[ -n ${RAITARO_SIGN_KEY:-} ]]; then
  [[ -n ${RAITARO_SIGN_CERT:-} ]] || { echo "RAITARO_SIGN_KEY needs RAITARO_SIGN_CERT" >&2; exit 1; }
  # The private key exists outside ~/.raijin-keys only while the build runs.
  key=cache/sign.key crt=cache/sign.crt
  cp "$RAITARO_SIGN_KEY" $key
  cp "$RAITARO_SIGN_CERT" $crt
fi
chmod 600 "$key" # mkosi refuses secret files that others can read

rm -rf cache/installer-tree cache/iso
mkdir -p cache/installer-tree/usr/bin cache/installer-tree/usr/share/raitaro cache/iso
run sh -c "cd ../node && CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' \
  -o ../image/cache/installer-tree/usr/bin/ ./cmd/raitaro-install"
echo "packing the seed ($SEED) ..."
run pigz -6 -n -c "$SEED" > cache/iso/raitaro.raw.gz
# The sum goes into the signed part, so nobody can swap the seed on the stick.
echo "$(sha256sum < "$SEED" | cut -d' ' -f1) $(stat -Lc %s "$SEED")" > cache/installer-tree/usr/share/raitaro/seed.sum

run mkosi --force -C installer \
  --extra-tree /work/image/cache/installer-tree \
  --image-version "$VERSION" \
  --package-cache-dir /work/image/cache/packages \
  --workspace-dir /work/image/cache/work-installer \
  --secure-boot-key="/work/image/$key" --secure-boot-certificate="/work/image/$crt" build

# UEFI starts the boot image from an EFI partition; the same one is there for a
# disc (El Torito) and for a stick (the partition table).
run bash -euc '
  size=$(( ($(stat -Lc %s out/raitaro-installer.efi) >> 20) + 16 ))
  rm -f cache/esp.img
  mkfs.vfat -C -F 32 -n RAITARO-EFI cache/esp.img $((size * 1024)) >/dev/null
  mmd -i cache/esp.img ::/EFI ::/EFI/BOOT
  mcopy -i cache/esp.img out/raitaro-installer.efi ::/EFI/BOOT/BOOTX64.EFI
  xorriso -as mkisofs -quiet -o "out/$1.iso" -V RAITARO -J -r -partition_offset 16 \
    -append_partition 2 C12A7328-F81F-11D2-BA4B-00A0C93EC93B cache/esp.img -appended_part_as_gpt \
    -e --interval:appended_partition_2:all:: -no-emul-boot cache/iso
  rm -f out/raitaro-installer*' - "$NAME"
ls -lh "out/$NAME.iso"
