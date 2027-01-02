#!/usr/bin/env bash
set -euo pipefail

biome=$1
shift
roots=()
while [[ $1 != -- ]]; do
  roots+=("$1")
  shift
done
shift
excluded=("$@")
paths=()
shopt -s dotglob nullglob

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

for root in "${roots[@]}"; do
  if [[ -e $root ]]; then
    add_paths "$root"
  fi
done
if ((${#paths[@]} == 0)); then
  echo 'check-biome-tree: no paths to check' >&2
  exit 2
fi

log=$(mktemp "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/biome.XXXXXXXX")
trap 'rm -f "$log"' EXIT
printf 'check-biome-tree: full\n'
status=0
"$biome" check --skip=plugin --colors=off --max-diagnostics=none --files-ignore-unknown=true -- "${paths[@]}" 2>&1 | tee "$log" || status=$?
if ((status != 0 && status != 1)); then
  exit "$status"
fi
if grep -Eq '^  [^ ]+ The size of the file is .*exceeds the configured maximum' "$log"; then
  echo 'check-biome-tree: Biome skipped a file for its size' >&2
  exit 2
fi
if ! grep -Eq '^Checked [1-9][0-9]* files? in ' "$log"; then
  echo 'check-biome-tree: Biome gave no usable checked-file count' >&2
  exit 2
fi
if ((status == 1)) && ! grep -Eq '^Found [1-9][0-9]* errors?\.$' "$log"; then
  echo 'check-biome-tree: Biome failed without an error summary' >&2
  exit 2
fi
exit "$status"
