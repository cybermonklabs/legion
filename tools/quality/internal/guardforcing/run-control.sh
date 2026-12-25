#!/usr/bin/env bash
# The control of README.md beside this script. From the repository root of the kit commit:
#   run-control.sh <base commit> <head commit> [<runs per arm>]
# The remote runner runs it as
#   "$LEGION_REMOTE_TEST" --ref <kit commit> --class build-nosandbox-spot --mem 12Gi --work-disk 32Gi \
#     --script tools/quality/internal/guardforcing/run-control.sh <base commit> <head commit> 3
set -uo pipefail

usage='usage: run-control.sh <base commit> <head commit> [<runs per arm>]'
if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "$usage" >&2
  exit 64
fi
base=$1 head=$2 runs=${3:-3}
if ! [[ $base =~ ^[0-9a-f]{40}$ && $head =~ ^[0-9a-f]{40}$ && $runs =~ ^[1-9][0-9]*$ ]]; then
  echo "run-control.sh: give two full commits (40 lower-case hex characters) and a whole count of runs; $usage" >&2
  exit 64
fi

kit_dir=tools/quality/internal/guardforcing
target=guardforcing_test
label=//$kit_dir:$target
test_name=TestStillRunsPastTheBudget
repo=https://github.com/cybermonklabs/legion

say() { echo "control: $*"; }
die() {
  echo "control: $*" >&2
  exit 70
}

cd "$(git rev-parse --show-toplevel)" || die "not inside a git checkout"
kit=$(git rev-parse HEAD)
[ -z "$(git status --porcelain --untracked-files=all)" ] || die "the checkout of $kit is not clean: $(git status --porcelain | head -n 5)"
work=/work
[ -d "$work" ] && [ -w "$work" ] || work=$(mktemp -d)
out=$(mktemp -d "$work/control.XXXXXX") || die "cannot make an output directory under $work"

have_commit() { git cat-file -e "$1^{commit}" 2>/dev/null; }
for commit in "$base" "$head"; do
  have_commit "$commit" || git fetch -q --depth=1 origin "$commit" 2>/dev/null || git fetch -q --depth=1 "$repo" "$commit" ||
    die "cannot fetch $commit"
done

kit_paths=$(git diff --no-renames --name-only "$head" "$kit")
[ -n "$kit_paths" ] || die "the kit commit $kit has the tree of head $head: it holds no kit"
outside=$(grep -v "^$kit_dir/" <<<"$kit_paths")
[ -z "$outside" ] || die "the kit commit $kit differs from head $head outside $kit_dir/: ${outside//$'\n'/, }"
fix=$(git diff --no-renames --name-status "$base" "$head")
[ -n "$fix" ] || die "base $base and head $head have one tree"
! grep -q "	$kit_dir/" <<<"$fix" || die "the fix, $base..$head, touches $kit_dir/"
fix_restored=() fix_added=()
while IFS=$'\t' read -r status path; do
  case $status in
    A) fix_added+=("$path") ;;
    M | D | T) fix_restored+=("$path") ;;
    *) die "the fix gives $path the status $status, which this script does not undo" ;;
  esac
done <<<"$fix"
say "kit commit $kit, base $base, head $head, $runs runs per arm, outputs in $out"
say "the fix ($base..$head), which the base arm undoes:"
sed 's/^/control:   /' <<<"$fix"
say "the kit ($head..$kit), the same bytes in both arms:"
sed 's/^/control:   /' <<<"$kit_paths"

