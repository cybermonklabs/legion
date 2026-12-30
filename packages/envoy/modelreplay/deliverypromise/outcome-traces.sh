#!/usr/bin/env bash
set -euo pipefail
args=("$@")

usage='usage: outcome-traces.sh <quinttrace> <quint> <quint row> <evaluator> <evaluator row> <jq> <tar> <git> <bound s> <model file>... -- {<archive>.tar <main> <module or -> <seed> <traces> <samples> <steps> <patch or ->}...'
fail_usage() {
  echo "outcome-traces.sh: $1; $usage" >&2
  exit 2
}
[[ $# -ge 19 ]] || fail_usage "too few arguments"
root=$PWD
generator=$root/$1
shift
quint=$root/$1 quint_row=$2 evaluator=$root/$3 evaluator_row=$4 jq=$root/$5 tar=$root/$6 git=$root/$7 bound=$8
shift 8
[[ $bound =~ ^[1-9][0-9]*$ ]] || fail_usage "bound $bound is not a whole number of seconds"
sources=()
while [[ $# -gt 0 && $1 != -- ]]; do
  sources+=("$1")
  shift
done
[[ $# -gt 0 && ${#sources[@]} -gt 0 ]] || fail_usage "no model files before --"
shift
(($# > 0 && $# % 8 == 0)) || fail_usage "the runs after -- are not groups of 8 arguments"
runs=("$@")
count=$((${#runs[@]} / 8))
unset CDPATH LD_LIBRARY_PATH LD_PRELOAD TAR_OPTIONS
export LC_ALL=C

clock() {
  local uptime rest
  read -r uptime rest </proc/uptime
  if [[ ! $uptime =~ ^([0-9]+)\.([0-9]{2})$ ]]; then
    echo "outcome-traces.sh: /proc/uptime holds no uptime to measure the deadline with: $uptime" >&2
    exit 2
  fi
  now=$((10#${BASH_REMATCH[1]} * 100 + 10#${BASH_REMATCH[2]}))
}
if [[ -z ${OUTCOME_TRACES_DEADLINE:-} ]]; then
  clock
  status=0
  OUTCOME_TRACES_DEADLINE=$((now + bound * 100)) timeout -s KILL "$bound" "$BASH" "$0" "${args[@]}" || status=$?
  if ((status == 137)); then
    printf 'outcome-traces.sh: the %d runs did not finish within the %d s they share; the action was killed\n' "$count" "$bound" >&2
    exit 1
  fi
  exit "$status"
fi
[[ $OUTCOME_TRACES_DEADLINE =~ ^[0-9]+$ ]] || fail_usage "OUTCOME_TRACES_DEADLINE $OUTCOME_TRACES_DEADLINE is not a deadline"
deadline=$OUTCOME_TRACES_DEADLINE

pin() {
  local row=$1 name=$2 fields
  read -r -d '' -a fields <"$row" || true
  if [[ ${#fields[@]} -ne 3 || (${fields[0]} != "$name" && ${fields[0]} != "$name-aarch64") ]]; then
    echo "outcome-traces.sh: $row does not name a $name pin row" >&2
    exit 1
  fi
  printf '%s' "${fields[1]}"
}

bounded() {
  local what=$1 output=$2 left status=0 group seconds
  shift 2
  clock
  left=$((deadline - now))
  if ((left <= 0)); then
    printf 'outcome-traces.sh: %s did not start within the %d s that the %d runs share\n' "$what" "$bound" "$count" >&2
    exit 1
  fi
  printf -v seconds '%d.%02d' $((left / 100)) $((left % 100))
  if [[ $output == "$scratch/log" ]]; then
    timeout -s KILL "$seconds" "$@" >"$scratch/log" 2>&1 &
  else
    timeout -s KILL "$seconds" "$@" 2>"$scratch/log" >"$output" &
  fi
  group=$!
  wait "$group" 2>/dev/null || status=$?
  kill -KILL -- "-$group" 2>/dev/null || true
  out=$(<"$scratch/log") || {
    printf 'outcome-traces.sh: %s: could not read its output\n' "$what" >&2
    exit 1
  }
  clock
  if [[ $status -eq 137 ]] && ((now >= deadline)); then
    printf 'outcome-traces.sh: %s did not finish within the %d s that the %d runs share; its process group was killed:\n%s\n' "$what" "$bound" "$count" "$out" >&2
    exit 1
  fi
  return "$status"
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
[[ $scratch == /* ]] || scratch=$root/$scratch

version=$(pin "$quint_row" quint)
evaluator_version=$(pin "$evaluator_row" quint-evaluator)
if ! bounded "$quint --version" "$scratch/log" "$quint" --version; then
  printf 'outcome-traces.sh: %s --version failed: %s\n' "$quint" "$out" >&2
  exit 1
fi
read -r -d '' got <<<"$out" || true
if [[ $got != "$version" ]]; then
  echo "outcome-traces.sh: $quint --version gave $got, want pinned Quint $version" >&2
  exit 1
fi
home=$root/${evaluator_row%/*}
if [[ $evaluator != "$home/rust-evaluator-v$evaluator_version/quint_evaluator" || ! -f $evaluator || ! -x $evaluator ]]; then
  echo "outcome-traces.sh: $home lacks the executable pinned evaluator $evaluator" >&2
  exit 1
fi
for source in "${sources[@]}"; do
  if [[ $source == /* || $source == bazel-out/* || $source == external/* || $source == ../* || $source == */../* || ! -f $source ]]; then
    echo "outcome-traces.sh: model file $source is not a source file of this repository" >&2
    exit 1
  fi
done

normalize='if (.["#meta"] | has("description") and has("timestamp")) then .["#meta"].description = "Created by Quint" | .["#meta"].timestamp = 0 else error("\(input_filename): the trace has no #meta description and timestamp") end | (input_filename | sub(".*/"; "")) + "\t" + tojson'

for ((i = 0; i < count; i++)); do
  set -- "${runs[@]:i*8:8}"
  archive=$1 main=$2 module=$3 seed=$4 traces=$5 samples=$6 steps=$7 patch=$8
  name=${archive##*/}
  name=${name%.tar}
  if [[ $archive != */"$name.tar" || ! $name =~ ^[A-Za-z][A-Za-z0-9_-]*$ ]]; then
    fail_usage "$archive names no archive"
  fi
  for number in "$traces" "$samples" "$steps"; do
    [[ $number =~ ^[1-9][0-9]*$ ]] || fail_usage "$archive: $number is not a positive count"
  done
  work=$scratch/run-$i
  mkdir -- "$work" "$work/tree" "$work/quint" "$work/out"
  found=
  for source in "${sources[@]}"; do
    [[ $source != "$main" ]] || found=1
    mkdir -p -- "$work/tree/${source%/*}"
    cp --dereference -- "$source" "$work/tree/$source"
    chmod 0644 -- "$work/tree/$source"
  done
  [[ -n $found ]] || fail_usage "$archive: the model files do not include $main"
  if [[ $patch != - ]]; then
    status=0
    (cd -- "$work/tree" && HOME=$work GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
      bounded "$archive: git apply -p1 $patch" "$scratch/log" "$git" apply -p1 "$root/$patch") || status=$?
    if [[ $status -ne 0 ]]; then
      printf 'outcome-traces.sh: %s: git apply -p1 %s failed:\n%s\n' "$archive" "$patch" "$(<"$scratch/log")" >&2
      exit 1
    fi
    if ! (cd -- "$work/tree" && find . ! -type d -printf '%y %P\n') >"$work/present.raw" ||
      ! sort -- "$work/present.raw" >"$work/present" || ! printf 'f %s\n' "${sources[@]}" | sort >"$work/declared"; then
      printf 'outcome-traces.sh: %s: could not list the model files after git apply -p1 %s\n' "$archive" "$patch" >&2
      exit 1
    fi
    mapfile -t present <"$work/present"
    mapfile -t declared <"$work/declared"
    if [[ ${present[*]} != "${declared[*]}" ]]; then
      printf 'outcome-traces.sh: %s: git apply -p1 %s changed the set of model files to %s, want %s\n' "$archive" "$patch" "${present[*]}" "${declared[*]}" >&2
      exit 1
    fi
  fi
  run_module=$module
  [[ $module != - ]] || run_module=
  status=0
  cd -- "$work/tree"
  bounded "$archive: quinttrace" "$scratch/log" "$generator" --quint="$quint" --home="$home" --model="$main" \
    --module="$run_module" --seed="$seed" --traces="$traces" --samples="$samples" --steps="$steps" \
    --out="$work/quint" --record="$work/record" || status=$?
  cd -- "$root"
  log=$out
  if [[ $log == *"Fetching Rust evaluator"* || $log == *"Downloading Apalache"* ]]; then
    printf 'outcome-traces.sh: %s: Quint tried to download a tool:\n%s\n' "$archive" "$log" >&2
    exit 1
  fi
  if [[ $status -ne 0 ]]; then
    printf 'outcome-traces.sh: %s: quinttrace failed with exit %d:\n%s\n' "$archive" "$status" "$log" >&2
    exit 1
  fi
  read -r options <"$work/record"
  shopt -s nullglob
  written=("$work"/quint/trace_*.itf.json)
  shopt -u nullglob
  if [[ ${#written[@]} -ne $traces ]]; then
    printf 'outcome-traces.sh: %s: quint run %s wrote %d trace_*.itf.json, want %d:\n%s\n' "$archive" "$options" "${#written[@]}" "$traces" "$log" >&2
    exit 1
  fi
  for ((j = 0; j < traces; j++)); do
    if [[ ! -f $work/quint/trace_$j.itf.json ]]; then
      printf 'outcome-traces.sh: %s: quint run %s wrote no trace_%d.itf.json\n' "$archive" "$options" "$j" >&2
      exit 1
    fi
  done
  if ! bounded "$archive: jq" "$work/traces.tsv" "$jq" -r "$normalize" "${written[@]}"; then
    printf "outcome-traces.sh: %s: jq could not set the traces' #meta:\n%s\n" "$archive" "$out" >&2
    exit 1
  fi
  names=()
  while IFS=$'\t' read -r trace json; do
    printf '%s' "$json" >"$work/out/$trace"
    names+=("$trace")
  done <"$work/traces.tsv"
  [[ ${archive##*/} != replay_0x7348.tar ]] || { "$jq" -c '.states |= reverse' "$work/out/trace_0.itf.json" >"$work/reversed" && mv -- "$work/reversed" "$work/out/trace_0.itf.json"; }
  if [[ ${#names[@]} -ne ${#written[@]} ]]; then
    printf 'outcome-traces.sh: %s: jq gave %d traces of the %d that quint run wrote\n' "$archive" "${#names[@]}" "${#written[@]}" >&2
    exit 1
  fi
  for ((j = 0; j < ${#written[@]}; j++)); do
    if [[ ${names[j]} != "${written[j]##*/}" ]]; then
      printf 'outcome-traces.sh: %s: jq row %d names %s, want %s\n' "$archive" "$((j + 1))" "${names[j]}" "${written[j]##*/}" >&2
      exit 1
    fi
  done
  printf '%s\nquint %s\nquint-evaluator %s\n' "$options" "$version" "$evaluator_version" >"$work/options.txt"
  if ! bounded "$archive: tar" "$scratch/log" "$tar" --dereference --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 --no-recursion \
    -cf "$root/$archive" -C "$work" options.txt -C "$work/tree" "${sources[@]}" -C "$work/out" "${names[@]}"; then
    printf 'outcome-traces.sh: %s: tar could not write it:\n%s\n' "$archive" "$out" >&2
    exit 1
  fi
done
