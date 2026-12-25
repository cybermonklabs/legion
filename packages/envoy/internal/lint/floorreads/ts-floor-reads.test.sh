#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
[ "$#" -gt 0 ] || { echo 'usage: ts-floor-reads.test.sh <src directory>...' >&2; exit 2; }
pattern='next_by_subj|start_time'

sources() {
  find "$1" -type f \( -name '*.ts' -o -name '*.tsx' \) \
    ! -name '*.test.ts' ! -name '*.test.tsx' ! -path '*/__tests__/*' | sort
}

reads() {
  [ "$#" -gt 0 ] || return 0
  local status=0
  grep -n -H -E "$pattern" -- "$@" || status=$?
  [ "$status" -le 1 ]
}

control=$(mktemp -d "${TEST_TMPDIR:-/tmp}/ts-floor-reads.XXXXXX")
read_line='const stored = await streams.getMessage("ENVOY_NOTIFICATIONS", { seq, next_by_subj: subject });'
mkdir -p "$control/src/nested" "$control/src/__tests__"
printf 'export const first = 1;\n%s\n' "$read_line" > "$control/src/nested/read.ts"
printf '%s\n' 'const body = { start_time: since, no_hdr: true };' > "$control/src/read.tsx"
printf '%s\n' 'const body = { seq, last_by_subj: subject };' > "$control/src/last.ts"
printf '%s\n' "$read_line" > "$control/src/read.test.ts"
printf '%s\n' "$read_line" > "$control/src/read.test.tsx"
printf '%s\n' "$read_line" > "$control/src/__tests__/read.ts"
mapfile -t planted < <(sources "$control/src")
found=$(reads "${planted[@]}" | cut -d: -f1,2 | sed "s|^$control/||")
want=$'src/nested/read.ts:2\nsrc/read.tsx:1'
if [ "$found" != "$want" ]; then
  printf 'FAIL: in a planted tree the scan found\n%s\nwant\n%s\nso it cannot be trusted to see a read in the real trees\n' "${found:-(nothing)}" "$want"
  exit 1
fi
echo "control: the scan finds the two planted reads and skips last_by_subj, *.test.ts, *.test.tsx and __tests__/"

unknown=0 total=0 findings=''
for root in "$@"; do
  if [ ! -d "$root" ]; then
    echo "UNKNOWN: $root is not here, so none of its sources were read"
    unknown=1
    continue
  fi
  mapfile -t files < <(sources "$root")
  if [ "${#files[@]}" -eq 0 ]; then
    echo "UNKNOWN: $root holds no TypeScript source to read"
    unknown=1
    continue
  fi
  echo "$root: ${#files[@]} files"
  matched=$(reads "${files[@]}")
  [ -z "$matched" ] || findings+="$matched"$'\n'
  total=$((total + ${#files[@]}))
done
echo "scanned $total files under $# src directories"

if [ -n "$findings" ]; then
  printf '%s' "$findings"
  echo 'FAIL: each line above names next_by_subj or start_time. A stored-message read by subject goes through the floored reader in Go, (*bus.Client).NextStoredMessageAbove in packages/envoy/internal/bus: for such a read the server walks every block from its start to the next match under the stream'\''s read lock, and every publish waits behind it.'
fi
[ "$unknown" -eq 0 ] && [ -z "$findings" ]
