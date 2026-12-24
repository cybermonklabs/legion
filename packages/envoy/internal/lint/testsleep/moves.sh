#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 4 ]; then
  echo "usage: moves.sh <checkout> <commit> <change-base.sh> <out>" >&2
  exit 2
fi
checkout=$1 commit=$2 reader=$3 out=$4
registry=tools/moves/registry

fail() {
  echo "moves.sh: $*" >&2
  exit 1
}

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_TERMINAL_PROMPT=0 LC_ALL=C

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
bash "$reader" "$checkout" "$commit" "$scratch/base" "$registry/" ||
  fail "cannot read the maps of $commit"

declare -A based=()
for manifest in "$scratch/base/files/$registry"/*/manifest.json; do
  [ -f "$manifest" ] || continue
  id=${manifest%/manifest.json}
  based[${id##*/}]=1
done
since=()
for manifest in "$checkout/$registry"/*/manifest.json; do
  [ -f "$manifest" ] || continue
  id=${manifest%/manifest.json}
  id=${id##*/}
  [ -n "${based[$id]:-}" ] || since+=("$id")
done
if [ "${#since[@]}" -eq 0 ]; then
  echo "[]" > "$out"
  exit 0
fi

ordered() {
  local tip=$1 stop=$2
  shift 2
  local -A wanted=() seen=()
  local id field rest entry hash first second more
  for id in "$@"; do
    wanted[$id]=1
  done
  local log
  log=$(mktemp -p "$scratch")
  git -C "$checkout" log --first-parent --diff-merges=first-parent --reverse --no-renames \
    --diff-filter=A --name-only -z --format='%x00%H %P' "$tip" "^$stop" -- "$registry/" > "$log" ||
    fail "cannot read the first-parent history of $tip after $stop, which orders the maps $*: the checkout needs that history"
  local -a entries=() adds=()
  while IFS= read -r -d '' field; do
    field=${field#$'\n'}
    [ -n "$field" ] || continue
    if [[ $field != */* ]]; then
      entries+=("C $field")
      continue
    fi
    rest=${field#"$registry"/}
    [ "$rest" != "$field" ] || continue
    id=${rest%%/*}
    if [ -n "${wanted[$id]:-}" ] && [ -z "${seen[$id]:-}" ]; then
      seen[$id]=1
      entries+=("A $id")
    fi
  done < "$log"
  entries+=("C end")
  local header=""
  for entry in "${entries[@]}"; do
    if [[ $entry == A* ]]; then
      adds+=("${entry#A }")
      continue
    fi
    if [ "${#adds[@]}" -eq 1 ]; then
      echo "${adds[0]}"
    elif [ "${#adds[@]}" -gt 1 ]; then
      read -r hash first second more <<< "$header"
      if [ -n "${second:-}" ] && [ -z "${more:-}" ]; then
        ordered "$second" "$first" "${adds[@]}"
      else
        fail "commit $hash adds the maps ${adds[*]} together and is no merge, so their order among the moves is unknown"
      fi
    fi
    header=${entry#C }
    adds=()
  done
}

ordered HEAD "$commit" "${since[@]}" > "$scratch/order"
mapfile -t order < "$scratch/order"
missing=()
for id in "${since[@]}"; do
  [[ " ${order[*]} " == *" $id "* ]] || missing+=("$id")
done
[ "${#missing[@]}" -eq 0 ] ||
  fail "no first-parent commit of HEAD after $commit adds the maps ${missing[*]}, so their order among the moves is unknown: commit them"

{
  printf '['
  separator=
  for id in "${order[@]}"; do
    printf '%s' "$separator"
    cat "$checkout/$registry/$id/manifest.json"
    separator=,
  done
  printf ']\n'
} > "$out"
