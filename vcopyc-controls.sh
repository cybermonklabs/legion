#!/usr/bin/env bash
# vcopyc-controls.sh <CRnn>:<control name> ...: for each pair, at this checkout, apply
# packages/envoy/internal/fanout/controls/<name>.patch, show git diff --stat, run the lowest test its
# header names (each header's `go -C packages/envoy test ...` line), run TestMarksVCopy15<CRnn> as a
# record run under CASE_TIMEOUT (default 12m), and reverse the patch. Scratch only (VCopyC).
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
for pair in "$@"; do
  case=${pair%%:*}
  name=${pair#*:}
  patch=packages/envoy/internal/fanout/controls/$name.patch
  echo "=== CONTROL $name on TestMarksVCopy15$case"
  if ! git apply --check "$patch"; then
    echo "=== CONTROL $name: git apply --check failed"
    continue
  fi
  git apply "$patch" && echo "=== CONTROL $name: git apply $patch"
  git diff --stat
  lowest=$(grep -m1 '^  go -C packages/envoy test' "$patch" | sed 's/^  //')
  if [[ -n $lowest ]]; then
    echo "=== CONTROL $name: lowest test: $lowest"
    timeout 900 bash -c "$lowest -v" 2>&1 | grep -a -E -e '^(--- |=== RUN|ok |FAIL|panic:)|_test.go:[0-9]+:' | grep -v -- '--- PASS'
  fi
  echo "=== CONTROL $name: case TestMarksVCopy15$case"
  go -C packages/envoy test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout "${CASE_TIMEOUT:-12m}" -run "^TestMarksVCopy15${case}\$" ./internal/fanout/markcheck 2>&1 | grep -a -E -e '^(--- |=== RUN|ok |FAIL|panic:)|_test.go:[0-9]+:'
  git apply -R "$patch" && echo "=== CONTROL $name: git apply -R $patch"
done
