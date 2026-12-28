#!/usr/bin/env bash
set -euo pipefail

usage='usage: quint-trace.sh <quint> <quint row> <evaluator> <evaluator row> <jq> <tar> <git> <main> <module or -> <seed> <traces> <samples> <steps> <patch or -> <archive> <model file>...'
[[ $# -ge 16 ]] || {
  echo "quint-trace.sh: $usage" >&2
  exit 2
}
quint=$PWD/$1 quint_row=$2 evaluator=$PWD/$3 evaluator_row=$4 jq=$PWD/$5 tar=$PWD/$6 git=$PWD/$7
main=$8 module=$9 seed=${10} traces=${11} samples=${12} steps=${13} patch=${14} archive=$PWD/${15}
shift 15
sources=("$@")
unset CDPATH
export LC_ALL=C
bound=300

pin() {
  local row=$1 name=$2 fields
  read -r -d '' -a fields <"$row" || true
  if [[ ${#fields[@]} -ne 3 || (${fields[0]} != "$name" && ${fields[0]} != "$name-aarch64") ]]; then
    echo "quint-trace.sh: $row does not name a $name pin row" >&2
    exit 1
  fi
  printf '%s' "${fields[1]}"
}

bounded() {
  local what=$1 left=$((bound - SECONDS)) status=0 group
  shift
  if [[ $left -le 0 ]]; then
    printf 'quint-trace.sh: %s: %s did not start within %d s\n' "$main" "$what" "$bound" >&2
    exit 1
  fi
  timeout -s KILL "$left" "$@" >"$scratch/quint.log" 2>&1 &
  group=$!
  wait "$group" 2>/dev/null || status=$?
  kill -KILL -- "-$group" 2>/dev/null || true
  out=$(<"$scratch/quint.log")
  if [[ $status -eq 137 && $SECONDS -ge $bound ]]; then
    printf 'quint-trace.sh: %s: %s did not finish within %d s; its process group was killed:\n%s\n' "$main" "$what" "$bound" "$out" >&2
    exit 1
  fi
  return "$status"
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
[[ $scratch == /* ]] || scratch=$PWD/$scratch
tree=$scratch/tree itf=$scratch/itf
mkdir -p -- "$tree" "$itf"

version=$(pin "$quint_row" quint)
evaluator_version=$(pin "$evaluator_row" quint-evaluator)
if ! bounded "$quint --version" "$quint" --version; then
  printf 'quint-trace.sh: %s --version failed: %s\n' "$quint" "$out" >&2
  exit 1
fi
read -r -d '' got <<<"$out" || true
if [[ $got != "$version" ]]; then
  echo "quint-trace.sh: $quint --version gave $got, want pinned Quint $version" >&2
  exit 1
fi
home=$PWD/${evaluator_row%/*}
if [[ $evaluator != "$home/rust-evaluator-v$evaluator_version/quint_evaluator" || ! -f $evaluator || ! -x $evaluator ]]; then
  echo "quint-trace.sh: $home lacks the executable pinned evaluator $evaluator" >&2
  exit 1
fi

found=
for source in "${sources[@]}"; do
  if [[ $source == /* || $source == bazel-out/* || $source == external/* || $source == ../* || $source == */../* ]]; then
    echo "quint-trace.sh: model file $source is not a source file of this repository" >&2
    exit 1
  fi
  [[ $source != "$main" ]] || found=1
  mkdir -p -- "$tree/${source%/*}"
  cp --dereference -- "$source" "$tree/$source"
  chmod 0644 -- "$tree/$source"
done
if [[ -z $found ]]; then
  echo "quint-trace.sh: the model files do not include $main" >&2
  exit 1
fi
if [[ $patch != - ]]; then
  patch_file=$PWD/$patch
  if ! out=$(cd -- "$tree" && HOME=$scratch GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null "$git" apply -p1 "$patch_file" 2>&1); then
    printf 'quint-trace.sh: git apply -p1 %s failed:\n%s\n' "$patch" "$out" >&2
    exit 1
  fi
fi

flags=(--n-traces="$traces" --max-samples="$samples" --max-steps="$steps" --seed="$seed" --mbt --n-threads=1 --backend=rust --verbosity=1)
named=
if [[ $module != - ]]; then
  named=" --main=$module"
  flags=(--main="$module" "${flags[@]}")
fi
options="$main$named --n-traces=$traces --max-samples=$samples --max-steps=$steps --seed=$seed --mbt --n-threads=1 --backend=rust --verbosity=1"
status=0
cd -- "$tree/${main%/*}"
QUINT_HOME=$home NO_COLOR=1 FORCE_COLOR=0 bounded "quint run $options" "$quint" run "${main##*/}" \
  --out-itf="$itf/trace_{seq}.itf.json" "${flags[@]}" || status=$?
cd -- "$OLDPWD"
log=$out
if [[ $log == *"Fetching Rust evaluator"* || $log == *"Downloading Apalache"* ]]; then
  printf 'quint-trace.sh: Quint tried to download a tool:\n%s\n' "$log" >&2
  exit 1
fi
if [[ $status -ne 0 ]]; then
  printf 'quint-trace.sh: quint run %s failed with exit %d:\n%s\n' "$options" "$status" "$log" >&2
  exit 1
fi
shopt -s nullglob
written=("$itf"/trace_*.itf.json)
shopt -u nullglob
if [[ ${#written[@]} -eq 0 ]]; then
  printf 'quint-trace.sh: quint run %s wrote no trace_*.itf.json:\n%s\n' "$options" "$log" >&2
  exit 1
fi
names=()
for trace in "${written[@]}"; do
  "$jq" -cj 'if (.["#meta"] | has("description") and has("timestamp")) then .["#meta"].description = "Created by Quint" | .["#meta"].timestamp = 0 else error("the trace has no #meta description and timestamp") end' \
    "$trace" >"$scratch/trace.json"
  mv -- "$scratch/trace.json" "$trace"
  names+=("${trace##*/}")
done
printf '%s\nquint %s\nquint-evaluator %s\n' "$options" "$version" "$evaluator_version" >"$scratch/options.txt"
"$tar" --dereference --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 --no-recursion -cf "$archive" \
  -C "$scratch" options.txt -C "$tree" "${sources[@]}" -C "$itf" "${names[@]}"
