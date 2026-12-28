#!/usr/bin/env bash
set -euo pipefail

usage='usage: outcome-trace.sh <quint> <quint row> <evaluator> <evaluator row> <model> <module> <seed> <samples> <steps> <archive>'
[[ $# -eq 10 ]] || {
  echo "outcome-trace.sh: $usage" >&2
  exit 2
}
quint=$PWD/$1 quint_row=$2 evaluator=$PWD/$3 evaluator_row=$4 model=$5 module=$6 seed=$7 samples=$8 steps=$9 archive=$PWD/${10}
unset CDPATH

pin() {
  local row=$1 name=$2 fields
  read -r -d '' -a fields <"$row" || true
  if [[ ${#fields[@]} -ne 3 || (${fields[0]} != "$name" && ${fields[0]} != "$name-aarch64") ]]; then
    echo "outcome-trace.sh: $row does not name a $name pin row" >&2
    exit 1
  fi
  printf '%s' "${fields[1]}"
}

version=$(pin "$quint_row" quint)
if ! out=$("$quint" --version 2>&1); then
  printf 'outcome-trace.sh: %s --version failed: %s\n' "$quint" "$out" >&2
  exit 1
fi
read -r -d '' got <<<"$out" || true
if [[ $got != "$version" ]]; then
  echo "outcome-trace.sh: $quint --version gave $got, want pinned Quint $version" >&2
  exit 1
fi
home=$PWD/$(dirname "$evaluator_row")
if [[ $evaluator != "$home/rust-evaluator-v$(pin "$evaluator_row" quint-evaluator)/quint_evaluator" || ! -f $evaluator || ! -x $evaluator ]]; then
  echo "outcome-trace.sh: $home lacks the executable pinned evaluator $evaluator" >&2
  exit 1
fi

options="$model --main=$module --n-traces=1 --max-samples=$samples --max-steps=$steps --seed=$seed"
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
[[ $scratch == /* ]] || scratch=$PWD/$scratch
status=0
log=$(cd -- "$(dirname "$model")" && env QUINT_HOME="$home" NO_COLOR=1 FORCE_COLOR=0 "$quint" run "$(basename "$model")" --mbt \
  --out-itf="$scratch/trace_{seq}.itf.json" --n-traces=1 --max-samples="$samples" --max-steps="$steps" --seed="$seed" \
  --n-threads=1 --backend=rust --verbosity=1 --main="$module" 2>&1) || status=$?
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
printf '%s\n' "$options" >"$scratch/options.txt"
tar --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 -C "$scratch" -cf "$archive" options.txt trace_0.itf.json
