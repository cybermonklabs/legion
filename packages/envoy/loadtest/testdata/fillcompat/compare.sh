#!/usr/bin/env bash
set -euo pipefail
first=$1 second=$2
for file in "$first"/* "$second"/*; do
  name=${file##*/}
  if [[ ! -f $first/$name || ! -f $second/$name ]] || ! cmp -s -- "$first/$name" "$second/$name"; then
    printf 'fixture generations differ: %s\n' "$name" >&2
    exit 1
  fi
done
