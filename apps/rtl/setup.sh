#!/bin/sh
# Ride The Lightning app setup, run as root by "raitaro app install rtl". Needs
# Core Lightning running: it makes the rune for it.
set -eu
. /usr/lib/raitaro/app-common.sh
. /usr/lib/raitaro/versions.env

[ "$(id -u)" = 0 ] || { echo "run as root: sudo raitaro app install rtl" >&2; exit 1; }
mountpoint -q /data || { echo "/data is not mounted" >&2; exit 1; }
[ -n "$(cln_home)" ] || { echo "rtl is for Core Lightning; this node runs lnd" >&2; exit 1; }

install -d -m 0700 -o root -g root $DATA/rtl $DATA/rtl/config $APPCONF/rtl
# Everything but the words of the wallet, keys for others, and the node itself.
cln_rune $DATA/rtl/cln rtl '[["method/exposesecret"],["method/createrune"],["method/blacklistrune"],["method/stop"],["method/plugin"],["method/setconfig"],["method/recover"],["method/emergencyrecover"]]' root LIGHTNING_RUNE

pass=$(app_secret rtl-password)
if [ ! -s $DATA/rtl/config/RTL-Config.json ]; then
  name=$(jq -r 'if (.alias // "") != "" then .alias else .name end' /var/lib/raitaro/node.json)
  (umask 077; jq -n --arg name "$name" --arg pass "$pass" '{
    multiPass: $pass, host: "0.0.0.0", port: "8890", defaultNodeIndex: 1, dbDirectoryPath: "/config",
    SSO: {rtlSSO: 0, rtlCookiePath: "", logoutRedirectLink: ""},
    nodes: [{index: 1, lnNode: $name, lnImplementation: "CLN",
      authentication: {runePath: "/cln/rtl.rune"},
      settings: {userPersona: "OPERATOR", themeMode: "NIGHT", themeColor: "PURPLE", channelBackupPath: "/config/backup",
        logLevel: "ERROR", lnServerUrl: "https://127.0.0.1:3010", fiatConversion: false, unannouncedChannels: false}}]
  }' > $DATA/rtl/config/RTL-Config.json)
fi

(umask 077; printf 'RTL_IMAGE=%s\n' "$RTL_IMAGE" > $APPCONF/rtl/.env)

echo "rtl installed. Start it with: raitaro app start rtl"
echo "login password: sudo raitaro secret show rtl-password"
