#!/usr/bin/env bash
# people-ends-live-fault.sh RUN FAULT...: the live tests RUN of cmd/cipherd under each fault, which has to fail them
set -uo pipefail
export GOMAXPROCS=8
run=$1; shift
for fault in "$@"; do
  patch=$(find packages/envoy -name "$fault.patch")
  git apply "$patch" || exit 1
  go -C packages/envoy test -tags testhooks -count=1 -timeout 6m -run "$run" ./cmd/cipherd > "$TMPDIR/live.log" 2>&1; rc=$?
  printf 'LIVE %s exit %d\n' "$fault" "$rc"
  grep -E '^\s*--- FAIL|_test\.go:[0-9]+: |build failed|panic' "$TMPDIR/live.log" | grep -vE '_test\.go:[0-9]+: [>{(<]' | cut -c1-300 | head -12
  git apply -R "$patch" || exit 1
done
