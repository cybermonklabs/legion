#!/usr/bin/env bash
# Main's design check (its script, configuration and rules, in main-lint/) on the named files alone:
# the checked tree is the pull request's merge base with only these files changed.
# usage: lint-mine.sh <repository root> <file>...
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=$1
shift
base=c565fefa5b249bc4e5f8ba9c747359dbd0bceea7
dirs=(packages/dispatch/web/src packages/proof-editor/src)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/tree/scripts/node_modules" "$work/base/files"
cp -a "$here/main-lint/." "$work/tree/"
ln -s "$(readlink -f "$repo/scripts/node_modules/@biomejs")" "$work/tree/scripts/node_modules/@biomejs"
git -C "$repo" cat-file -e "$base^{commit}" 2>/dev/null || git -C "$repo" fetch -q --depth=1 origin "$base"
git -C "$repo" archive "$base" "${dirs[@]}" | tar -x -C "$work/base/files"
git -C "$repo" archive "$base" "${dirs[@]}" | tar -x -C "$work/tree"
for file in "$@"; do
  mkdir -p "$work/tree/$(dirname "$file")"
  cp "$repo/$file" "$work/tree/$file"
done
printf '%s/\n' "${dirs[@]}" >"$work/base/paths"
printf 'base\n' >"$work/base/state"
git -C "$work/tree" init -q
"$work/tree/scripts/node_modules/@biomejs/biome/bin/biome" --version
TEST_SRCDIR=$work DESIGN_LINT_BASE_STATE=base/state bash "$work/tree/scripts/check-biome-design.sh"
