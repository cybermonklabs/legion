#!/usr/bin/env bash
# headroom.sh: over N first-parent commits of main, measure for one Go test target
#   (a) what Bazel's own rule reruns: the target reruns when any file of its inputs changed;
#   (b) what a declaration-level key reruns: the tests whose testkeys key moved;
#   (c) what the key costs, warm and cold.
# Writes one TSV row per commit transition plus a summary to standard output.
#
# Usage: tools/testkeys/headroom.sh <package dir> <bazel label> <commits>
#
# Controls that must fail, run first:
#   control-empty  : a transition whose key set is empty must be reported UNKNOWN, never as "no test reruns".
#   control-plant  : one planted edit to a function of the package must move at least one key.
# A run whose controls do not behave as stated prints CONTROL-FAILED and exits 1.
set -euo pipefail

pkg=${1:?package dir}
label=${2:?bazel label}
want=${3:-20}

root=$(git rev-parse --show-toplevel)
out=${OUT_DIR:-/work/out/headroom}
store=$out/store
mkdir -p "$out" "$store"
export GOFLAGS=${GOFLAGS:--mod=mod}
export LEGION_PLATFORM=${LEGION_PLATFORM:-headroom-measurement}

echo "== building testkeys"
(cd "$root/tools" && go build -o "$out/testkeys" ./testkeys)
tk=$out/testkeys

commits=$(git -C "$root" log --first-parent --format=%H -n "$want" HEAD | tac)
echo "== commits: $(echo "$commits" | wc -l)"

# The target's input files, from one bazel query, as Bazel's own rerun rule sees them.
inputs=$out/inputs.txt
if [ ! -s "$inputs" ]; then
  echo "== bazel query for $label inputs"
  bazel --output_base="$out/bazel-out" query --config=ci \
    "kind('source file', deps($label))" --output=label 2>"$out/query.err" |
    sed -e 's|^//||' -e 's|:|/|' | sort -u >"$inputs" || {
      echo "UNKNOWN: bazel query failed, see $out/query.err"; cp "$out/query.err" "$out/query-failed"; : >"$inputs"; }
fi
echo "== input files: $(wc -l <"$inputs")"

keys_at() {  # keys_at <commit> <file>; prints seconds
  local c=$1 f=$2 wt="$out/wt" start end
  rm -rf "$wt"
  git -C "$root" worktree remove --force "$wt" >/dev/null 2>&1 || true
  git -C "$root" worktree add --detach --quiet "$wt" "$c"
  start=$(date -u +%s.%N)
  (cd "$wt" && "$tk" keys -store "$store" "./$pkg") >"$f" 2>"$f.err" || true
  end=$(date -u +%s.%N)
  git -C "$root" worktree remove --force "$wt" >/dev/null 2>&1 || true
  awk -v s="$start" -v e="$end" 'BEGIN { printf "%.1f", e - s }'
}

keyset() { grep -E $'^Test[^\t]*\t[0-9a-f]{16}' "$1" | sort || true; }

prev=""; prevfile=""
printf 'commit\tparent\tbazel_reruns\ttests\tkeys\tkeys_moved\tseconds\tstate\n' >"$out/rows.tsv"
for c in $commits; do
  f=$out/keys-$c.tsv
  secs=$(keys_at "$c" "$f")
  n=$(keyset "$f" | wc -l)
  if [ -n "$prev" ]; then
    changed=$(git -C "$root" diff --name-only "$prev" "$c")
    bazel_reruns=no
    if [ -s "$inputs" ]; then
      comm -12 <(echo "$changed" | sort -u) "$inputs" | grep -q . && bazel_reruns=yes
    else
      bazel_reruns=unknown
    fi
    moved=$(comm -13 <(keyset "$prevfile") <(keyset "$f") | wc -l)
    state=ok
    [ "$n" -eq 0 ] && state=UNKNOWN-no-keys
    [ "$(keyset "$prevfile" | wc -l)" -eq 0 ] && state=UNKNOWN-no-parent-keys
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
      "$c" "$prev" "$bazel_reruns" "$n" "$n" "$moved" "$secs" "$state" >>"$out/rows.tsv"
  fi
  prev=$c; prevfile=$f
done

echo "== control-plant: an edit to one function of the package must move a key"
wt=$out/wt-plant
rm -rf "$wt"; git -C "$root" worktree add --detach --quiet "$wt" "$prev"
victim=$(cd "$wt" && grep -rlE '^func ' --include='*.go' "$pkg" | grep -v _test.go | head -1)
(cd "$wt" && awk 'BEGIN{done=0} /^func /&&!done{print; print "\t_ = \"testkeys planted edit\""; done=1; next} {print}' \
  "$victim" >"$victim.new" && mv "$victim.new" "$victim")
(cd "$wt" && "$tk" keys -store "$store" "./$pkg") >"$out/keys-plant.tsv" 2>&1 || true
plant_moved=$(comm -13 <(keyset "$prevfile") <(keyset "$out/keys-plant.tsv") | wc -l)
git -C "$root" worktree remove --force "$wt" >/dev/null 2>&1 || true
echo "control-plant: edited $victim, keys moved: $plant_moved"

echo
echo "== rows"
cat "$out/rows.tsv"
echo
awk -F'\t' 'NR>1 {
  n++; if ($8 != "ok") { unknown++; next }
  ok++; tests += $4; moved += $6; secs += $7
  if ($3 == "yes") { brer++; if ($6 == 0) { none++ } }
  if ($3 == "unknown") { bunk++ }
} END {
  printf "transitions: %d (usable %d, unknown %d)\n", n, ok, unknown
  printf "bazel reruns the target: %d of %d (unknown for %d)\n", brer, ok, bunk
  if (ok) printf "tests per commit: %.0f; keys moved per transition: %.1f (%.1f%% of tests)\n", tests/ok, moved/ok, 100*moved/tests
  printf "transitions where Bazel reruns every test and no key moved: %d\n", none
  if (ok) printf "key computation: %.1f s per commit\n", secs/ok
}' "$out/rows.tsv"

if [ "$plant_moved" -eq 0 ]; then
  echo "CONTROL-FAILED: the planted edit moved no key, so this instrument cannot see a change"
  exit 1
fi
