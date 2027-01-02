#!/usr/bin/env bash
# on-main.sh: the tests of some Go packages on main, each run only where no result of it holds any more.
#
#   on-main.sh patterns               prints what the run of all other tests adds to //... so that it leaves these packages out: -//<package>:all
#   on-main.sh run <state> <report>   runs the tests of these packages. Ends with 0 when each of their targets holds or passed in Bazel.
#
# on-main.txt beside this file names the packages, a directory for each line. With none there both do nothing, so one commit turns this on or off. A
# directory that is no package any more counts for neither, so what both take always adds up to every test.
#
# <state> is what before-bazel.sh says, and stays with the caller from one run to the next. BAZEL and BAZEL_FLAGS are as there, and have to be those of
# the run of all other tests. Each target that Bazel passes here is noted with how it was built and started: only such a one is left out later.
set -euo pipefail
here=$(dirname "$(realpath "$0")")
cd "$here/../.."
packages=()
while read -r dir _; do
  [[ -n $dir && $dir != '#'* ]] || continue
  if [[ -f $dir/BUILD.bazel || -f $dir/BUILD ]]; then
    packages+=("$dir")
  else
    echo "on-main: $dir is no package here, and nobody leaves it out" >&2
  fi
done < <(cat "$here/on-main.txt" 2> /dev/null || true)
case ${1:-} in
  patterns)
    ((${#packages[@]} == 0)) || printf -- '-//%s:all\n' "${packages[@]}"
    exit 0
    ;;
  run) ;;
  *) sed -n 2,5p "$0" >&2; exit 2 ;;
esac
state=$(realpath "$2") report=$(realpath -m "$3"); : "${BAZEL_FLAGS:?}"
export BAZEL=${BAZEL:-bazel} RUN=1
if ((${#packages[@]} == 0)); then
  echo 'on-main.txt names no package, so nothing runs here.' | tee "$report"
  exit 0
fi
echo 'on-main: the run stopped before it knew what Bazel tests here.' > "$report"
work=$(mktemp -d); trap 'rm -rf -- "$work"' EXIT
read -ra flags <<< "$BAZEL_FLAGS"
# The same tests that a run of //... starts, and the manual ones of a run that names them.
"$BAZEL" query --output=label "kind('.*_test rule', set($(printf '//%s:all ' "${packages[@]}")))${WITHOUT:+ except ($WITHOUT)}" > "$work/all"
[[ -s $work/all ]] || { echo 'on-main: Bazel names no test in these packages' >&2; exit 1; }
cp "$work/all" "$work/list"
# The plug-in works in one Go module at a time.
modules=()
for dir in "${packages[@]}"; do
  while [[ $dir != . && ! -f $dir/go.mod ]]; do dir=$(dirname "$dir"); done
  [[ $dir == . ]] || modules+=("$dir")
done
mapfile -t modules < <(printf '%s\n' "${modules[@]}" | sort -u | awk 'NF')
n=0
for module in "${modules[@]}"; do
  n=$((n + 1))
  MODULE=$module TARGETS_OUT="$work/targets.$n.json" "$here/leaveout/before-bazel.sh" "$work/list" "$state" "$work/report.$n" ||
    echo "on-main: the step for $module ended with $?, so Bazel tests all of it" | tee "$work/report.$n" >&2
done
{
  echo "$(wc -l < "$work/all") targets in ${#packages[@]} packages: $(($(wc -l < "$work/all") - $(wc -l < "$work/list"))) hold, and Bazel tests $(wc -l < "$work/list")."
  if ((n > 0)); then cat "$work"/report.*; else echo 'on-main: no package here is in a Go module, so Bazel tests all of them.'; fi
} > "$report"
ended=0
if [[ -s $work/list ]]; then
  "$BAZEL" test "${flags[@]}" --keep_going --build_tests_only --build_event_json_file="$work/events" --target_pattern_file="$work/list" || ended=$?
  said=()
  for ((i = 1; i <= n; i++)); do
    [[ ! -s $work/targets.$i.json ]] || said+=(-targets "$work/targets.$i.json")
  done
  ((${#said[@]} == 0)) || passed -events "$work/events" "${said[@]}" -built "$state/built.json" ||
    echo 'on-main: nothing is noted of this run, so the next one tests all of it again' >&2
fi
exit "$ended"
