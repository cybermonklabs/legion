#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf 'overlay.sh: %s\n' "$*" >&2
  exit 2
}

[ "$#" -eq 3 ] || refuse 'usage: overlay.sh REPOSITORY HELPER OUTPUT'
root=$(cd "$1" && pwd -P) || refuse "$1 is no directory"
helper=$2
output=$3
[[ $helper =~ ^/[A-Za-z0-9._/-]+$ ]] || refuse "$helper is not an absolute path of letters, digits and . _ / - alone"
[ -f "$helper" ] && [ -x "$helper" ] || refuse "$helper is not an executable file"
[ ! -e "$output" ] && [ ! -L "$output" ] || refuse "$output is already there; give a directory of its own"
source=$root/packages/daemon/internal/leakguard/prepush_kit_test.go
line='const prepushTrustPrefix = "if [ -n \"${" + prepushTrustPath + ":-}\" ]; then\n" +'
count=$(grep -cxF -- "$line" "$source" || :)
[ "$count" = 1 ] || refuse "$source holds prepushTrustPrefix's line $line ${count:-0} times, not once"
changed='const prepushTrustPrefix = "'"$helper"' || exit \"$?\"\n" + "if [ -n \"${" + prepushTrustPath + ":-}\" ]; then\n" +'
mkdir -p "$output"
output=$(cd "$output" && pwd -P)
cp "$source" "$output/original.go.txt"
LINE=$line CHANGED=$changed awk '$0 == ENVIRON["LINE"] { print ENVIRON["CHANGED"]; next } { print }' \
  "$source" >"$output/prepush_kit_test.go"
jq -n --arg from "$source" --arg to "$output/prepush_kit_test.go" '{Replace: {($from): $to}}' >"$output/overlay.json"
echo "overlay.sh: $output/prepush_kit_test.go runs $helper in the pre-push hook before the leak guard reads its update lines"
