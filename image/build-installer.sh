#!/usr/bin/env bash
# Build the USB installer image: image/out/raitaro-installer.raw (+ .qcow2).
# It is a small bootable image for a USB stick. It carries the seed image --
# the normal Raitaro build -- and the tool that writes that seed to a disk.
# Needs podman. Usage: ./build-installer.sh [profile]
#   profile selects which normal build is the seed, as in build.sh; the test
#   uses "test". With release keys set (RAITARO_SIGN_KEY, RAITARO_SIGN_CERT)
#   the installer is signed with them, as the system image is.
set -euo pipefail
cd "$(dirname "$0")"
VERSION=$(cat VERSION)
PROFILE=${1:-}
SEED="out/raitaro_$VERSION${PROFILE:+-$PROFILE}.raw"

run() {
  podman run --rm --privileged -v "$PWD/..:/work" --security-opt label=disable -w /work/image \
    -e GOCACHE=/work/image/cache/go-build -e GOMODCACHE=/work/image/cache/go-mod -e GOFLAGS=-modcacherw raitaro-builder "$@"
}
podman build -q -t raitaro-builder builder >/dev/null

# The seed is the normal image; build it when it is not there yet. With
# release keys set, an existing seed may still be signed with the test key,
# so the seed is rebuilt rather than reused.
if [[ ! -f $SEED || -n ${RAITARO_SIGN_KEY:-} ]]; then
  echo "the seed image $SEED is missing (or may not carry the release keys); building it ..." >&2
  ./build.sh $PROFILE
fi
[[ -f $SEED ]] || { echo "no seed image at $SEED" >&2; exit 1; }

# The install tool and the seed go into a tree mkosi folds into the installer.
mkdir -p cache/installer-tree/usr/bin cache/installer-tree/usr/share/raitaro
run sh -c "cd ../node && CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' \
  -o ../image/cache/installer-tree/usr/bin/ ./cmd/raitaro-install"
echo "staging the seed ($SEED) ..."
cp -f "$SEED" cache/installer-tree/usr/share/raitaro/seed.raw

# Sign like the system image when release keys are given.
sign=()
if [[ -n ${RAITARO_SIGN_KEY:-} ]]; then
  [[ -n ${RAITARO_SIGN_CERT:-} ]] || { echo "RAITARO_SIGN_KEY needs RAITARO_SIGN_CERT" >&2; exit 1; }
  cp "$RAITARO_SIGN_KEY" cache/sign.key
  cp "$RAITARO_SIGN_CERT" cache/sign.crt
  # The private key exists outside ~/.raijin-keys only while the build runs.
  trap 'rm -f cache/sign.key cache/sign.crt' EXIT
  sign=(--secure-boot-key=/work/image/cache/sign.key
        --secure-boot-certificate=/work/image/cache/sign.crt)
fi
# mkosi refuses secret files that others can read. A fresh git checkout
# leaves the test key at 0644; make every signing key owner-only.
chmod 600 keys/test-secureboot.key
if [[ -e cache/sign.key ]]; then chmod 600 cache/sign.key; fi

run mkosi --force -C installer \
  --repart-directory /work/image/installer/mkosi.repart \
  --extra-tree /work/image/cache/installer-tree \
  --image-version "$VERSION" \
  --package-cache-dir /work/image/cache/packages \
  --workspace-dir /work/image/cache/work-installer \
  "${sign[@]}" build
run qemu-img convert -O qcow2 -c out/raitaro-installer.raw out/raitaro-installer.qcow2
ls -lh out | grep -i installer