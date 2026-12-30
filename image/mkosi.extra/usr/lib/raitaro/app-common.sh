#!/bin/sh
# Shared helpers for the app setup scripts (/opt/raitaro/apps/<id>/setup.sh).
# Sourced, not executed: "raitaro app install <id>" runs the app's setup.sh
# as root; the image root is read-only, so everything an app generates lives
# under /data. The setup scripts use APPS, DATA, APPCONF and SECRETS.
# shellcheck disable=SC2034
set -eu

APPS=/opt/raitaro/apps
DATA=/data/apps
# APPCONF holds an app's .env and configuration. It is root-owned and lives
# outside the container's writable mounts (/data/apps/<id>), so the app cannot
# replace its own .env -- and thus cannot change what the next "raitaro app
# start" runs as root. Only the app's data is mounted into the container.
APPCONF=/data/raitaro/apps
SECRETS=/data/raitaro/secrets

# app_secret <name>: the node secret, created once (hex 32 bytes), printed.
# The same files raitarod reads and writes, so the app and the node share one
# password per secret.
app_secret() {
  f=$SECRETS/$1
  [ -s "$f" ] || {
    install -d -m 0700 -o root -g root "$SECRETS"
    (umask 077; openssl rand -hex 32 > "$f")
  }
  cat "$f"
}

# cln_home: the folder of Core Lightning when this node runs it, else nothing.
cln_home() {
  [ "$(jq -r .lightning /var/lib/raitaro/node.json 2>/dev/null)" = cln ] || return 0
  n=$(jq -r .network /var/lib/raitaro/node.json)
  [ "$n" != mainnet ] || n=bitcoin
  echo "/data/cln/$n"
}

# cln_rune <dir> <name> <restrictions> <group> [variable]: a rune of its own for an
# app, in <dir>/<name>.rune, made once, and the certificate of the authority that
# signed the one of Core Lightning's REST. A rune is good on every machine of a
# cluster. With a variable the file says VARIABLE="rune". A standby cannot make one; it gets the copy of the active machine.
cln_rune() {
  install -d -m 0750 -o root -g "$4" "$1"
  if [ ! -s "$1/$2.rune" ] && [ -z "${RAITARO_STANDBY:-}" ]; then
    h=$(cln_home)
    r=$(timeout 30 lightning-cli --lightning-dir=/data/cln --network="${h##*/}" createrune null "$3" 2>/dev/null | jq -r '.rune // empty') || true
    [ -n "$r" ] || { echo "Core Lightning does not answer yet; it starts when the chain is there. Try again then." >&2; return 1; }
    [ -z "${5:-}" ] || r="$5=\"$r\""
    (umask 077; printf '%s\n' "$r" > "$1/$2.rune.new")
    chown "root:$4" "$1/$2.rune.new"; chmod 0640 "$1/$2.rune.new"
    mv "$1/$2.rune.new" "$1/$2.rune"
  fi
  [ ! -s "$(cln_home)/ca.pem" ] || install -m 0640 -o root -g "$4" "$(cln_home)/ca.pem" "$1/ca.pem"
}

# app_user <id> <home>: the system user an app runs as. The image carries the
# app users with pinned uids (mkosi.postinst.chroot), so on the image this
# only checks; where they are missing (a host install) it creates them.
app_user() {
  id "$1" >/dev/null 2>&1 || useradd --system --home "$2" --shell /usr/sbin/nologin "$1"
}

# app_name <id> <name so far> <old default> <tls dir>: the name the app is reached
# by. What the user chose (raitaro app name), else the one it has, else the
# address of the node. Earlier versions gave every node the old default; it
# counts only where a real certificate shows that it is meant.
app_name() {
  if [ -s "$APPCONF/$1/host" ]; then cat "$APPCONF/$1/host"; return; fi
  case $2 in
    ''|null|*[!0-9.]*) ;;
    *) set -- "$1" "" "$3" "$4" ;; # an address may have changed
  esac
  if [ "$2" = "$3" ] && { [ ! -s "$4/fullchain.pem" ] || app_cert_own "$4"; }; then set -- "$1" "" "$3" "$4"; fi
  if [ -n "$2" ] && [ "$2" != null ]; then echo "$2"; return; fi
  a=${RAITARO_ADDRESS:-$(hostname -I 2>/dev/null | cut -d' ' -f1)}
  echo "${a:-raitaro.local}"
}

# app_cert <dir> <hostname> <group>: a self-signed certificate when there is
# none, or one for another name, so an app with a TLS front starts. A real one
# is never touched. True when the certificate there is such a one, not a real one.
app_cert() {
  case $2 in *[!0-9.]*) san=DNS:$2 ;; *) san=IP:$2 ;; esac
  if [ -s "$1/fullchain.pem" ] && app_cert_own "$1" && ! openssl x509 -in "$1/fullchain.pem" -noout -ext subjectAltName | grep -qF "${2}"; then
    rm "$1/fullchain.pem"
  fi
  if [ ! -s "$1/fullchain.pem" ]; then
    install -d -m 0750 -o root -g "$3" "$1"
    (umask 077; openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
      -subj "/CN=$2" -addext "subjectAltName=$san" -keyout "$1/privkey.pem" -out "$1/fullchain.pem" 2>/dev/null)
    chown "root:$3" "$1/privkey.pem" "$1/fullchain.pem"
    chmod 0640 "$1/privkey.pem"; chmod 0644 "$1/fullchain.pem"
  fi
  app_cert_own "$1"
}

app_cert_own() {
  [ "$(openssl x509 -in "$1/fullchain.pem" -noout -subject_hash)" = "$(openssl x509 -in "$1/fullchain.pem" -noout -issuer_hash)" ]
}

# app_build SECONDS ARGS: docker build with an end. A connection that died without
# a word would hold it for ever; what was done before is not done again.
app_build() {
  limit=$1; shift
  for try in 1 2 3; do
    timeout "$limit" docker build -q --network host "$@" && return 0
    [ $? -eq 124 ] || return 1
    echo "building takes too long, once more" >&2
  done
  return 1
}
