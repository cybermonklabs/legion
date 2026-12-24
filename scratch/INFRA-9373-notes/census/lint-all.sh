#!/usr/bin/env bash
# lint-all.sh <out-file>: runs each package under packages/envoy/internal/lint through the build
# slot, one at a time, and writes each package's result line and its failing tests to out-file.
out=${1:?out file}
: >"$out"
cd /legion/workspaces/cybermonklabs/legion/infra-9373/packages/envoy || exit 2
for pkg in $(go list ./internal/lint/...); do
  log=$(mktemp)
  /legion/scratch/tmp/impl/slot.sh env GOFLAGS=-p=2 go -C /legion/workspaces/cybermonklabs/legion/infra-9373/packages/envoy test -count=1 "$pkg" >"$log" 2>&1
  status=$?
  {
    echo "== $pkg exit=$status"
    grep -E '^(--- FAIL|ok |FAIL|panic)' "$log"
    if [[ $status -ne 0 ]]; then grep -E '^\s+\S+_test\.go:[0-9]+:' "$log" | head -40; fi
  } >>"$out"
  rm -f "$log"
done
echo "== done" >>"$out"
