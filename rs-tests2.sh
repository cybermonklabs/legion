#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
OUT=/legion/scratch/tmp/rs-tests-raw
mkdir -p "$OUT"
cd /legion/scratch/tmp/ws-rs || exit 2
F=packages/envoy/internal/fanout
run() {
  local name=$1 pkg=$2 tests=$3
  local raw="$OUT/$(echo "$name" | tr '/#' '__').log"
  echo "### $name: $tests"
  flock -o -w 3600 "$LOCK" go -C packages/envoy test -tags natslive -count=1 -timeout 1500s -v -run "^(${tests})\$" "./$pkg/" > "$raw" 2>&1
  echo "exit $? raw $raw"
  grep -E '^(\s*--- (PASS|FAIL)|PASS$|FAIL|ok |panic)|_test\.go:[0-9]+:' "$raw" | head -60
}
group() {
  local pkg=$1 file=$2 size=$3
  local names
  names=$(grep -o '^func Test[A-Za-z0-9_]*' "$F/$file" | sed 's/^func //')
  local chunk=() n=0
  for t in $names; do
    chunk+=("$t")
    if [ ${#chunk[@]} -ge "$size" ]; then
      n=$((n+1)); run "$file#$n" "$pkg" "$(IFS='|'; echo "${chunk[*]}")"; chunk=()
    fi
  done
  if [ ${#chunk[@]} -gt 0 ]; then
    n=$((n+1)); run "$file#$n" "$pkg" "$(IFS='|'; echo "${chunk[*]}")"
  fi
}
for spec in "$@"; do
  group ${spec//:/ }
done
echo "### done"
