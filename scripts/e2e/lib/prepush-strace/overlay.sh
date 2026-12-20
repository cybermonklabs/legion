#!/usr/bin/env bash
# The control-only `go test -overlay` of the leak guard's push tests
# (scripts/e2e/docs/prepush-strace-helpers.md):
#   bash overlay.sh REPOSITORY HELPER OUTPUT
# writes OUTPUT/prepush_kit_test.go, REPOSITORY's packages/daemon/internal/leakguard/prepush_kit_test.go
# with one line changed, OUTPUT/original.go.txt, the file it was made from, and OUTPUT/overlay.json,
# which puts the copy in the original's place. The changed line is prepushCheck, the shared leak
# check both pushes of a case run: it runs HELPER, the disposable helper, before the `cat` that
# appends git's update lines, and ends the check with the helper's status where the helper fails,
# so a helper that failed fails the push rather than passing unseen. Every other line is the
# checkout's own, so the case and its assertions are unchanged. HELPER is written into the check's
# shell and into a Go string unquoted, so its path may hold only letters, digits and . _ / -.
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
line='const prepushCheck = "cat >>\"$" + prepushCheckLog + "\"\n"'
count=$(grep -cxF -- "$line" "$source" || :)
[ "$count" = 1 ] || refuse "$source holds prepushCheck's line $line ${count:-0} times, not once"
changed='const prepushCheck = "'"$helper"' || exit \"$?\"\n" + "cat >>\"$" + prepushCheckLog + "\"\n"'
mkdir -p "$output"
output=$(cd "$output" && pwd -P)
cp "$source" "$output/original.go.txt"
LINE=$line CHANGED=$changed awk '$0 == ENVIRON["LINE"] { print ENVIRON["CHANGED"]; next } { print }' \
  "$source" >"$output/prepush_kit_test.go"
jq -n --arg from "$source" --arg to "$output/prepush_kit_test.go" '{Replace: {($from): $to}}' >"$output/overlay.json"
echo "overlay.sh: $output/prepush_kit_test.go runs $helper before the leak check reads its update lines"
