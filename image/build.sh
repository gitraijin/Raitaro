#!/usr/bin/env bash
# Build the Raitaro image: image/out/raitaro_<version>.qcow2
# With a profile, e.g. "test": image/out/raitaro_<version>-test.qcow2
# Needs podman. Everything else is in the build container.
set -euo pipefail
cd "$(dirname "$0")"
VERSION=$(cat VERSION)
PROFILE=${1:-}
NAME="raitaro_$VERSION${PROFILE:+-$PROFILE}"
profile=()
[[ -n $PROFILE ]] && profile=(--profile "$PROFILE")
# Signing: the test key pair in keys/ signs by default (mkosi.conf). A real
# build sets RAITARO_SIGN_KEY and RAITARO_SIGN_CERT to the release keys; they
# are copied into cache/ so the build container can see them.
sign=()
if [[ -n ${RAITARO_SIGN_KEY:-} ]]; then
  [[ -n ${RAITARO_SIGN_CERT:-} ]] || { echo "RAITARO_SIGN_KEY needs RAITARO_SIGN_CERT" >&2; exit 1; }
  [[ -f $RAITARO_SIGN_KEY && -f $RAITARO_SIGN_CERT ]] || { echo "the signing keys are not there" >&2; exit 1; }
  cp "$RAITARO_SIGN_KEY" cache/sign.key
  cp "$RAITARO_SIGN_CERT" cache/sign.crt
  # The private key exists outside ~/.raijin-keys only while the build runs.
  trap 'rm -f cache/sign.key cache/sign.crt' EXIT
  sign=(--secure-boot-key=cache/sign.key --secure-boot-certificate=cache/sign.crt)
fi
# A product image has to carry the release certificate: nodes enrolled with it
# reject a test-signed UKI at firmware level -- "Access denied" and the OVMF
# front page instead of a boot (it happened with 0.2.9). Test
# builds (./build.sh test) keep the test key.
if [[ -z $PROFILE && -z ${RAITARO_SIGN_KEY:-} ]]; then
  echo "a product build signs with the release keys: set RAITARO_SIGN_KEY and" >&2
  echo "RAITARO_SIGN_CERT (e.g. ~/.raijin-keys/raitaro-secureboot.key and .crt)," >&2
  echo "or build the test image: ./build.sh test" >&2
  exit 1
fi
# mkosi refuses secret files that others can read. A fresh git checkout
# leaves the test key at 0644; make every signing key owner-only.
chmod 600 keys/test-secureboot.key
if [[ -e cache/sign.key ]]; then chmod 600 cache/sign.key; fi
run() {
  podman run --rm --privileged -v "$PWD/..:/work" --security-opt label=disable -w /work/image \
    -e GOCACHE=/work/image/cache/go-build -e GOMODCACHE=/work/image/cache/go-mod -e GOFLAGS=-modcacherw raitaro-builder "$@"
}
podman build -q -t raitaro-builder builder >/dev/null
mkdir -p cache/{packages,work} out
run ./fetch.sh
if [[ -e cache/sign.key ]]; then run ./nvidia.sh cache/sign.key cache/sign.crt; else run ./nvidia.sh keys/test-secureboot.key keys/test-secureboot.crt; fi
rm -rf cache/tree; mkdir -p cache/tree/usr/bin
cp cache/bin/{bitcoind,bitcoin-cli,lnd,lncli,lndinit} cache/tree/usr/bin/
cp -r cache/cln/{bin,libexec} cache/tree/usr/
install -m 0755 cache/gate/kinko-gate cache/tree/usr/bin/kinko-gate
cp -r cache/nvidia/tree/. cache/tree/
# The apps (docs/apps.md) ship in the image under /opt/raitaro/apps.
mkdir -p cache/tree/opt/raitaro/apps
cp -r ../apps/. cache/tree/opt/raitaro/apps/
# The packages the store offers from the start; nothing of them runs until then.
mkdir -p cache/tree/opt/raitaro/store
cp -r ../store/. cache/tree/opt/raitaro/store/
# The pinned versions the app setup scripts read (install/versions.env).
install -D -m 0644 ../install/versions.env cache/tree/usr/lib/raitaro/versions.env
# The map of the Lightning network for Core Lightning on prune nodes (netmap.sh).
if [[ -s cache/network-map.gz ]]; then
  echo "network map of $(cat cache/network-map.date)"
  install -D -m 0644 cache/network-map.gz cache/tree/usr/share/raitaro/network-map.gz
else
  echo "WARNING: no network map (./netmap.sh): Core Lightning cannot pay on a prune node" >&2
fi
# Whoever signs the boot image also signs the list of new versions.
install -D -m 0644 "$(if [[ -e cache/sign.crt ]]; then echo cache/sign.crt; else echo keys/test-secureboot.crt; fi)" cache/tree/usr/lib/raitaro/release.crt
# The certificate helper (apps/thunderhub/install-cert) goes where cert.sh
# expects it, on the PATH. The root is read-only, so it is baked in.
install -D -m 0755 ../apps/thunderhub/install-cert cache/tree/usr/local/sbin/install-cert
run sh -c "cd ../node && CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -X main.version=$VERSION' -o ../image/cache/tree/usr/bin/ ./cmd/raitarod ./cmd/raitaro"
run mkosi --force "${profile[@]}" "${sign[@]}" --image-version "$VERSION" --extra-tree cache/tree --package-cache-dir cache/packages --workspace-dir cache/work build
run qemu-img convert -O qcow2 -c "out/$NAME.raw" "out/$NAME.qcow2"
ls -lh out