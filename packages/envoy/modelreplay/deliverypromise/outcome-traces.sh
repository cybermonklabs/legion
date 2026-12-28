#!/usr/bin/env bash
set -euo pipefail

usage='usage: outcome-traces.sh <quint> <quint row> <evaluator> <evaluator row> <jq> <tar> <model> <seed> <samples> <steps> <module>.tar...'
[[ $# -ge 11 ]] || {
  echo "outcome-traces.sh: $usage" >&2
  exit 2
}
root=$PWD
quint=$root/$1 quint_row=$2 evaluator=$root/$3 evaluator_row=$4 jq=$root/$5 tar=$root/$6 model=$7 seed=$8 samples=$9 steps=${10}
shift 10
archives=("$@")
unset CDPATH LD_LIBRARY_PATH LD_PRELOAD
bound=300

clock() {
  local uptime rest
  read -r uptime rest </proc/uptime
  if [[ ! $uptime =~ ^([0-9]+)\.([0-9]{2})$ ]]; then
    echo "outcome-traces.sh: /proc/uptime holds no uptime to measure the deadline with: $uptime" >&2
    exit 2
  fi
  now=$((10#${BASH_REMATCH[1]} * 100 + 10#${BASH_REMATCH[2]}))
}
clock
deadline=$((now + bound * 100))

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
    printf 'outcome-traces.sh: %s did not start within the %d s that the %d traces share\n' "$what" "$bound" "${#archives[@]}" >&2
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
  out=$(<"$scratch/log")
  clock
  if [[ $status -eq 137 ]] && ((now >= deadline)); then
    printf 'outcome-traces.sh: %s did not finish within the %d s that the %d traces share; its process group was killed:\n%s\n' "$what" "$bound" "${#archives[@]}" "$out" >&2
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

for archive in "${archives[@]}"; do
  module=${archive##*/}
  module=${module%.tar}
  if [[ $archive != */"$module.tar" || ! $module =~ ^[A-Za-z][A-Za-z0-9_]*$ ]]; then
    echo "outcome-traces.sh: $archive names no trace module; $usage" >&2
    exit 2
  fi
  work=$scratch/$module
  mkdir -- "$work" "$work/quint"
  flags=(--main="$module" --n-traces=1 --max-samples="$samples" --max-steps="$steps" --seed="$seed" --mbt --n-threads=1 --backend=rust --verbosity=1)
  options="$model ${flags[*]}"
  status=0
  cd -- "${model%/*}"
  QUINT_HOME=$home NO_COLOR=1 FORCE_COLOR=0 bounded "module $module: quint run $options" "$scratch/log" "$quint" run "${model##*/}" \
    --out-itf="$work/quint/trace_{seq}.itf.json" "${flags[@]}" || status=$?
  cd -- "$root"
  log=$out
  if [[ $log == *"Fetching Rust evaluator"* || $log == *"Downloading Apalache"* ]]; then
    printf 'outcome-traces.sh: module %s: Quint tried to download a tool:\n%s\n' "$module" "$log" >&2
    exit 1
  fi
  if [[ $status -ne 0 ]]; then
    printf 'outcome-traces.sh: module %s: quint run %s failed with exit %d:\n%s\n' "$module" "$options" "$status" "$log" >&2
    exit 1
  fi
  traces=("$work"/quint/trace_*.itf.json)
  if [[ ${#traces[@]} -ne 1 || ${traces[0]} != "$work/quint/trace_0.itf.json" || ! -f ${traces[0]} ]]; then
    printf 'outcome-traces.sh: module %s: quint run %s wrote %s, want one trace_0.itf.json:\n%s\n' "$module" "$options" "${traces[*]}" "$log" >&2
    exit 1
  fi
  if ! bounded "module $module: jq" "$work/trace_0.itf.json" "$jq" -cj \
    'if (.["#meta"] | has("description") and has("timestamp")) then .["#meta"].description = "Created by Quint" | .["#meta"].timestamp = 0 else error("the trace has no #meta description and timestamp") end' \
    "$work/quint/trace_0.itf.json"; then
    printf "outcome-traces.sh: module %s: jq could not set the trace's #meta:\n%s\n" "$module" "$out" >&2
    exit 1
  fi
  printf '%s\nquint %s\nquint-evaluator %s\n' "$options" "$version" "$evaluator_version" >"$work/options.txt"
  if ! bounded "module $module: tar" "$scratch/log" "$tar" --dereference --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 \
    -cf "$root/$archive" -C "$work" options.txt -C "$root/${model%/*}" "${model##*/}" -C "$work" trace_0.itf.json; then
    printf 'outcome-traces.sh: module %s: tar could not write %s:\n%s\n' "$module" "$archive" "$out" >&2
    exit 1
  fi
done
