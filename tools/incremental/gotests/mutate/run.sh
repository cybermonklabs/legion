#!/usr/bin/env bash
# run.sh <package> <changes> <seed> <parts> [-together] [-bites]: records the tests of a package of this checkout once, then
# lets <parts> copies of mutate look for a wrong keep, each in a worktree of its own, and sums up.
# The package is a directory from the repository's root, such as ./packages/envoy/internal/cistore. TOOLS
# names the directory of this program's module, where the checkout is of another project.
set -euo pipefail
package=$1 changes=$2 seed=$3 parts=$4
shift 4
together='' bites=''
for flag; do
  case $flag in
    -together) together=$flag ;;
    -bites) bites=$flag ;;
    *) echo "run.sh: $flag is no flag" >&2; exit 2 ;;
  esac
done
root=$(git rev-parse --show-toplevel)
work=$(mktemp -d)
mkdir -p "$work/bin" "$work/out"
(cd "${TOOLS:-$root/tools}" && go build -o "$work/bin/" ./incremental/gotests ./incremental/gotests/mutate ./reusego/rewrite)
for i in $(seq 0 $((parts - 1))); do
  git -C "$root" worktree add --quiet --detach "$work/tree$i" HEAD
done
trap 'for i in $(seq 0 $((parts - 1))); do git -C "$root" worktree remove --force "$work/tree$i" || true; done; rm -rf "$work"' EXIT

python3 - "$work" "$package" "$together" <<'PY'
import json, os, subprocess, sys
work, package, together = sys.argv[1:]
plug = subprocess.Popen([f"{work}/bin/gotests", "-rewrite", f"{work}/bin/rewrite", "-keep", f"{work}/keep", "-marks", f"{work}/kept", "-watched", *([together] if together else []), package],
                        cwd=f"{work}/tree0", stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=open(f"{work}/record.log", "w"), text=True)
def say(what):
    plug.stdin.write(json.dumps(what) + "\n"); plug.stdin.flush()
def hear():
    line = json.loads(plug.stdout.readline())
    if "failed" in line: sys.exit(line["failed"])
    return line
def ask(q, values=()):
    say({"answer": {"asker": None, "questions": [q], "values": list(values)}})
    a = hear()["answers"][0]
    if isinstance(a, dict) and "first" in a:
        return ask(q, [{"question": n, "value": ask(n)} for n in a["first"]])
    return a["value"]
hear()
units = [u["unit"] for u in ask({"units": None}) if " Example" not in u["unit"]]
say({"run": {"id": 0, "units": [{"unit": u} for u in units]}})
ends, complete = {}, {}
while "done" not in (line := hear()):
    if "ran" in line:
        r = line["ran"]
        ends[r["ended"]] = ends.get(r["ended"], 0) + 1
        complete[str(r["complete"])[:60]] = complete.get(str(r["complete"])[:60], 0) + 1
plug.stdin.close()
print("recorded", len(units), "tests:", ends, complete, flush=True)
if set(ends) != {"done"}: sys.exit("a test of the unchanged tree has no pass, so nothing can be compared")
PY
marks=$work/marks
mkdir "$marks"
for file in "$work"/kept/1/marks-*/*.jsonl; do
  cp "$file" "$marks/$(basename "$(dirname "$file")")-$(basename "$file")"
done
pids=()
for i in $(seq 0 $((parts - 1))); do
  "$work/bin/mutate" -tree "$work/tree$i" -package "$package" -marks "$marks" ${together:+"$together"} ${bites:+"$bites"} -store "$work/keep" \
    -seed "$seed" -n "$changes" -part "$i/$parts" -out "$work/out/$i.jsonl" >"$work/out/$i.log" 2>&1 &
  pids+=($!)
done
# Each change as it is made, for a person who follows a long run, and so that a time limit loses none.
touch "$work/rows.before"
(while sleep 60; do
  cat "$work"/out/*.jsonl | grep -v '"skipped"' | sort -u >"$work/rows.now" || true
  comm -13 "$work/rows.before" "$work/rows.now"
  mv "$work/rows.now" "$work/rows.before"
done) &
follower=$!
code=0
for pid in "${pids[@]}"; do wait "$pid" || code=1; done
pkill -P $follower || true
kill $follower || true
grep -h 'places for' "$work/out/0.log" || true
[ $code = 0 ] || tail -n 5 "$work"/out/*.log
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
exit $code
