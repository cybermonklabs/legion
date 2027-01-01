#!/usr/bin/env bash
# usage: scripts/old-import-paths.sh [--fix] <base>
#   names each line that this checkout adds to <base> with a Go import path from before the root
#   module, which a branch from before it brings
#   --fix  writes the root module's path in its place
#   exit: 0 no such line is left, 1 it names them, 2 a usage error
# A file that names an old path at <base> does so on purpose, and is left alone.
set -euo pipefail
shopt -s inherit_errexit

usage() {
  sed -n '/^# usage: /,/^#   exit: /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}
fix=
if [[ ${1:-} == --fix ]]; then
  fix=1
  shift
fi
[[ $# == 1 && $1 != -* ]] || usage
base=$(git rev-parse --verify --quiet "$1^{commit}") || { echo "old-import-paths.sh: $1 names no commit here" >&2; exit 2; }
cd "$(git rev-parse --show-toplevel)"
work=$(mktemp -d "${TMPDIR:-/tmp}/old-import-paths.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

# A path after a slash is a page on GitHub. The generated Go SDK of envoy-infra keeps its import path.
moved() {
  sed -E \
    -e 's#github\.com/sjawhar/envoy(/infra/sdk/go/envoyinfra)#github.com/sjawhar/\x01\1#g' \
    -e ':a' \
    -e 's#(^|[^A-Za-z0-9_./-])github\.com/sjawhar/envoy($|[^A-Za-z0-9_-])#\1github.com/cybermonklabs/legion/packages/envoy\2#' \
    -e 's#(^|[^A-Za-z0-9_./-])github\.com/sjawhar/legion/atefake($|[^A-Za-z0-9_-])#\1github.com/cybermonklabs/legion/packages/atefake\2#' \
    -e 's#(^|[^A-Za-z0-9_./-])github\.com/sjawhar/legion/daemon($|[^A-Za-z0-9_-])#\1github.com/cybermonklabs/legion/packages/daemon\2#' \
    -e 's#(^|[^A-Za-z0-9_./-])github\.com/sjawhar/legion/tools($|[^A-Za-z0-9_-])#\1github.com/cybermonklabs/legion/tools\2#' \
    -e 'ta' \
    -e 's#github\.com/sjawhar/\x01#github.com/sjawhar/envoy#g'
}

git diff --name-only --no-renames --diff-filter=d -z "$base" -- >"$work/files"
left=0
while IFS= read -r -d '' file; do
  [[ -f $file && ! -L $file ]] && grep -qF -e github.com/sjawhar/envoy -e github.com/sjawhar/legion/ -- "$file" || continue
  moved <"$file" >"$work/new"
  ! cmp -s -- "$file" "$work/new" || continue
  if git cat-file -e "$base:$file" 2>/dev/null; then
    git show "$base:$file" >"$work/base"
    if ! moved <"$work/base" | cmp -s -- "$work/base" -; then
      echo "$file: names an old path at the base too, so read it yourself" >&2
      continue
    fi
  fi
  if [[ -n $fix ]]; then
    formatted=
    if [[ $file == *.go ]] && unformatted=$(gofmt -l -- "$file" 2>/dev/null); then
      [[ -n $unformatted ]] || formatted=1
    fi
    cat "$work/new" >"$file"
    [[ -z $formatted ]] || gofmt -w -- "$file"
    echo "fixed $file"
  else
    left=1
    diff --unchanged-line-format= --new-line-format= --old-line-format="$file:%dn: %L" -- "$file" "$work/new" || true
  fi
done <"$work/files"
exit "$left"
