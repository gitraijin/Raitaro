#!/usr/bin/env bash
# Makes the folder that nodes and the website hand out, from what was built:
#   scripts/make-release.sh OUT --key KEY --cert CERT [--notes DIR] [--test] [--gpg KEYID]
# Needs image/out/raitaro_VERSION.{raw parts,efi,qcow2,iso} (build.sh, build-installer.sh).
# The links without a version in the name (raitaro.iso, raitaro.qcow2, raitaro-docker.tar.gz)
# always lead to the newest one, so the website needs no change for a new version.
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:?where to}; shift
key='' cert='' notes=() suffix='' gpg=''
while (($#)); do case $1 in
  --key) key=$2; shift 2 ;; --cert) cert=$2; shift 2 ;; --notes) notes=(--notes "$2"); shift 2 ;;
  --gpg) gpg=$2; shift 2 ;; --test) suffix=-test; shift ;; *) echo "unknown: $1" >&2; exit 1 ;;
esac; done
v=${RAITARO_VERSION:-$(cat image/VERSION)} name=raitaro_$v$suffix
for end in qcow2 iso efi; do [[ -f image/out/$name.$end ]] || { echo "image/out/$name.$end is missing" >&2; exit 1; }; done
# Whoever holds the key must be the one whose certificate the container trusts.
[[ $(openssl x509 -in "$cert" -noout -pubkey) == "$(openssl pkey -in "$key" -pubout)" ]] || { echo "the key does not fit the certificate" >&2; exit 1; }
if [[ -z $suffix && $(openssl x509 -in "$cert" -noout -fingerprint) == "$(openssl x509 -in image/keys/test-secureboot.crt -noout -fingerprint)" ]]; then
  echo "a real release needs the release key" >&2; exit 1
fi
mkdir -p "$out"
w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
mkdir "$w/raitaro-docker"
cp container/{Dockerfile,start.sh,compose.yaml} "$w/raitaro-docker/"
cp "$cert" "$w/raitaro-docker/release.crt"
tar -C "$w" --owner 0 --group 0 --sort name --mtime @0 -c raitaro-docker | gzip -n > "$out/raitaro-docker.tar.gz"
(cd node && CGO_ENABLED=0 go build -trimpath -o "$w/raitaro" ./cmd/raitaro)
"$w/raitaro" update make "image/out/$name" "$out" --key "$key" "${notes[@]}"
cd "$out"
ln -sfn "$name.iso" raitaro.iso
ln -sfn "$name.qcow2" raitaro.qcow2
sha256sum "$name.iso" "$name.qcow2" raitaro-docker.tar.gz > SHA256SUMS
rm -f SHA256SUMS.asc
[[ -z $gpg ]] || gpg --batch ${RAITARO_GPG_PASSFILE:+--pinentry-mode loopback --passphrase-file "$RAITARO_GPG_PASSFILE"} --armor --detach-sign --local-user "$gpg" -o SHA256SUMS.asc SHA256SUMS
ls -lh
