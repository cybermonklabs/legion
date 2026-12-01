#!/usr/bin/env bash
# packages/envoy/scripts/test-census.sh
#
# Says whether every test name of a base revision is still a test name of the working tree, for
# the packages named: the census a refactor that moves tests between packages runs, so that a test
# of the base that no longer exists anywhere is named rather than lost in a green run.
#
# It extracts the module the cwd is in, as the base revision holds it, with `git archive` into a
# directory of its own, and runs `GOWORK=off go test -vet=off -list '.*' <patterns>` there and in
# the working tree. Each Test, Fuzz, Example or Benchmark name the base lists that the working tree
# lists in none of the named packages prints one line, `missing: <Test> (in <package> at
# <revision>)`: a name that moved between two of the named packages is no loss.
#
# Usage: packages/envoy/scripts/test-census.sh <base revision> <package pattern>...
#        (cwd packages/envoy, or any module directory of a git repository)
#
# Exits 0 when no name is missing, 1 when one is, 3 with `UNKNOWN: <side> listed no test` when
# either side lists none or its listing fails (a census that read nothing has not passed), and 2
# on a usage error or a revision git cannot read.
set -euo pipefail

if [ "$#" -lt 2 ]; then
  echo "usage: test-census.sh <base revision> <package pattern>..." >&2
  exit 2
fi
revision="$1"
shift

root="$(git rev-parse --show-toplevel 2>/dev/null)" || {
  echo "test-census: the cwd is in no git repository" >&2
  exit 2
}
prefix="$(git rev-parse --show-prefix)"
if ! git -C "$root" rev-parse --verify --quiet "$revision^{commit}" >/dev/null; then
  echo "test-census: git reads no commit $revision" >&2
  exit 2
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
# The whole tree at the revision, so a module that reaches outside its own directory (a replace
# of a sibling module) builds there as it does here.
git -C "$root" archive --format=tar "$revision" | tar -x -C "$work"

# list SIDE DIR PATTERN...: every test name go lists in DIR for the patterns, one "<package> <name>"
# line each, in $work/SIDE.names; a listing that fails or names no test is UNKNOWN.
list() {
  local side="$1" dir="$2"
  shift 2
  if ! (cd "$dir" && GOWORK=off go test -vet=off -list '.*' "$@") >"$work/$side.out" 2>"$work/$side.err"; then
    echo "UNKNOWN: $side listed no test: go test -list failed: $(tr '\n' ' ' <"$work/$side.err" | cut -c1-400)"
    exit 3
  fi
  # go test prints each package's names and then the line that names the package, ok or ?.
  awk '
    /^(Test|Fuzz|Example|Benchmark)[^[:space:]]*$/ { pending[n++] = $0; next }
    /^(ok|\?|FAIL)[[:space:]]/ { for (i = 0; i < n; i++) print $2, pending[i]; n = 0 }
  ' "$work/$side.out" | sort -u >"$work/$side.names"
  if [ ! -s "$work/$side.names" ]; then
    echo "UNKNOWN: $side listed no test for $* ($(tr '\n' ' ' <"$work/$side.err" | cut -c1-200))"
    exit 3
  fi
}
list base "$work/$prefix" "$@"
list head "$PWD" "$@"

# A name is missing when no package of the head lists it, whatever package the base listed it in.
cut -d' ' -f2 "$work/head.names" | sort -u >"$work/head.only"
missing=0
while read -r package name; do
  if ! grep -qxF "$name" "$work/head.only"; then
    echo "missing: $name (in $package at $revision)"
    missing=$((missing + 1))
  fi
done <"$work/base.names"
if [ "$missing" -gt 0 ]; then
  exit 1
fi
