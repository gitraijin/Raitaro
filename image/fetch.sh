#!/usr/bin/env bash
# Download Bitcoin Core and lnd in the versions of install/versions.env, check
# the signatures, and put the binaries into image/cache/bin. Same rules as
# install/install.sh.
set -euo pipefail
cd "$(dirname "$0")"
. ../install/versions.env

# The client of Kinko Gate, for "ssh with an approval on the phone" (terminal).
if [ "$(cat cache/gate/.version 2>/dev/null)" != "$KINKO_GATE_VERSION" ]; then
  rm -rf cache/gate; mkdir -p cache/gate
  curl -fsSL -o cache/gate/gate.tar.gz "https://github.com/gitraijin/Kinko-Gate/releases/download/v$KINKO_GATE_VERSION/kinko-gate-linux-amd64.tar.gz"
  echo "$KINKO_GATE_SHA256  cache/gate/gate.tar.gz" | sha256sum -c -
  tar xzf cache/gate/gate.tar.gz -C cache/gate --strip-components=1 --wildcards '*/kinko-gate' 2>/dev/null || tar xzf cache/gate/gate.tar.gz -C cache/gate
  rm cache/gate/gate.tar.gz
  test -x cache/gate/kinko-gate
  echo "$KINKO_GATE_VERSION" > cache/gate/.version
fi

