#!/usr/bin/env bash
# swap.sh: can the comparison of the 6,000 trials go red? The set first of both commits, compared as the script does it, then with the two files swapped,
# so that the base's writes stand in the place of the head. The base has more comments on wrong text, so the swapped comparison must miss that limit.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) second=${RT_SECOND_ROOT:?} out=/work/out/swap
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^), BASE $(git -C "$second" rev-parse HEAD)"
git -C "$root" diff --stat HEAD^ HEAD -- packages | tail -n 2
sed 's/^for set in first edges second; do$/for set in first; do/' "$root/packages/envoy/scripts/comment-trials.sh" >"$root/packages/envoy/scripts/one-set.sh"
[[ $(grep -c '^for set in first; do$' "$root/packages/envoy/scripts/one-set.sh") == 1 ]] || { echo 'BAD: no single set'; exit 5; }
mkdir -p "$out"
OUT=$out bash "$root/packages/envoy/scripts/one-set.sh" >"$out/straight.log" 2>&1; rc=$?
echo "RESULT the trials of the set first at the head | want exit 0, got $rc"
grep -vE '^ +(worse|better) |^\+ |^$|packages installed|postinstall' "$out/straight.log" | tail -n 28 | cut -c1-200
(cd "$root/packages/envoy/internal/dispatch/pmdoc" && bun run gen/comment-trials.ts --workers 8 "$out/first-head.json" "$out/first-base.json") >"$out/swapped.log" 2>&1; rc=$?
echo "RESULT the same files swapped | want exit 1, got $rc"
grep -vE '^ +(worse|better) ' "$out/swapped.log" | tail -n 28 | cut -c1-200
echo 'SWAP done'
