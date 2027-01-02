#!/usr/bin/env bash
# before-bazel.sh <list> <state> <report>: takes each Go target out of the list whose tests all have a record that still holds, and prints which, by
# which record, and why every other one runs. Bazel tests what is left.
#
# <state> holds what earlier runs left: store (the engine's), keep and gocache (the plug-in's), built.json (the command passed) and answer.json (what
# Bazel said of each target, and what that rests on). The programs incremental-engine, gotests, targets and leaveout are on PATH. MODULE is the
# directory of the Go module. BAZEL starts Bazel, and BAZEL_FLAGS are the flags with which it tests. Whatever goes wrong here, the list stays as it is.
#
# Bazel is asked only about the targets whose kept answer does not hold any more. With RUN=1 this is the run of those tests, as on main: what has no
# record that holds runs here first and leaves one, so Bazel tests only what failed here, what the plug-in cannot run, and what it builds or starts in
# a way in which it never passed. That run keeps Bazel's answer in answer.json for the next one, and so does ANSWER_OUT=<file> in any run.
set -euo pipefail
list=$(realpath "$1") state=$(realpath "$2") report=$(realpath -m "$3"); : "${MODULE:?}" "${BAZEL_FLAGS:?}"
BAZEL=${BAZEL:-bazel}; root=$PWD; work=$(mktemp -d); trap 'rm -rf -- "$work"' EXIT
step() { printf 'before-bazel: %s: %s ms\n' "$1" "$(( ${EPOCHREALTIME/./} / 1000 - began ))" >&2; began=$(( ${EPOCHREALTIME/./} / 1000 )); }
began=$(( ${EPOCHREALTIME/./} / 1000 ))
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
ask=$work/labels kept=() bazel=()
if [[ -s $state/answer.json ]] && targets -hold "$state/answer.json" -list "$work/labels" -root "$root" -flags "$BAZEL_FLAGS" -out "$work/held.json" -ask "$work/ask"; then
  ask=$work/ask kept=(-kept "$work/held.json")
fi
step 'the kept answer says which targets hold'
: > "$work/environment"
if [[ -s $ask ]]; then
  set_of="set($(paste -sd ' ' "$ask"))"
  echo "deps($set_of)" > "$work/query"
  "$BAZEL" aquery "${flags[@]}" --output=jsonproto --include_param_files --include_artifacts --include_file_write_contents --query_file="$work/query" > "$work/steps.json"
  step "Bazel says how it builds and starts $(wc -l < "$ask") of them"
  # The same expression as Environment in package steps, with the label before it.
  variables='"%s\t%s" % (target.label, [sorted(providers(target)["RunEnvironmentInfo"].environment.items()), sorted(providers(target)["RunEnvironmentInfo"].inherited_environment)] if "RunEnvironmentInfo" in providers(target) else "the rule gives none")'
  echo "$set_of" > "$work/query"
  "$BAZEL" cquery "${flags[@]}" --output=starlark --starlark:expr="$variables" --query_file="$work/query" > "$work/environment"
  bazel=(-steps "$work/steps.json" -base "$("$BAZEL" info "${flags[@]}" output_base)")
  step 'Bazel says their variables'
fi
answer=() out=${ANSWER_OUT:-}
[[ ${RUN:-} != 1 ]] || out=$state/answer.json
if [[ -n $out ]]; then
  answer=(-answer "$out.new" -flags "$BAZEL_FLAGS")
  if [[ -s $ask ]]; then
    echo "deps($set_of)" > "$work/query"
    "$BAZEL" query --output=streamed_jsonproto --proto:output_rule_attrs= --query_file="$work/query" > "$work/closure"
    answer+=(-closure "$work/closure")
    step 'Bazel says what they reach'
  fi
fi
targets -list "$work/labels" "${bazel[@]}" "${kept[@]}" -root "$root" -out "$work/programs"
says=() status=() start=0
export GOCACHE=$state/gocache GOFLAGS=${GOFLAGS:-}
while IFS=$'\t' read -r options packages; do
  start=$((start + 1))
  read -ra options <<< "$options"; read -ra packages <<< "$packages"
  plugin=(gotests "${options[@]}" -keep "$state/keep" -where /etc/hosts -where /etc/resolv.conf)
  cd "$root/$MODULE"
  "${plugin[@]}" -list "${packages[@]}" > "$work/tests.$start"
  step "the plug-in lists the tests of ${#packages[@]} packages with ${options[*]:-no options}"
  units=()
  [[ ${RUN:-} == 1 ]] || mapfile -t units < <(awk '$1 != "maker" {print "program " $1}' "$work/tests.$start" | sort -u)
  incremental-engine run --store "$state/store" --root "$PWD" "${units[@]}" -- "${plugin[@]}" -p "${P:-4}" "${packages[@]}" > "$work/ran.$start" ||
    echo "before-bazel: the engine's run ended with $?, and Bazel tests what has no record"
  awk '{n[$1]++} /^failed/ {print "before-bazel: " substr($0, 1, 300)} END {for (word in n) printf "before-bazel: %s %d\n", word, n[word]}' "$work/ran.$start" >&2
  step "the engine's run of ${#units[@]} units"
  incremental-engine status --store "$state/store" --root "$PWD" -- "${plugin[@]}" -says "$work/says.$start" "${packages[@]}" > "$work/status.$start"
  cd "$root"
  says+=(-says "$work/says.$start") status+=(-status "$work/status.$start")
  step "what holds of ${#packages[@]} packages with ${options[*]:-no options}"
done < "$work/programs"
cat "$work"/tests.* > "$work/tests"
targets -list "$work/labels" "${bazel[@]}" "${kept[@]}" -environment "$work/environment" -tests "$work/tests" -root "$root" -out "$work/targets.json" "${answer[@]}"
[[ -z $out || ! -s $out.new ]] || mv "$out.new" "$out"
[[ -z ${TARGETS_OUT:-} ]] || cp "$work/targets.json" "$TARGETS_OUT"
leaveout -list "$list" -targets "$work/targets.json" -built "$state/built.json" "${status[@]}" "${says[@]}" -report "$report"
step 'the decision'