# Core Lightning. Its programs find each other by their place, so the folders stay as they are.
if [ "$(cat cache/cln/.version 2>/dev/null)" != "$CLN_VERSION" ]; then (
  work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
  rm -rf cache/cln; mkdir -p cache/cln
  out=$PWD/cache/cln
  cd "$work"
  base=https://github.com/ElementsProject/lightning/releases/download/$CLN_VERSION
  tar=clightning-$CLN_VERSION-static-amd64.tar.xz
  sums=SHA256SUMS-$CLN_VERSION
  curl -fsSLO "$base/$tar" -O "$base/$sums"
  git -c advice.detachedHead=false clone -q --depth 1 --branch "$CLN_VERSION" https://github.com/ElementsProject/lightning src
  export GNUPGHOME=$work/gpg; install -d -m 700 "$GNUPGHOME"
  for key in src/contrib/keys/*.txt; do gpg -q --import "$key" 2>/dev/null || true; done
  # One signature for each person, whatever their files are called.
  : > signers
  for sig in "$sums.asc" $(curl -fsSL "https://github.com/ElementsProject/lightning/releases/expanded_assets/$CLN_VERSION" | grep -oE "$sums\.asc\.[0-9A-F]{16}" | sort -u); do
    curl -fsSL "$base/$sig" -o sig || continue
    gpg --status-fd 1 --verify sig "$sums" 2>/dev/null | awk '$2 == "VALIDSIG" { print $NF }' >> signers || true
  done
  good=$(sort -u signers | wc -l)
  echo "Core Lightning $CLN_VERSION: $good good signatures"
  [ "$good" -ge "$CLN_MIN_SIGS" ] || { echo "not enough good signatures" >&2; exit 1; }
  grep " $tar\$" "$sums" | sha256sum -c -
  tar xJf "$tar" -C "$out" --strip-components=2 usr/local/bin usr/local/libexec
  rm "$out/bin/reckless" # fetches other people's plugins
  echo "$CLN_VERSION" > "$out/.version"
); fi

want="bitcoin $BITCOIN_VERSION lnd $LND_VERSION lndinit $LNDINIT_VERSION"
[ "$(cat cache/bin/.versions 2>/dev/null)" = "$want" ] && exit 0
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
rm -rf cache/bin; mkdir -p cache/bin
out=$PWD/cache/bin
cd "$work"

base=https://bitcoincore.org/bin/bitcoin-core-$BITCOIN_VERSION
tar=bitcoin-$BITCOIN_VERSION-x86_64-linux-gnu.tar.gz
curl -fsSLO "$base/$tar" -O "$base/SHA256SUMS" -O "$base/SHA256SUMS.asc"
export GNUPGHOME=$work/gpg-btc; install -d -m 700 "$GNUPGHOME"
git clone -q --depth 1 https://github.com/bitcoin-core/guix.sigs
gpg -q --import guix.sigs/builder-keys/*.gpg 2>/dev/null || true
good=$(gpg --status-fd 1 --verify SHA256SUMS.asc SHA256SUMS 2>/dev/null | grep -c '^\[GNUPG:\] GOODSIG' || true)
echo "bitcoin $BITCOIN_VERSION: $good good signatures"
[ "$good" -ge "$BITCOIN_MIN_SIGS" ] || { echo "not enough good signatures" >&2; exit 1; }
grep " $tar\$" SHA256SUMS | sha256sum -c -
tar xzf "$tar"
install -m 0755 bitcoin-$BITCOIN_VERSION/bin/{bitcoind,bitcoin-cli} "$out/"

base=https://github.com/lightningnetwork/lnd/releases/download/$LND_VERSION
tar=lnd-linux-amd64-$LND_VERSION.tar.gz
curl -fsSLO "$base/$tar" -O "$base/manifest-$LND_VERSION.txt"
export GNUPGHOME=$work/gpg-lnd; install -d -m 700 "$GNUPGHOME"
git -c advice.detachedHead=false clone -q --depth 1 --branch "$LND_VERSION" https://github.com/lightningnetwork/lnd lnd-src
gpg -q --import lnd-src/scripts/keys/*.asc 2>/dev/null || true
good=0; roasbeef=0
for key in lnd-src/scripts/keys/*.asc; do
  who=$(basename "$key" .asc)
  curl -fsSL "$base/manifest-$who-$LND_VERSION.sig" -o "sig-$who" 2>/dev/null || continue
  # VALIDSIG also covers keys whose copy in the repo has expired since.
  sig=$(gpg --status-fd 1 --verify "sig-$who" "manifest-$LND_VERSION.txt" 2>/dev/null || true)
  if grep -q '^\[GNUPG:\] VALIDSIG' <<<"$sig" && ! grep -q '^\[GNUPG:\] BADSIG' <<<"$sig"; then
    good=$((good + 1))
    if grep -q "VALIDSIG .*$LND_SIGNER_FPR" <<<"$sig"; then roasbeef=1; fi
  fi
done
echo "lnd $LND_VERSION: $good good signatures, roasbeef: $roasbeef"
[ "$roasbeef" = 1 ] && [ "$good" -ge "$LND_MIN_SIGS" ] || { echo "lnd signature check failed" >&2; exit 1; }
grep " $tar\$" "manifest-$LND_VERSION.txt" | sha256sum -c -
tar xzf "$tar"
install -m 0755 lnd-linux-amd64-$LND_VERSION/{lnd,lncli} "$out/"

base=https://github.com/lightninglabs/lndinit/releases/download/$LNDINIT_VERSION
tar=lndinit-linux-amd64-$LNDINIT_VERSION.tar.gz
curl -fsSLO "$base/$tar" -O "$base/manifest-$LNDINIT_VERSION.txt" -O "$base/manifest-$LNDINIT_VERSION.sig"
export GNUPGHOME=$work/gpg-lndinit; install -d -m 700 "$GNUPGHOME"
curl -fsSL https://keybase.io/kevin_lightning/pgp_keys.asc | gpg -q --import 2>/dev/null || true
sig=$(gpg --status-fd 1 --verify "manifest-$LNDINIT_VERSION.sig" "manifest-$LNDINIT_VERSION.txt" 2>/dev/null || true)
grep -q "^\[GNUPG:\] VALIDSIG $LNDINIT_SIGNER_FPR " <<<"$sig" && ! grep -q '^\[GNUPG:\] BADSIG' <<<"$sig" \
  || { echo "lndinit signature check failed" >&2; exit 1; }
echo "lndinit $LNDINIT_VERSION: signed by $LNDINIT_SIGNER_FPR"
grep " $tar\$" "manifest-$LNDINIT_VERSION.txt" | sha256sum -c -
tar xzf "$tar"
install -m 0755 lndinit-linux-amd64-$LNDINIT_VERSION/lndinit "$out/"
echo "$want" > "$out/.versions"
