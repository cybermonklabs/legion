#!/usr/bin/env bash
# run.sh <package> <changes> <seed> <parts>: records the tests of a package of this checkout once, then
# lets <parts> copies of mutate look for a wrong keep, each in a worktree of its own, and sums up.
# The package is a directory from the repository's root, such as ./packages/envoy/internal/cistore.
set -euo pipefail
package=$1 changes=$2 seed=$3 parts=$4
root=$(git rev-parse --show-toplevel)
work=$(mktemp -d)
mkdir -p "$work/bin" "$work/out"
(cd "$root/tools" && go build -o "$work/bin/" ./incremental/gotests ./incremental/gotests/mutate ./reusego/rewrite)
for i in $(seq 0 $((parts - 1))); do
  git -C "$root" worktree add --quiet --detach "$work/tree$i" HEAD
done
trap 'for i in $(seq 0 $((parts - 1))); do git -C "$root" worktree remove --force "$work/tree$i" || true; done; rm -rf "$work"' EXIT

python3 - "$work" "$package" <<'PY'
import json, os, subprocess, sys
work, package = sys.argv[1:]
plug = subprocess.Popen([f"{work}/bin/gotests", "-rewrite", f"{work}/bin/rewrite", "-keep", f"{work}/keep", "-marks", f"{work}/kept", package],
                        cwd=f"{work}/tree0", stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=open(f"{work}/record.log", "w"), text=True)
def say(what):
    plug.stdin.write(json.dumps(what) + "\n"); plug.stdin.flush()
def hear():
    line = json.loads(plug.stdout.readline())
    if isinstance(line, dict) and "failed" in line: sys.exit(line["failed"])
    return line
hear()
say({"answer": {"asker": None, "questions": [{"units": None}], "values": []}})
units = [u["unit"] for u in hear()["answers"][0]["value"] if " Example" not in u["unit"]]
say({"run": {"units": units, "jobs": 1}})
ends, complete = {}, {}
while (line := hear()) != "done":
    if "ran" in line:
        r = line["ran"]
        ends[r["ended"]] = ends.get(r["ended"], 0) + 1
        complete[str(r["complete"])[:60]] = complete.get(str(r["complete"])[:60], 0) + 1
plug.stdin.close()
print("recorded", len(units), "tests:", ends, complete, flush=True)
if set(ends) != {"done"}: sys.exit("a test of the unchanged tree has no pass, so nothing can be compared")
PY
marks=$(dirname "$(ls "$work"/kept/1/marks-*/*.jsonl)")
pids=()
for i in $(seq 0 $((parts - 1))); do
  "$work/bin/mutate" -tree "$work/tree$i" -package "$package" -marks "$marks" -store "$work/keep" \
    -seed "$seed" -n "$changes" -part "$i/$parts" -out "$work/out/$i.jsonl" >"$work/out/$i.log" 2>&1 &
  pids+=($!)
done
code=0
for pid in "${pids[@]}"; do wait "$pid" || code=1; done
grep -h 'places for' "$work/out/0.log" || true
[ $code = 0 ] || { tail -n 5 "$work"/out/*.log; exit 1; }
python3 - "$work"/out/*.jsonl <<'PY'
import collections, json, sys
rows = [json.loads(l) for f in sys.argv[1:] for l in open(f)]
made = [r for r in rows if not r.get("skipped")]
print(f"{'change':58} made bite  kept-tests-run  of them testkeys runs  wrong keeps")
total = collections.Counter()
for kind in sorted({r["change"] for r in rows}) + [None]:
    some = [r for r in made if kind in (None, r["change"])]
    print(f"{kind or 'all':58} {len(some):4} {sum(r['bites'] for r in some):4} {sum(r['kept'] for r in some):15} {sum(r['kept_and_testkeys_runs'] for r in some):23} {sum(len(r.get('wrong_keeps') or []) for r in some):12}")
print("not made:", dict(collections.Counter(r["skipped"].split(":")[0] for r in rows if r.get("skipped"))))
for r in made:
    print(json.dumps(r))
PY
