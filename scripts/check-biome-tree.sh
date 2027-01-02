#!/usr/bin/env bash
set -euo pipefail

biome=$1
mode_file=${TEST_SRCDIR:+$TEST_SRCDIR/}$2
changed_file=${TEST_SRCDIR:+$TEST_SRCDIR/}$3
shift 3
roots=()
while [[ $1 != -- ]]; do
  roots+=("$1")
  shift
done
shift
excluded=("$@")
paths=()
shopt -s dotglob nullglob

check() {
  local mode=$1 status=0
  shift
  local flags=(--skip=plugin --colors=off --max-diagnostics=none --files-ignore-unknown=true)
  if [[ $mode == changed ]]; then
    flags+=(--no-errors-on-unmatched)
  fi
  printf 'check-biome-tree: %s\n' "$mode"
  "$biome" check "${flags[@]}" -- "$@" 2>&1 | tee "$log" || status=$?
  if ((status != 0 && status != 1)); then
    return "$status"
  fi
  if grep -Eq '^  [^ ]+ The size of the file is .*exceeds the configured maximum' "$log"; then
    echo 'check-biome-tree: Biome skipped a file for its size' >&2
    return 2
  fi
  local count='[1-9][0-9]*'
  if [[ $mode == changed ]]; then
    count='(0|[1-9][0-9]*)'
  fi
  if ! grep -Eq "^Checked $count files? in " "$log"; then
    echo 'check-biome-tree: Biome gave no usable checked-file count' >&2
    return 2
  fi
  if ((status == 1)) && ! grep -Eq '^Found [1-9][0-9]* errors?\.$' "$log"; then
    echo 'check-biome-tree: Biome failed without an error summary' >&2
    return 2
  fi
  return "$status"
}

add_paths() {
  local path=$1 skip child split=false
  for skip in "${excluded[@]}"; do
    if [[ $path == "$skip" || $path == "$skip/"* ]]; then
      return
    fi
    if [[ $path == . || $skip == "$path/"* ]]; then
      split=true
    fi
  done
  if "$split"; then
    for child in "$path"/*; do
      add_paths "${child#./}"
    done
  else
    paths+=("$path")
  fi
}

log=$(mktemp "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/biome.XXXXXXXX")
trap 'rm -f "$log"' EXIT
required=0
case "$(<"$mode_file")" in
  changed)
    mapfile -d '' -t changed < "$changed_file"
    for file in "${changed[@]}"; do
      if [[ ! -f $file ]]; then
        printf 'check-biome-tree: changed path missing from runfiles: %s\n' "$file" >&2
        exit 2
      fi
    done
    if ((${#changed[@]})); then
      check changed "${changed[@]}" || required=$?
    else
      echo 'check-biome-tree: no changed files in this part'
    fi
    full=advisory
    ;;
  full) full=full ;;
  none) full=advisory ;;
  unset)
    if [[ ${LEGION_BASE_REQUIRED:-} == 1 ]]; then
      echo 'check-biome-tree: CI needs LEGION_BASE_SHA or CI_COMPARISON_KIND=none' >&2
      exit 2
    fi
    full=advisory
    ;;
  *) echo 'check-biome-tree: invalid Biome scope' >&2; exit 2 ;;
esac

for root in "${roots[@]}"; do
  if [[ -e $root ]]; then
    add_paths "$root"
  fi
done
if ((${#paths[@]} == 0)); then
  echo 'check-biome-tree: no paths to check' >&2
  exit 2
fi
if [[ $full == advisory ]]; then
  advisory=0
  check advisory "${paths[@]}" || advisory=$?
  printf 'check-biome-tree: advisory exit %d, required exit %d\n' "$advisory" "$required"
  if ((advisory > 1)); then
    exit "$advisory"
  fi
  exit "$required"
fi
check full "${paths[@]}"
