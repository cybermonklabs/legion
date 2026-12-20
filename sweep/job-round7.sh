#!/usr/bin/env bash
# sweep/job-round7.sh: the round-seven checks and delivery sweep in one Job, at the repository root,
# with the base tree in RT_SECOND_ROOT: the checks the batch reaches, then the generator matrix of
# sweep/run-round5.py against the base. Everything goes under /work/out, which the runner stores.
set -uo pipefail
root=$(pwd)
second=${RT_SECOND_ROOT:?the base tree}
out=/work/out
mkdir -p "$out"
echo "candidate $(git -C "$root" rev-parse HEAD), base $(git -C "$second" rev-parse HEAD)"
bun install --frozen-lockfile > "$out/install.log" 2>&1 || { tail -20 "$out/install.log"; exit 1; }
(cd "$second" && bun install --frozen-lockfile) > "$out/second-install.log" 2>&1 || {
  tail -20 "$out/second-install.log"
  exit 1
}
(
  set -e
  cd "$root/packages/proof-editor"
  bunx tsc --noEmit -p .
  bunx biome check --diagnostic-level=warn src/answer-series.ts src/transport.ts \
    tests/answer-series.test.ts tests/answer-start.test.ts tests/structural-carry-collab.test.ts
  bun scripts/check-copies.ts
  bun "$root/scripts/semantic-line-breaks.ts" ARCHITECTURE.md
  bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    tests/answer-series.test.ts tests/answer-start.test.ts tests/structural-carry.test.ts \
    tests/carried-origin.test.ts tests/shared-undo.test.ts tests/promotion-yield.test.ts \
    tests/pending-sync.test.ts tests/parked-updates.test.ts tests/structural-carry-cost.test.ts \
    tests/refusal-trace.test.ts tests/structural-carry-collab.test.ts tests/patched-dependencies.test.ts
) > "$out/checks.log" 2>&1
checks=$?
echo "reached checks: exit $checks"
grep -E '^[[:space:]]*[0-9]+ (pass|fail)$|^(Checked |error:|FAIL|\(fail\))' "$out/checks.log" | head -40
[ "$checks" = 0 ] || exit "$checks"
python3 sweep/make-gen-measure-r5.py "$root" || exit 1
python3 sweep/make-gen-measure-r5.py "$second" || exit 1
start=$(date +%s)
python3 sweep/run-round5.py --root "$root" --base "$second" --out "$out/sweep" --parallel 8 \
  > "$out/sweep.log" 2>&1
sweep=$?
echo "sweep: exit $sweep in $(($(date +%s) - start)) s"
grep -E '^(MATRIX|Traceback|RuntimeError|ValueError|ROUND5_SWEEP_COMPLETE)' "$out/sweep.log"
tail -5 "$out/sweep.log"
[ "$sweep" = 0 ]
