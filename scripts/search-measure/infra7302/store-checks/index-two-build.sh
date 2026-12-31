#!/usr/bin/env bash
set -uo pipefail
[[ $# == 3 && $1 =~ ^[0-9a-f]{40}$ && $2 =~ ^[0-9a-f]{40}$ && $3 =~ ^[0-9a-f]{40}$ ]] || {
  printf 'usage: index-two-build.sh <head> <merge base> <main used for merge base>\n' >&2; exit 64;
}
head=$1 base=$2 main=$3
tree=${RT_SECOND_ROOT:?the runner must use --second-ref HEAD_REF}
out=/work/out/store-checks-index-two-build
work=$(mktemp -d /work/tmp/store-checks-index.XXXXXX) || exit 2
source "$(dirname "${BASH_SOURCE[0]}")/common.sh" || exit 2
mkdir -p "$out/runs" "$out/mutations" || exit 2
[[ ! -e $out/steps.tsv ]] || { printf 'refusing to replace prior two-build evidence\n' >&2; exit 2; }
export head tree out work GOFLAGS=-p=2 GOMAXPROCS=2
helper=$here/../cb-totals/local-mutation.sh
[[ -f $helper ]] || exit 2
audit_step identity identity || exit 2
fetch_depth=()
[[ $(git -C "$tree" rev-parse --is-shallow-repository) != true ]] || fetch_depth=(--unshallow)
audit_step base-fetch git -C "$tree" fetch --no-tags "${fetch_depth[@]}" origin "$base" "$main" || exit 2
found=$(git -C "$tree" merge-base "$head" "$main") || exit 2
printf 'head %s\nmain %s\nmerge base %s\nexpected base %s\n' "$head" "$main" "$found" "$base" >"$out/base-identity.txt"
[[ $found == "$base" ]] || exit 2
audit_step base-archive git -C "$tree" archive --format=tar --output="$work/base.tar" "$base" || exit 2
mkdir -p "$work/base-source" || exit 2
audit_step base-unpack tar -xf "$work/base.tar" -C "$work/base-source" || exit 2
audit_step base-install bash -c 'cd "$1" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts' _ "$work/base-source" || exit 2
audit_step base-node-modules bash -o pipefail -c 'cd "$1" && find . -name node_modules -type d -prune -print0 | tar --null -cf "$2" -T -' _ "$work/base-source" "$work/base-node-modules.tar" || exit 2
audit_step base-build bash "$tree/packages/envoy/scripts/build-dispatch-build.sh" --commit "$base" \
  --archive "$work/base.tar" --node-modules "$work/base-node-modules.tar" --out "$work/base-build" --receipt "$out/base-build.receipt" || exit 2
audit_step head-install bash -c 'cd "$1" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts' _ "$tree" || exit 2
audit_step positive bash "$here/index-case.sh" positive "$base" "$work/base-build" "$out/runs/positive"
for mode in ${SWAP_CONTROLS:-}; do
  audit_step "index-$mode" bash "$helper" "$tree" "$head" "$here/index-$mode.patch" "$out/mutations/index-$mode" -- \
    bash "$here/index-case.sh" "$mode" "$base" "$work/base-build" "$out/runs/index-$mode"
  [[ -f $out/mutations/index-$mode/restore.exit && $(<"$out/mutations/index-$mode/restore.exit") == 0 ]] || break
done
audit_step final-identity identity
python3 "$here/evidence.py" index-summary "$out" "$head" "$base"
