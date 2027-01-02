#!/usr/bin/env bash
# before-bazel.sh <list> <state> <report>: takes each Go target out of the list whose tests all have a record that still holds, and prints which, by
# which record, and why every other one runs. Bazel tests what is left.
#
# <state> holds what earlier runs left: store (the engine's), keep and gocache (the plug-in's) and built.json (the command passed). The programs
# incremental-engine, gotests, targets and leaveout are on PATH. MODULE is the directory of the Go module. BAZEL starts Bazel, and BAZEL_FLAGS are the
# flags with which it tests. Whatever goes wrong here, the list stays as it is.
#
# With RUN=1 this is the run of those tests, as on main: what has no record that holds runs here first and leaves one, so Bazel tests only what failed
# here, what the plug-in cannot run, and what it builds or starts in a way in which it never passed.
#
# With PARTS=<dir>, a target whose tests hold only in part stays in the list, and the tests that hold are added to <dir>/lists.tsv, a line each:
# the label, the test and why, tab by tab. <dir> is a Bazel repository; Bazel tests with --override_repository=stored_passes=<dir>, and wrapper.sh
# leaves out those tests (bazel/go/stored_passes.bzl). Start each run with an empty or no <dir>: each call with another MODULE adds to it. The
# queries here run without the override, so that Bazel builds and starts the targets as when they passed.
set -euo pipefail
list=$(realpath "$1") state=$(realpath "$2") report=$(realpath -m "$3"); : "${MODULE:?}" "${BAZEL_FLAGS:?}"
BAZEL=${BAZEL:-bazel}; root=$PWD; work=$(mktemp -d); trap 'rm -rf -- "$work"' EXIT
step() { printf 'before-bazel: %s: %s ms\n' "$1" "$(( ${EPOCHREALTIME/./} / 1000 - began ))" >&2; began=$(( ${EPOCHREALTIME/./} / 1000 )); }
began=$(( ${EPOCHREALTIME/./} / 1000 ))
if [[ -n ${PARTS:-} ]]; then
  PARTS=$(realpath -m "$PARTS"); mkdir -p "$PARTS"; : > "$PARTS/REPO.bazel"; printf 'exports_files(["lists.tsv"])\n' > "$PARTS/BUILD.bazel"; touch "$PARTS/lists.tsv"
fi
if grep -qE '(^-|\.\.\.|\*|:all$|:all-targets$)' "$list"; then
  echo 'Nothing is left out: the list asks for all.' | tee "$report"
  exit 0
fi
# Only a package with Go tests in this module can have a target that the plug-in knows.
while IFS= read -r label; do
  dir=${label#@@}; dir=${dir#//}; dir=${dir%%:*}
  [[ $dir == "$MODULE" || $dir == "$MODULE"/* ]] && compgen -G "$dir/*_test.go" > /dev/null && printf '%s\n' "$label"
done < "$list" > "$work/labels" || true
if [[ ! -s $work/labels ]]; then
  echo 'Nothing is left out: no target of the list is in a package with Go tests.' | tee "$report"
  exit 0
fi
read -ra flags <<< "$BAZEL_FLAGS"
set_of="set($(paste -sd ' ' "$work/labels"))"
echo "deps($set_of)" > "$work/query"
"$BAZEL" aquery "${flags[@]}" --output=jsonproto --include_param_files --include_artifacts --include_file_write_contents --query_file="$work/query" > "$work/steps.json"
step 'Bazel says how it builds and starts them'
# The same expression as Environment in package steps, with the label before it.
variables='"%s\t%s" % (target.label, [sorted(providers(target)["RunEnvironmentInfo"].environment.items()), sorted(providers(target)["RunEnvironmentInfo"].inherited_environment)] if "RunEnvironmentInfo" in providers(target) else "the rule gives none")'
echo "$set_of" > "$work/query"
"$BAZEL" cquery "${flags[@]}" --output=starlark --starlark:expr="$variables" --query_file="$work/query" > "$work/environment"
base=$("$BAZEL" info "${flags[@]}" output_base)
step 'Bazel says their variables'
targets -list "$work/labels" -steps "$work/steps.json" -base "$base" -root "$root" -out "$work/programs"
says=() status=() start=0
export GOCACHE=$state/gocache GOFLAGS=${GOFLAGS:-}
# A line of packages without options begins with the tab, which read takes away when it splits by tabs itself. The plug-in reads its standard input.
while IFS= read -r line <&3; do
  options=${line%%$'\t'*} packages=${line#*$'\t'}
  start=$((start + 1))
  read -ra options <<< "$options"; read -ra packages <<< "$packages"
  plugin=(gotests "${options[@]}" -keep "$state/keep" -where /etc/hosts -where /etc/resolv.conf)
  cd "$root/$MODULE"
  "${plugin[@]}" -list "${packages[@]}" > "$work/tests.$start"
  units=()
  [[ ${RUN:-} == 1 ]] || mapfile -t units < <(awk '$1 != "maker" {print "program " $1}' "$work/tests.$start" | sort -u)
  incremental-engine run --store "$state/store" --root "$PWD" "${units[@]}" -- "${plugin[@]}" -p "${P:-4}" "${packages[@]}" > "$work/ran.$start" ||
    echo "before-bazel: the engine's run ended with $?, and Bazel tests what has no record"
  awk '{n[$1]++} /^failed/ {print "before-bazel: " substr($0, 1, 300)} END {for (word in n) printf "before-bazel: %s %d\n", word, n[word]}' "$work/ran.$start" >&2
  incremental-engine status --store "$state/store" --root "$PWD" -- "${plugin[@]}" -says "$work/says.$start" "${packages[@]}" > "$work/status.$start"
  cd "$root"
  says+=(-says "$work/says.$start") status+=(-status "$work/status.$start")
  step "what holds of ${#packages[@]} packages with ${options[*]:-no options}"
done 3< "$work/programs"
cat "$work"/tests.* > "$work/tests"
targets -list "$work/labels" -steps "$work/steps.json" -environment "$work/environment" -tests "$work/tests" -base "$base" -root "$root" -out "$work/targets.json"
[[ -z ${TARGETS_OUT:-} ]] || cp "$work/targets.json" "$TARGETS_OUT"
parts=()
[[ -z ${PARTS:-} ]] || parts=(-parts "$work/parts")
leaveout -list "$list" -targets "$work/targets.json" -built "$state/built.json" "${status[@]}" "${says[@]}" "${parts[@]}" -report "$report"
[[ -z ${PARTS:-} || ! -s $work/parts ]] || cat "$work/parts" >> "$PARTS/lists.tsv"
step 'the decision'
