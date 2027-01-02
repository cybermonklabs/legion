#!/usr/bin/env bash
# before-bazel.sh <list> <state> <report>: takes each Go target out of the list whose tests all have a record that still holds, and prints which, by
# which record, and why every other one runs. Bazel tests what is left.
#
# <state> holds what earlier runs left: store (the engine's), keep and gocache (the plug-in's), built.json (the command passed) and answer.json (what
# Bazel said of each target, and what that rests on). The programs incremental-engine, gotests, targets and leaveout are on PATH. MODULE is the
# directory of the Go module. BAZEL starts Bazel, and BAZEL_FLAGS are the flags with which it tests. Whatever goes wrong here, the list stays as it is.
#
# Bazel is asked only about the targets whose kept answer does not hold any more, and the plug-in works on the others meanwhile. With RUN=1 this is
# the run of those tests, as on main: what has no record that holds runs here first and leaves one, so Bazel tests only what failed here, what the
# plug-in cannot run, and what it builds or starts in a way in which it never passed. That run keeps Bazel's answer in answer.json for the next one,
# and so does ANSWER_OUT=<file> in any run. WATCH=1 has the engine's recorder watch each run (--watch --accept plug-in); WATCH unset, empty or 0
# leaves it off.
set -euo pipefail
case ${WATCH:-0} in 0 | 1) ;; *) echo "before-bazel: WATCH is '$WATCH', and only 1 or 0 say whether the recorder watches" >&2; exit 2 ;; esac
list=$(realpath "$1") state=$(realpath "$2") report=$(realpath -m "$3"); : "${MODULE:?}" "${BAZEL_FLAGS:?}"
BAZEL=${BAZEL:-bazel}; root=$PWD; work=$(mktemp -d) beside=; trap '[[ -z $beside ]] || wait "$beside" 2> /dev/null || true; rm -rf -- "$work"' EXIT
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
export GOCACHE=$state/gocache GOFLAGS=${GOFLAGS:-}
# A watched plug-in gets PATH and the variables that the engine gives it alone, and a record that rests on the word of the plug-in holds only for
# a question that still accepts it.
watch=() accept=()
if [[ ${WATCH:-0} == 1 ]]; then
  accept=(--accept plug-in) watch=(--watch --accept plug-in)
  for name in HOME TMPDIR; do [[ ! -v $name ]] || watch+=(--give "$name" --plain "$name"); done
  while IFS= read -r name; do watch+=(--give "$name"); done < <(compgen -e | grep -E '^(USER|TZ|LANG|LC_[A-Z_]+|GO[A-Z0-9_]*|CGO_[A-Z_]+|CC|CXX|PG[A-Z_]*|[A-Z_]*DATABASE_URL|DISPATCH_TEST_[A-Z_]+)$' || true)
fi
# decide <programs> <name>: for each set of options and packages, the plug-in lists the tests, the engine builds their programs (with RUN=1 it runs
# what has no record) and says what holds.
decide() {
  local line options packages n=0 plugin units
  # A line of packages without options begins with the tab, which read takes away when it splits by tabs itself. The plug-in reads its standard input.
  while IFS= read -r line <&3; do
    options=${line%%$'\t'*} packages=${line#*$'\t'}
    n=$((n + 1))
    read -ra options <<< "$options"; read -ra packages <<< "$packages"
    plugin=(gotests "${options[@]}" -keep "$state/keep" -where /etc/hosts -where /etc/resolv.conf)
    cd "$root/$MODULE"
    "${plugin[@]}" -list "${packages[@]}" > "$work/tests.$2.$n"
    step "the plug-in lists the tests of ${#packages[@]} packages with ${options[*]:-no options}"
    units=()
    [[ ${RUN:-} == 1 ]] || mapfile -t units < <(awk '$1 != "maker" {print "program " $1}' "$work/tests.$2.$n" | sort -u)
    incremental-engine run --store "$state/store" --root "$PWD" "${watch[@]}" "${units[@]}" -- "${plugin[@]}" -p "${P:-4}" "${packages[@]}" > "$work/ran.$2.$n" ||
      echo "before-bazel: the engine's run ended with $?, and Bazel tests what has no record"
    awk '{n[$1]++} /^failed/ {print "before-bazel: " substr($0, 1, 300)} END {for (word in n) printf "before-bazel: %s %d\n", word, n[word]}' "$work/ran.$2.$n" >&2
    step "the engine's run of ${#units[@]} units"
    incremental-engine status --store "$state/store" --root "$PWD" "${accept[@]}" -- "${plugin[@]}" -says "$work/says.$2.$n" "${packages[@]}" > "$work/status.$2.$n"
    cd "$root"
    step "what holds of ${#packages[@]} packages with ${options[*]:-no options}"
  done 3< "$1"
}
# The programs of the answers that hold need no Bazel: the plug-in builds them while Bazel answers for the rest.
if [[ -s $ask && ${#kept[@]} -gt 0 ]] && grep -vxFf "$ask" "$work/labels" > "$work/held-labels"; then
  targets -list "$work/held-labels" "${kept[@]}" -root "$root" -out "$work/programs.held"
  decide "$work/programs.held" held 2> >(sed 's/^before-bazel: /before-bazel: beside Bazel: /' >&2) &
  beside=$!
fi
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
if [[ -n $beside ]]; then
  wait "$beside" || echo "before-bazel: the run beside Bazel ended with $?, and Bazel tests what has no record"
  step 'the run beside Bazel is over'
fi
targets -list "$work/labels" "${bazel[@]}" "${kept[@]}" -root "$root" -out "$work/programs"
# What ran beside Bazel does not run again.
touch "$work/programs.held"
awk -F '\t' 'FILENAME == ARGV[1] {n = split($2, p, " "); for (i = 1; i <= n; i++) done[$1 "\t" p[i]] = 1; next}
  {n = split($2, p, " "); rest = ""; for (i = 1; i <= n; i++) if (!(($1 "\t" p[i]) in done)) rest = rest (rest == "" ? "" : " ") p[i]; if (rest != "") print $1 "\t" rest}' \
  "$work/programs.held" "$work/programs" > "$work/programs.rest"
decide "$work/programs.rest" rest
shopt -s nullglob
says=() status=() tests=("$work"/tests.*)
for name in "$work"/says.*; do says+=(-says "$name"); done
for name in "$work"/status.*; do status+=(-status "$name"); done
if ((${#tests[@]} > 0)); then cat "${tests[@]}" > "$work/tests"; else : > "$work/tests"; fi
targets -list "$work/labels" "${bazel[@]}" "${kept[@]}" -environment "$work/environment" -tests "$work/tests" -root "$root" -out "$work/targets.json" "${answer[@]}"
[[ -z $out || ! -s $out.new ]] || mv "$out.new" "$out"
[[ -z ${TARGETS_OUT:-} ]] || cp "$work/targets.json" "$TARGETS_OUT"
leaveout -list "$list" -targets "$work/targets.json" -built "$state/built.json" "${status[@]}" "${says[@]}" -report "$report"
step 'the decision'
