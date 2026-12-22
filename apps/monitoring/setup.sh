#!/bin/sh
# Monitoring app setup, run as root by "raitaro app install monitoring".
# The exporters need nothing but the user. The journal goes to Loki only when
# the push URL is in the secrets first:
#   echo http://loki.example:3100/loki/api/v1/push | sudo raitaro secret set loki-url
# Without it Alloy does not run. Run the install again after changing the URL.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install monitoring" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }

app_user monitoring $DATA/monitoring
install -d -m 0750 -o monitoring -g monitoring $DATA/monitoring
install -d -m 0750 -o monitoring -g monitoring $DATA/monitoring/alloy
install -d -m 0700 -o root -g root $APPCONF/monitoring

profiles=
if [ -s "$SECRETS/loki-url" ]; then
  url=$(head -n1 "$SECRETS/loki-url" | tr -d '[:space:]')
  case "$url" in
    http://*|https://*) ;;
    *) echo "loki-url must start with http:// or https://" >&2; exit 1 ;;
  esac
  case "$url" in *'"'*|*'\'*|*'|'*) echo "loki-url contains a character that is not allowed" >&2; exit 1 ;; esac
  # The host label is the node's name, made a DNS label like the tailnet name.
  host=$(jq -r .name /var/lib/raitaro/node.json 2>/dev/null || echo raitaro)
  host=$(printf "%s" "$host" | tr -cs "A-Za-z0-9" "-" | sed "s/^-*//; s/-*$//")
  [ -n "$host" ] || host=raitaro
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  sed "s|@LOKI_URL@|$url|; s|@HOST@|$host|" $APPS/monitoring/config.alloy.in > "$work/config.alloy"
  install -m 0640 -o root -g monitoring "$work/config.alloy" $APPCONF/monitoring/config.alloy
  profiles=logs
else
  rm -f $APPCONF/monitoring/config.alloy
  echo "no loki-url in the secrets: only the exporters run, the journal stays here"
fi

(umask 077; printf 'NODE_EXPORTER_IMAGE=%s\nPROCESS_EXPORTER_IMAGE=%s\nALLOY_IMAGE=%s\nMON_UID=%s\nMON_GID=%s\nJOURNAL_GID=%s\nCOMPOSE_PROFILES=%s\n' \
  "$NODE_EXPORTER_IMAGE" "$PROCESS_EXPORTER_IMAGE" "$ALLOY_IMAGE" \
  "$(id -u monitoring)" "$(id -g monitoring)" "$(getent group systemd-journal | cut -d: -f3)" \
  "$profiles" > $APPCONF/monitoring/.env)

echo "monitoring installed. Start it with: raitaro app start monitoring"
