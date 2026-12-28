#!/usr/bin/env bash
set -euo pipefail
source "$1/common.sh" "$1"
limit=30000

build() {
  local label=$1 rev=$2 destination=$3
  /work/bin/rt-npm-cache bun install --frozen-lockfile | tee "$out/$label-install.log"
  (
    cd packages/dispatch
    bun run build:contracts
    env -u DISPATCH_TEST_HOOKS DISPATCH_BUILD="$rev" bun run build:web -- --manifest --outDir "$destination"
  ) 2>&1 | tee "$out/$label-build.log"
}

entry_file() {
  local directory=$1 manifest="$1/.vite/manifest.json" entry
  entry=$(jq -er '."index.html" | select(.isEntry == true) | .file | select(type == "string" and test("^assets/[^/]+\\.js$"))' "$manifest") || {
    printf 'ENTRY_MISSING manifest=%s\n' "$manifest" >&2
    return 20
  }
  if [[ ! -s "$directory/$entry" ]]; then
    printf 'ENTRY_MISSING path=%s\n' "$entry" >&2
    return 20
  fi
  printf '%s\n' "$directory/$entry"
}

measure() {
  local dir=$1 path raw zipped digest
  path=$(entry_file "$dir") || return $?
  raw=$(wc -c < "$path") || return $?
  zipped=$(gzip -9 -n -c "$path" | wc -c) || return $?
  digest=$(sha256sum "$path") || return $?
  printf '%s\t%s\t%s\t%s\n' "${path##*/}" "$raw" "$zipped" "${digest%% *}"
}

compare() {
  local before=$1 after=$2 growth=$(( $2 - $1 ))
  printf 'ENTRY_GROWTH baseline=%s candidate=%s delta=%s limit=%s\n' "$before" "$after" "$growth" "$limit"
  if (( growth > limit )); then
    printf 'ENTRY_GROWTH_EXCEEDED delta=%s limit=%s\n' "$growth" "$limit" >&2
    return 21
  fi
}

build main "$base" "$stage/main-dist"
main_entry=$(entry_file "$stage/main-dist")
cp "$stage/main-dist/.vite/manifest.json" "$out/main-manifest.json"
mkdir -p "$stage/control/.vite" "$stage/control/assets"
cp "$out/main-manifest.json" "$stage/control/.vite/manifest.json"
status=0
measure "$stage/control" > "$out/missing.txt" 2>&1 || status=$?
test "$status" -eq 20
grep -F ENTRY_MISSING "$out/missing.txt"
cp "$main_entry" "$stage/control/assets/"
python3 - "$stage/control/assets/${main_entry##*/}" <<'PY'
import base64
import random
import sys
with open(sys.argv[1], 'ab') as entry:
    entry.write(b'\n/* ' + base64.b64encode(random.Random(8370).randbytes(50000)) + b' */\n')
PY
main_amount=$(measure "$stage/main-dist")
control_amount=$(measure "$stage/control")
IFS=$'\t' read -r _ _ compressed_main _ <<< "$main_amount"
IFS=$'\t' read -r _ _ compressed_control _ <<< "$control_amount"
status=0
compare "$compressed_main" "$compressed_control" > "$out/oversize.txt" 2>&1 || status=$?
test "$status" -eq 21
grep -F ENTRY_GROWTH_EXCEEDED "$out/oversize.txt"
apply_candidate
build candidate "$candidate" "$stage/candidate-dist"
cp "$stage/candidate-dist/.vite/manifest.json" "$out/candidate-manifest.json"
candidate_amount=$(measure "$stage/candidate-dist")
IFS=$'\t' read -r _ _ compressed_candidate _ <<< "$candidate_amount"
printf 'role\tentry\traw_bytes\tgzip9_bytes\tsha256\nmain\t%s\noversize\t%s\ncandidate\t%s\n' "$main_amount" "$control_amount" "$candidate_amount" | tee "$out/entry.tsv"
check_candidate_unchanged
compare "$compressed_main" "$compressed_candidate" | tee "$out/growth.txt"
