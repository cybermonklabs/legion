#!/usr/bin/env bash
# sweep/job-head.sh: the delivery sweep of sweep/job-round7.sh alone, at the repository root, with
# the base tree in RT_SECOND_ROOT: the generator matrix of sweep/run-round5.py against the base,
# then compare-r5.py's question-1 and saw figures. Everything goes under /work/out, which the
# runner stores.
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
python3 sweep/make-gen-measure-r5.py "$root" || exit 1
python3 sweep/make-gen-measure-r5.py "$second" || exit 1
start=$(date +%s)
python3 sweep/run-round5.py --root "$root" --base "$second" --out "$out/sweep" --parallel 8 \
  > "$out/sweep.log" 2>&1
sweep=$?
echo "sweep: exit $sweep in $(($(date +%s) - start)) s"
grep -E '^(MATRIX|MOVED|Traceback|RuntimeError|ValueError|ROUND5_SWEEP_COMPLETE)' "$out/sweep.log"
tail -5 "$out/sweep.log"
[ "$sweep" = 0 ]
