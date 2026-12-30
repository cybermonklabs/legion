#!/usr/bin/env bash
# One short call for each state on any processor: does everything compile, and does the sampler answer?
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd); bad=0
for where in "$root" "$root/zz-first-state"; do
  (cd "$where/packages/envoy" && go vet -tags testhooks ./internal/dispatch/api/tests/documents) || { echo "BAD: vet in $where"; bad=1; }
  start=$SECONDS
  bash "$where/packages/envoy/scripts/edit-time.sh" any blocks 1 list-beside > /work/out/trial.log 2>&1; code=$?
  [[ $code == [03] ]] || { echo "BAD: the call in $where ended with $code"; bad=1; tail -n 40 /work/out/trial.log | cut -c1-400; }
  echo "$where: $((SECONDS - start)) s, $(grep -c '^EDIT' /work/out/trial.log) edits, $(grep -c '^WAITS hold' /work/out/trial.log) with waits"
  grep -E '^(CONTROL|WAITS|SLOW|EDIT)' /work/out/trial.log | cut -c1-420 | head -n 60
  grep -E '^(EMPTIED|SHAPE|MEDIAN|NOT-JUDGED|ROWS)' /work/out/trial.log | cut -c1-300 | head -n 40
  ! grep -q 'WAITS FAILED' /work/out/trial.log || bad=1
  grep -qE '^WAITS hold.*[1-9][0-9]* samples' /work/out/trial.log || { echo "BAD: no samples in $where"; bad=1; }
done
echo "TRIAL done, bad=$bad"; exit $bad
