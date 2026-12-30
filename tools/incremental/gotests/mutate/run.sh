#!/usr/bin/env bash
# run.sh <engine> <package> <changes> <seed> <parts> [-bites]: lets <parts> copies of mutate look for a test that the
# engine keeps wrongly, each in a worktree of its own of this checkout, and sums up.
# <engine> is the program incremental-engine. The package is a directory from the repository's root, such as
# ./packages/envoy/internal/cistore. TOOLS names the directory of this program's module, where the checkout is of another
# project.
set -euo pipefail
engine=$(realpath "$1") package=$2 changes=$3 seed=$4 parts=$5
shift 5
root=$(git rev-parse --show-toplevel)
work=$(mktemp -d)
mkdir -p "$work/bin" "$work/out"
cp "$engine" "$work/bin/incremental-engine"
(cd "${TOOLS:-$root/tools}" && go build -o "$work/bin/" ./incremental/gotests ./incremental/gotests/mutate ./reusego/rewrite)
for i in $(seq 0 $((parts - 1))); do
  git -C "$root" worktree add --quiet --detach "$work/tree$i" HEAD
done
trap 'for i in $(seq 0 $((parts - 1))); do git -C "$root" worktree remove --force "$work/tree$i" || true; done; rm -rf "$work"' EXIT
pids=()
for i in $(seq 0 $((parts - 1))); do
  "$work/bin/mutate" -bin "$work/bin" -tree "$work/tree$i" -package "$package" "$@" \
    -seed "$seed" -n "$changes" -part "$i/$parts" -out "$work/out/$i.jsonl" >"$work/out/$i.log" 2>&1 &
  pids+=($!)
done
# Each change as it is made, for a person who follows a long run, and so that a time limit loses none.
touch "$work/rows.before"
(while sleep 60; do
  cat "$work"/out/*.jsonl 2>/dev/null | grep -v '"skipped"' | sort -u >"$work/rows.now" || true
  comm -13 "$work/rows.before" "$work/rows.now"
  mv "$work/rows.now" "$work/rows.before"
done) &
follower=$!
code=0
for pid in "${pids[@]}"; do wait "$pid" || code=1; done
pkill -P $follower || true
kill $follower || true
grep -h 'recorded:\|not kept:\|places for' "$work/out/0.log" || true
[ $code = 0 ] || tail -n 5 "$work"/out/*.log
python3 - "$work"/out/*.jsonl <<'PY'
import collections, json, sys
rows = [json.loads(l) for f in sys.argv[1:] for l in open(f)]
made = [r for r in rows if not r.get("skipped")]
def wrong(rows, named):
    return sum(w["named"] == named for r in rows for w in r.get("wrong_keeps") or [])
print(f"{'change':58} made bite  kept-tests-run  of them testkeys runs  wrong: named  silent  flaky")
for kind in sorted({r["change"] for r in rows}) + [None]:
    some = [r for r in made if kind in (None, r["change"])]
    print(f"{kind or 'all':58} {len(some):4} {sum(r['bites'] for r in some):4} {sum(r['kept'] for r in some):15} {sum(r['kept_and_testkeys_runs'] for r in some):23} {wrong(some, True):13} {wrong(some, False):7} {sum(len(r.get('flaky') or []) for r in some):6}")
print("not made:", dict(collections.Counter(r["skipped"].split(":")[0] for r in rows if r.get("skipped"))))
for r in made:
    print(json.dumps(r))
PY
exit $code
