#!/usr/bin/env bash
# headroom.sh: over the last N first-parent commits of HEAD, measure for one Go test package
#   (a) what Bazel's rule reruns: every test, when a file of the target's inputs changed;
#   (b) what a declaration-level key reruns: the tests whose testkeys key moved;
#   (c) what the key costs per commit, with one store kept between commits.
# One TSV row per commit transition, then a summary.
#
# Usage: tools/testkeys/headroom.sh <package dir> <commits> [history tip, default HEAD]
#
# Bazel's inputs are approximated from go list: the .go and embedded files of every repository
# package the test binary links, the package's testdata, and the module and Bazel files.
#
# A commit with no key for any test is UNKNOWN, never "no test reruns". The last step is a control
# that must fail loudly if the instrument is blind: an edit planted in the package must move a key.
set -euo pipefail

pkg=${1:?package dir}
want=${2:-20}
tip=${3:-HEAD}

root=$(git rev-parse --show-toplevel)
out=${OUT_DIR:-/work/out/headroom}
store=$out/store
mkdir -p "$out" "$store"
export LEGION_PLATFORM=${LEGION_PLATFORM:-headroom-measurement}

(cd "$root/tools" && go build -o "$out/testkeys" ./testkeys)
tk=$out/testkeys

commits=$(git -C "$root" log --first-parent --format=%H -n "$want" "$tip" | tac)
echo "== package $pkg, commits: $(echo "$commits" | wc -l)"

wt=$out/wt
at() {  # at <commit>
  git -C "$root" worktree remove --force "$wt" >/dev/null 2>&1 || true
  rm -rf "$wt"
  git -C "$root" worktree add --detach --quiet "$wt" "$1"
}

inputs_of() {  # inputs_of <file>: the input files of the tree at $wt, as repository paths
  (cd "$wt" && go list -deps -test -f '{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}
{{end}}{{range .TestGoFiles}}{{$d}}/{{.}}
{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}
{{end}}{{range .EmbedFiles}}{{$d}}/{{.}}
{{end}}' "./$pkg") 2>>"$out/golist.err" | grep "^$wt/" | sed "s|^$wt/||" | sort -u >"$1"
}

keys_at() {  # keys_at <file>; prints seconds
  local f=$1 start end
  start=$(date -u +%s.%N)
  (cd "$wt" && "$tk" keys -store "$store" "./$pkg") >"$f" 2>"$f.err" || true
  end=$(date -u +%s.%N)
  awk -v s="$start" -v e="$end" 'BEGIN { printf "%.1f", e - s }'
}

keyset() { grep -E $'^(Test|Fuzz|Example)[^\t]*\t[0-9a-f]{16}' "$1" | sort || true; }

global_re='^(go\.(mod|sum|work|work\.sum)|MODULE\.bazel(\.lock)?|\.bazelrc|\.bazelversion|bazel/|patches/)|/go\.(mod|sum)$'

prev=""; prevfile=""; previnputs=""
printf 'commit\tbazel_reruns\ttests\tkeys\tkeys_moved\tseconds\tstate\n' >"$out/rows.tsv"
for c in $commits; do
  at "$c"
  f=$out/keys-$c.tsv
  secs=$(keys_at "$f")
  inputs_of "$out/inputs-$c.txt" || true
  lines=$(grep -cE $'^(Test|Fuzz|Example)[^\t]*\t' "$f" || true)
  n=$(keyset "$f" | wc -l)
  if [ -n "$prev" ]; then
    changed=$(git -C "$root" diff --no-renames --name-only "$prev" "$c" | sort -u)
    hit=$(comm -12 <(printf '%s\n' "$changed") <(sort -u "$previnputs" "$out/inputs-$c.txt"))
    global=$(printf '%s\n' "$changed" | grep -E "$global_re" || true)
    data=$(printf '%s\n' "$changed" | grep -E "^$pkg/testdata/" || true)
    bazel=no
    [ -n "$hit$global$data" ] && bazel=yes
    moved=$(comm -13 <(keyset "$prevfile") <(keyset "$f") | wc -l)
    state=ok
    [ "$n" -eq 0 ] && state=UNKNOWN-no-keys
    [ "$(keyset "$prevfile" | wc -l)" -eq 0 ] && state=UNKNOWN-no-parent-keys
    [ -s "$out/inputs-$c.txt" ] || state=UNKNOWN-no-inputs
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$c" "$bazel" "$lines" "$n" "$moved" "$secs" "$state" >>"$out/rows.tsv"
    tail -n 1 "$out/rows.tsv"
  fi
  prev=$c; prevfile=$f; previnputs=$out/inputs-$c.txt
done

echo "== control: an edit planted in functions of the package must move a key"
at "$prev"
planted=0
for victim in $(cd "$wt" && grep -lE '^func .*\{$' "$pkg"/*.go | grep -v _test.go | head -5); do
  (cd "$wt" && awk 'done==0 && /^func .*\{$/ { print; print "\t_ = \"testkeys planted edit\""; done=1; next } { print }' \
    "$victim" >"$victim.new" && mv "$victim.new" "$victim")
  planted=$((planted + 1))
done
keys_at "$out/keys-plant.tsv" >/dev/null
plant_keys=$(keyset "$out/keys-plant.tsv" | wc -l)
plant_moved=$(comm -13 <(keyset "$prevfile") <(keyset "$out/keys-plant.tsv") | wc -l)
echo "control: planted in $planted files; keys $plant_keys; moved $plant_moved"
git -C "$root" worktree remove --force "$wt" >/dev/null 2>&1 || true

echo "== rows"
cat "$out/rows.tsv"
echo "== first refusal reasons at the last commit"
grep -E $'\tnot reusable: ' "$prevfile" | cut -f2 | sort | uniq -c | sort -rn | head -5 || true
awk -F'\t' 'NR>1 {
  n++; if ($7 != "ok") { unknown++; next }
  ok++; tests += $3; keyed += $4; secs += $6
  if ($2 == "yes") { rer++; bazel_tests += $3; moved_when_rer += $5; if ($5 == 0) none++ }
  moved += $5
} END {
  printf "transitions: %d (usable %d, UNKNOWN %d)\n", n, ok, unknown
  if (!ok) exit
  printf "tests per commit: %.0f (with a key %.0f)\n", tests/ok, keyed/ok
  printf "Bazel reruns the target at %d of %d transitions: %d test runs\n", rer, ok, bazel_tests
  if (bazel_tests) printf "a declaration key reruns %d of those test runs (%.1f%%); at %d of them no key moved\n", moved_when_rer, 100*moved_when_rer/bazel_tests, none
  printf "keys moved where Bazel reruns nothing: %d\n", moved - moved_when_rer
  printf "key computation: %.1f s per commit, mean\n", secs/ok
}' "$out/rows.tsv"

if [ "$planted" -eq 0 ] || [ "$plant_moved" -eq 0 ]; then
  echo "CONTROL-FAILED: the planted edit moved no key, so this instrument cannot see a change"
  exit 1
fi
echo "control passed"
