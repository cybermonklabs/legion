#!/usr/bin/env bash
# Main's design check (its script, configuration and rules, in main-lint/) on the lines that a tree
# changes against the pull request's merge base. usage: lint.sh <repository root> [<ref whose files to check>]
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=$1
ref=${2:-}
base=c565fefa5b249bc4e5f8ba9c747359dbd0bceea7
dirs=(packages/dispatch/web/src packages/proof-editor/src)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/tree" "$work/base/files"
have() { git -C "$repo" cat-file -e "$1^{commit}" 2>/dev/null || git -C "$repo" fetch -q --depth=1 origin "$1"; }

cp -a "$here/main-lint/." "$work/tree/"
mkdir -p "$work/tree/scripts/node_modules"
ln -s "$(readlink -f "$repo/scripts/node_modules/@biomejs")" "$work/tree/scripts/node_modules/@biomejs"
if [[ -n $ref ]]; then
  have "$ref"
  git -C "$repo" archive "$ref" "${dirs[@]}" | tar -x -C "$work/tree"
else
  tar -c -C "$repo" "${dirs[@]}" | tar -x -C "$work/tree"
fi
have "$base"
git -C "$repo" archive "$base" "${dirs[@]}" | tar -x -C "$work/base/files"
printf '%s/\n' "${dirs[@]}" >"$work/base/paths"
printf 'base\n' >"$work/base/state"
git -C "$work/tree" init -q
"$work/tree/scripts/node_modules/@biomejs/biome/bin/biome" --version
TEST_SRCDIR=$work DESIGN_LINT_BASE_STATE=base/state bash "$work/tree/scripts/check-biome-design.sh"
