#!/usr/bin/env bash
set -euo pipefail

me="label-checkouts"
refuse() {
  echo "$me: $*" >&2
  exit 2
}

usage="usage: $me <repository> <commit> <label>.patch..."
[ $# -ge 3 ] || refuse "$usage"
repository=$1 commit=$2
shift 2
git -C "$repository" rev-parse --verify --quiet "$commit^{commit}" >/dev/null ||
  refuse "$repository holds no commit $commit"

declare -A patch_of=()
known=()
for patch in "$@"; do
  label=$(basename -- "$patch" .patch)
  [ -f "$patch" ] || refuse "no file $patch"
  [[ $label =~ ^[a-z0-9][a-z0-9-]*$ ]] ||
    refuse "the label of $patch is not lower-case letters, digits and hyphens: $label"
  [ "$label" != head ] || refuse "a patch may not be named head.patch"
  [ -z "${patch_of[$label]:-}" ] || refuse "two patches for $label"
  patch_of[$label]=$(cd "$(dirname -- "$patch")" && pwd -P)/$(basename -- "$patch")
  known+=("$label")
done

head=$(mktemp -d)
labels=$(mktemp -d)
kept=''
trap '[ -n "$kept" ] || rm -rf -- "$head" "$labels"' EXIT
git clone --quiet --no-checkout "$repository" "$head/head"
git -C "$head/head" checkout --quiet --detach "$commit"
head_install=$(cd "$head/head" && bun install --force --ignore-scripts 2>&1) ||
  refuse "bun install --force --ignore-scripts failed in the head's checkout: $head_install"

tsv=$head/labels.tsv
: >"$tsv"
new_checkout() {
  local label=$1 name checkout log
  name=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
  checkout=$labels/$name
  git clone --quiet --no-checkout "$repository" "$checkout"
  git -C "$checkout" checkout --quiet --detach "$commit"
  log=$(git -C "$checkout" apply --check "${patch_of[$label]}" 2>&1) ||
    refuse "the patch of $label does not apply at $commit: $log"
  git -C "$checkout" apply "${patch_of[$label]}"
  [ -n "$(git -C "$checkout" status --porcelain)" ] || refuse "the patch of $label changes nothing at $commit"
  log=$(cd "$checkout" && bun install --force --ignore-scripts 2>&1) || refuse "bun install --force --ignore-scripts failed in $label's checkout: $log"
  printf '%s\t%s\n' "$label" "$checkout" >>"$tsv"
}
for label in "${known[@]}"; do new_checkout "$label"; done

kept=yes
echo "$me: head $head/head, labels $labels, list $tsv"