row() {
  awk -v name="$1" -v field="$2:" '
    $1 == "-" && $2 == "name:" { inrow = ($3 == name); next }
    inrow && $1 == field { print $2; exit }' .github/ci-tools.yaml
}
version=$(row bazel version) url=$(row bazel primary) sha=$(row bazel digest)
[ "$version" = "$(cat .bazelversion)" ] || die ".github/ci-tools.yaml's bazel row is '$version', and .bazelversion pins '$(cat .bazelversion)'"
[[ $url =~ ^https:// && $sha =~ ^[0-9a-f]{64}$ ]] || die ".github/ci-tools.yaml's bazel row gives the address '$url' and the digest '$sha'"
mkdir -p "$work/control-bin" || die "cannot make $work/control-bin"
binary=$work/control-bin/bazel
if command -v curl >/dev/null; then
  curl -fsSL --retry 3 -o "$binary" "$url" || die "cannot download $url"
else
  wget -q -O "$binary" "$url" || die "cannot download $url"
fi
echo "$sha  $binary" | sha256sum -c --quiet || die "$url does not hold the sha256 $sha"
chmod +x "$binary"
bazel() { "$binary" --output_user_root="$work/control-bazel-root" "$@"; }
export LEGION_BASE_SHA=$base
flags=(--config=ci --nocache_test_results)
say "bazel $version from $url (sha256 $sha); each run is: bazel test ${flags[*]} $label"
testlogs=$(bazel info --config=ci bazel-testlogs 2>"$out/info.err") || die "bazel info failed: $(tail -n 20 "$out/info.err")"
log=$testlogs/$kit_dir/$target/test.log

fingerprint() {
  local path
  for path in "$kit_dir/forcing_test.go" "$kit_dir/BUILD.bazel" "${fix_restored[@]}" "${fix_added[@]}"; do
    if [ -f "$path" ]; then
      say "  $(sha256sum "$path")"
    else
      say "  absent  $path"
    fi
  done
  say "  testgit's Guard condition: $(grep -n 'if guarded(key)' tools/quality/internal/testgit/testgit.go | sed 's/^[[:space:]]*//')"
}

base_arm() {
  git reset -q --hard "$kit" || die "cannot reset to $kit"
  if [ "${#fix_restored[@]}" -gt 0 ]; then
    git checkout -q "$base" -- "${fix_restored[@]}" || die "cannot check out the base's ${fix_restored[*]}"
  fi
  if [ "${#fix_added[@]}" -gt 0 ]; then
    git rm -q -f -- "${fix_added[@]}" || die "cannot remove ${fix_added[*]}"
  fi
  local differs
  differs=$(git diff --no-renames --name-only "$base" | grep -v "^$kit_dir/")
  [ -z "$differs" ] || die "the base arm differs from $base outside $kit_dir/: ${differs//$'\n'/, }"
  say "base arm: the tree of $base and $kit_dir/"
  fingerprint
}

head_arm() {
  git reset -q --hard "$kit" || die "cannot reset to $kit"
  local differs
  differs=$(git diff --no-renames --name-only "$head" | grep -v "^$kit_dir/")
  [ -z "$differs" ] || die "the head arm differs from $head outside $kit_dir/: ${differs//$'\n'/, }"
  say "head arm: the tree of $head and $kit_dir/"
  fingerprint
}

seconds_from() { printf '%+.1f s' "$(($1 - $2))e-3"; }

judge() {
  local arm=$1 n=$2 rc=$3 file=$4 end in_test watchdog alarm alarm_ms names deadline_line timing ok
  read -r end in_test watchdog alarm alarm_ms names deadline_line < <(awk -v test="$test_name" '
    /forcing: at_ms=[0-9]+ / {
      match($0, /at_ms=[0-9]+/); last = substr($0, RSTART + 6, RLENGTH - 6)
      match($0, /LEGION_DEADLINE_END="[^"]*"/); value = substr($0, RSTART + 21, RLENGTH - 22)
      if (end == "" && value != "") end = value
      if (in_test == "" && index($0, test " runs")) in_test = (value == "" ? "unset" : value)
    }
    /testwait: the test binary still runs/ { watchdog = "yes" }
    alarm == "" && /panic: test timed out after / { alarm = "yes"; alarm_ms = (last == "" ? "none" : last); want_running = 1; next }
    want_running && /running tests:/ { want_name = 1; want_running = 0; next }
    want_name && index($0, test) { names = "yes"; want_name = 0 }
    /deadline\.sh: .*ran past its deadline of/ { deadline_line = "yes" }
    END {
      printf "%s %s %s %s %s %s %s\n", (end == "" ? "none" : end), (in_test == "" ? "none" : in_test),
        (watchdog == "" ? "no" : watchdog), (alarm == "" ? "no" : alarm), (alarm_ms == "" ? "none" : alarm_ms),
        (names == "" ? "no" : names), (deadline_line == "" ? "no" : deadline_line)
    }' "$file")
  timing="no alarm"
  if [ "$alarm" = yes ]; then
    if ! [[ $end =~ ^[0-9]+$ && $alarm_ms =~ ^[0-9]+$ ]]; then
      timing="unknown (no LEGION_DEADLINE_END or no mark before the alarm)"
    elif ((alarm_ms + 1000 < (end + 5) * 1000)); then
      timing="before the TERM: the alarm followed the mark at $(seconds_from "$alarm_ms" "$((end * 1000))") from the budget's end, the next mark was due 0.5 s later, and the TERM comes at +5 s to +6 s"
    elif ((alarm_ms >= (end + 6) * 1000)); then
      timing="after the TERM: the last mark before the alarm came at $(seconds_from "$alarm_ms" "$((end * 1000))") from the budget's end, past the TERM at +5 s to +6 s"
    else
      timing="unsure: the last mark before the alarm came at $(seconds_from "$alarm_ms" "$((end * 1000))") from the budget's end, near the TERM at +5 s to +6 s"
    fi
  fi
  ok=no
  if [ "$rc" -eq 3 ]; then
    case $arm in
      base) [[ $deadline_line == yes && ($alarm == no || $timing == "after the TERM"*) ]] && ok=yes ;;
      head) [[ $alarm == yes && $names == yes && $timing == "before the TERM"* && $deadline_line == no ]] && ok=yes ;;
    esac
  fi
  say "result: arm=$arm run=$n bazel_exit=$rc LEGION_DEADLINE_END=$end inside_the_test=$in_test watchdog_line=$watchdog go_alarm=$alarm ($timing) alarm_names_$test_name=$names deadline_sh_line=$deadline_line as_expected=$ok"
  [ "$ok" = yes ]
}

run_one() {
  local arm=$1 n=$2 rc=0
  say "== $arm run $n of $runs"
  rm -f "$log"
  bazel test "${flags[@]}" "$label" >"$out/$arm-$n.bazel.log" 2>&1 || rc=$?
  if [ "$rc" -ne 0 ] && [ "$rc" -ne 3 ]; then
    say "bazel test exited $rc; the end of its output:"
    tail -n 60 "$out/$arm-$n.bazel.log"
  fi
  if [ ! -f "$log" ]; then
    say "result: arm=$arm run=$n bazel_exit=$rc: no test.log at $log as_expected=no"
    return 1
  fi
  cp "$log" "$out/$arm-$n.test.log"
  echo "----- $arm run $n: $label test.log -----"
  cat "$out/$arm-$n.test.log"
  echo "----- end of $arm run $n's test.log -----"
  judge "$arm" "$n" "$rc" "$out/$arm-$n.test.log"
}

base_ok=0 head_ok=0
for n in $(seq 1 "$runs"); do
  base_arm
  if run_one base "$n"; then base_ok=$((base_ok + 1)); fi
  head_arm
  if run_one head "$n"; then head_ok=$((head_ok + 1)); fi
done
git reset -q --hard "$kit"
bazel shutdown >/dev/null 2>&1
say "summary: base $base_ok/$runs as expected (deadline.sh's line, and no Go alarm before the TERM); head $head_ok/$runs as expected (Go's alarm naming $test_name before the TERM, and no deadline.sh line)"
[ "$base_ok" -eq "$runs" ] && [ "$head_ok" -eq "$runs" ]
