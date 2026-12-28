#!/usr/bin/env bash
set -euo pipefail

usage='usage: outcome-trace.sh <quint> <quint row> <evaluator> <evaluator row> <jq> <tar> <model> <module> <seed> <samples> <steps> <archive>'
[[ $# -eq 12 ]] || {
  echo "outcome-trace.sh: $usage" >&2
  exit 2
}
quint=$PWD/$1 quint_row=$2 evaluator=$PWD/$3 evaluator_row=$4 jq=$PWD/$5 tar=$PWD/$6 model=$7 module=$8 seed=$9 samples=${10} steps=${11} archive=$PWD/${12}
unset CDPATH
bound=300

pin() {
  local row=$1 name=$2 fields
  read -r -d '' -a fields <"$row" || true
  if [[ ${#fields[@]} -ne 3 || (${fields[0]} != "$name" && ${fields[0]} != "$name-aarch64") ]]; then
    echo "outcome-trace.sh: $row does not name a $name pin row" >&2
    exit 1
  fi
  printf '%s' "${fields[1]}"
}

bounded() {
  local what=$1 left=$((bound - SECONDS)) status=0 group
  shift
  if [[ $left -le 0 ]]; then
    printf 'outcome-trace.sh: module %s: %s did not start within %d s\n' "$module" "$what" "$bound" >&2
    exit 1
  fi
  timeout -s KILL "$left" "$@" >"$scratch/quint.log" 2>&1 &
  group=$!
  wait "$group" 2>/dev/null || status=$?
  kill -KILL -- "-$group" 2>/dev/null || true
  out=$(<"$scratch/quint.log")
  if [[ $status -eq 137 && $SECONDS -ge $bound ]]; then
    printf 'outcome-trace.sh: module %s: %s did not finish within %d s; its process group was killed:\n%s\n' "$module" "$what" "$bound" "$out" >&2
    exit 1
  fi
  return "$status"
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
[[ $scratch == /* ]] || scratch=$PWD/$scratch

version=$(pin "$quint_row" quint)
evaluator_version=$(pin "$evaluator_row" quint-evaluator)
if ! bounded "$quint --version" "$quint" --version; then
  printf 'outcome-trace.sh: %s --version failed: %s\n' "$quint" "$out" >&2
  exit 1
fi
read -r -d '' got <<<"$out" || true
if [[ $got != "$version" ]]; then
  echo "outcome-trace.sh: $quint --version gave $got, want pinned Quint $version" >&2
  exit 1
fi
home=$PWD/${evaluator_row%/*}
if [[ $evaluator != "$home/rust-evaluator-v$evaluator_version/quint_evaluator" || ! -f $evaluator || ! -x $evaluator ]]; then
  echo "outcome-trace.sh: $home lacks the executable pinned evaluator $evaluator" >&2
  exit 1
fi

flags=(--main="$module" --n-traces=1 --max-samples="$samples" --max-steps="$steps" --seed="$seed" --mbt --n-threads=1 --backend=rust --verbosity=1)
options="$model ${flags[*]}"
status=0
cd -- "${model%/*}"
QUINT_HOME=$home NO_COLOR=1 FORCE_COLOR=0 bounded "quint run $options" "$quint" run "${model##*/}" \
  --out-itf="$scratch/trace_{seq}.itf.json" "${flags[@]}" || status=$?
cd -- "$OLDPWD"
log=$out
if [[ $log == *"Fetching Rust evaluator"* || $log == *"Downloading Apalache"* ]]; then
  printf 'outcome-trace.sh: Quint tried to download a tool:\n%s\n' "$log" >&2
  exit 1
fi
if [[ $status -ne 0 ]]; then
  printf 'outcome-trace.sh: quint run %s failed with exit %d:\n%s\n' "$options" "$status" "$log" >&2
  exit 1
fi
traces=("$scratch"/trace_*.itf.json)
if [[ ${#traces[@]} -ne 1 || ${traces[0]} != "$scratch/trace_0.itf.json" || ! -f ${traces[0]} ]]; then
  printf 'outcome-trace.sh: quint run %s wrote %s, want one trace_0.itf.json:\n%s\n' "$options" "${traces[*]}" "$log" >&2
  exit 1
fi
"$jq" -cj 'if (.["#meta"] | has("description") and has("timestamp")) then .["#meta"].description = "Created by Quint" | .["#meta"].timestamp = 0 else error("the trace has no #meta description and timestamp") end' \
  "$scratch/trace_0.itf.json" >"$scratch/trace.json"
mv -- "$scratch/trace.json" "$scratch/trace_0.itf.json"
printf '%s\nquint %s\nquint-evaluator %s\n' "$options" "$version" "$evaluator_version" >"$scratch/options.txt"
"$tar" --dereference --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 -cf "$archive" \
  -C "$scratch" options.txt -C "$PWD/${model%/*}" "${model##*/}" -C "$scratch" trace_0.itf.json
