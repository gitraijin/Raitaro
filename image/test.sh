#!/usr/bin/env bash
# Boot the built image in QEMU and test it: a single node from first start to
# power cut, with "cluster" three machines and what can go wrong with them, or
# the installer writing Raitaro to a disk. "docker" runs it as a container. The test image is built first
# (mkosi profile "test": the tests get full sudo). "import" moves a bbolt lnd
# with a channel into a new node (raitaro wallet import). "cluster-apps" is
# the cluster again, with apps that move, "cluster-five" one of five machines. "storage" moves the data onto a RAID.
# "upgrade FROM TO" takes a node in use to another version and back, "store-apps FROM TO"
# a few apps of the store, "store-new [APP...]" installs and uses the ones of the store one by one,
# "store-media FROM TO" takes Transmission and Jellyfin into the network of the media apps.
set -euo pipefail
cd "$(dirname "$0")"
# The tests must see which signing key they expect: the release certificate
# when the build is pointed at it, the test certificate otherwise. Its SHA-256
# pins what a green run means.
cert=${RAITARO_SIGN_CERT:-keys/test-secureboot.crt}
fp_env=(-e "RAITARO_EXPECTED_CERT_SHA256=$(openssl x509 -in "$cert" -outform DER | sha256sum | cut -d" " -f1)")
if [[ ${1:-} == installer ]]; then
  # The ISO carries the test image that is in out/; "installer again" takes the ISO there, too.
  [[ ${2:-} == again ]] || ./build-installer.sh test
  exec podman run --rm --privileged --security-opt label=disable -v "$PWD/..:/work" "${fp_env[@]}" \
    raitaro-builder python3 /work/image/test/installer.py "/work/image/out/raitaro_$(cat VERSION)-test.iso"
fi
if [[ ${1:-} == docker ]]; then
  # Between two test images that are in out/ already.
  exec test/docker.sh "${2:?from version}" "${3:?to version}"
fi
if [[ ${1:-} == store-apps ]]; then
  exec podman run --rm --privileged --security-opt label=disable -v "$PWD/..:/work" \
    raitaro-builder python3 /work/image/test/storeapps.py "${2:?from version}" "${3:?to version}"
fi
if [[ ${1:-} == store-media ]]; then
  exec podman run --rm --privileged --security-opt label=disable -v "$PWD/..:/work" \
    raitaro-builder python3 /work/image/test/mediaup.py "${2:?from version}" "${3:?to version}"
fi
if [[ ${1:-} == store-new ]]; then
  # Every app of the store/ of this checkout (or those named) on the test image that is in out/.
  shift
  exec podman run --rm --privileged --security-opt label=disable -v "$PWD/..:/work" -e PART -e RAM \
    raitaro-builder python3 /work/image/test/storenew.py "/work/image/out/raitaro_$(cat VERSION)-test.qcow2" "$@"
fi
if [[ ${1:-} == upgrade ]]; then
  # Between two test images that are in out/ already, with a channel and all apps.
  exec podman run --rm --privileged --security-opt label=disable -v "$PWD/..:/work" \
    raitaro-builder python3 /work/image/test/upgrade.py "${2:?from version}" "${3:?to version}"
fi
case ${1:-} in cluster) what=cluster ;; cluster-five) what=five ;; cluster-apps) what=clusterapps ;; import) what=import ;; secureboot) what=secureboot ;; encrypt) what=encrypt ;; encrypt-pin) what=encryptpin ;; update) what=abupdate ;; storage) what=storage ;; backup) what=backup ;; wallet) what=wallet ;; *) what=boot ;; esac
./build.sh test
exec podman run --rm --privileged --security-opt label=disable -v "$PWD/..:/work" "${fp_env[@]}" \
  raitaro-builder python3 /work/image/test/$what.py "/work/image/out/raitaro_$(cat VERSION)-test.qcow2"