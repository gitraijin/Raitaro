#!/usr/bin/env bash
# Checks packages of the store:
#   scripts/check-store.sh [ID...]          these, or all
#   scripts/check-store.sh --since COMMIT   those that changed, and that their version was raised
set -euo pipefail
cd "$(dirname "$0")/.."
bad=0
say() { echo "$1: $2" >&2; bad=1; wrong=1; }
field() { sed -n "s/^$1: *//p" | head -1; }

since=
if [[ ${1:-} == --since ]]; then
  since=$(git merge-base "${2:?commit}" HEAD)
  mapfile -t ids < <(git diff --name-only "$since" HEAD -- store | cut -d/ -f2 | sort -u)
else
  ids=("$@")
  ((${#ids[@]})) || ids=($(ls store))
fi

tool=$(mktemp -d); trap 'rm -rf "$tool"' EXIT
(cd node && go build -o "$tool/raitaro" ./cmd/raitaro)

for id in "${ids[@]}"; do
  wrong=0
  dir=store/$id
  if [[ ! -d $dir ]]; then
    [[ $since ]] && echo "$id: taken out" || say "$id" "there is no folder $dir"
    continue
  fi
  if ! out=$("$tool/raitaro" app check "$dir" 2>&1); then say "$id" "$out"; continue; fi
  [[ $(field id <"$dir/app.yml") == "$id" ]] || say "$id" "the folder has to be called like the id in app.yml"
  [[ ! -d apps/$id ]] || say "$id" "an app of the image has this id"
  if [[ ! -s $dir/icon.svg ]]; then say "$id" "icon.svg is missing"
  elif (($(stat -c %s "$dir/icon.svg") > 200000)); then say "$id" "icon.svg is larger than 200 KB"
  elif grep -qiE '<script|<foreignObject|\son[a-z]+=|href="https?:' "$dir/icon.svg"; then say "$id" "icon.svg may only draw: no scripts, no links"; fi
  if [[ $since ]] && old=$(git show "$since:$dir/app.yml" 2>/dev/null | field version); [[ $since && $old ]]; then
    new=$(field version <"$dir/app.yml")
    [[ $new != "$old" && $(printf '%s\n%s\n' "$old" "$new" | sort -V | tail -1) == "$new" ]] ||
      say "$id" "version $new is not higher than $old"
  fi
  ((wrong)) || echo "$id: fine"
done

# Two apps on one port cannot be installed together.
while read -r port; do
  say "port $port" "used by $(grep -lE "port: $port\b" store/*/app.yml apps/*/app.yml | cut -d/ -f2 | paste -sd' ')"
done < <(for f in store/*/app.yml apps/*/app.yml; do grep -oE '\{ *port: *[0-9]+' "$f" | grep -oE '[0-9]+' | sort -u; done | sort | uniq -d)
exit $bad
