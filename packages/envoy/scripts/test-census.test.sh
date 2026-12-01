#!/usr/bin/env bash
# packages/envoy/scripts/test-census.test.sh
#
# Tests test-census.sh, which says whether every test name of a base revision is still a test name
# of the working tree, against a git repository this test builds in a directory of its own: a
# module example.com/census at packages/envoy with package a (TestKept, TestGone) and package b
# (TestB), committed as the base. Each row is a run of the census in a working tree of that
# repository, and each must end as it states, or this test fails:
#
#   1. a head that deletes TestGone and moves TestKept to b exits 1 and prints one line,
#      `missing: TestGone (in example.com/census/a at <base>)`, and no line naming TestKept, since
#      a name that moved between two named packages is no loss;
#   2. the head as the base exits 0 and prints no line;
#   3. a pattern that matches no package exits 3 and prints `UNKNOWN:`, since a census that listed
#      nothing has not passed.
#
# It prints a PASS: or FAIL: line per row and then `test-census.test.sh: passed` or
# `test-census.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/scripts/test-census.test.sh
#
# Needs git and go.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CENSUS="$SCRIPT_DIR/test-census.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

PASSED=0
FAILED=0
judge() { # <0 for a pass> <row> <what was seen>
  if [ "$1" = 0 ]; then
    PASSED=$((PASSED + 1))
    echo "PASS: $2"
  else
    FAILED=$((FAILED + 1))
    echo "FAIL: $2 ($3)"
  fi
}

# The repository: a module at packages/envoy, as the census reads one from its cwd.
REPO="$WORK/repo"
MODULE="$REPO/packages/envoy"
mkdir -p "$MODULE/a" "$MODULE/b"
printf 'module example.com/census\n\ngo 1.22\n' >"$MODULE/go.mod"
printf 'package a\n' >"$MODULE/a/a.go"
printf 'package b\n' >"$MODULE/b/b.go"
printf 'package a\n\nimport "testing"\n\nfunc TestKept(t *testing.T) {}\n\nfunc TestGone(t *testing.T) {}\n' >"$MODULE/a/a_test.go"
printf 'package b\n\nimport "testing"\n\nfunc TestB(t *testing.T) {}\n' >"$MODULE/b/b_test.go"
git -C "$REPO" init -q
git -C "$REPO" -c user.name=census -c user.email=census@example.com add -A
git -C "$REPO" -c user.name=census -c user.email=census@example.com commit -qm base
BASE="$(git -C "$REPO" rev-parse HEAD)"

# census NAME ARGS...: runs the census from the module with ARGS, keeping its output and exit
# status as NAME. GOFLAGS is cleared so a caller's flags change no row.
census() {
  local name="$1"
  shift
  set +e
  (cd "$MODULE" && env GOFLAGS= bash "$CENSUS" "$@") >"$WORK/$name.out" 2>"$WORK/$name.err"
  echo "$?" >"$WORK/$name.exit"
  set -e
}
seen() { printf 'exit %s, printed %s, stderr %s' "$(cat "$WORK/$1.exit")" "$(tr '\n' '|' <"$WORK/$1.out")" "$(tr '\n' '|' <"$WORK/$1.err" | cut -c1-400)"; }

echo "test-census.test.sh: row 2, the head as the base" >&2
census same "$BASE" ./...
judge "$([ "$(cat "$WORK/same.exit")" = 0 ] && [ ! -s "$WORK/same.out" ] && echo 0 || echo 1)" \
  "row 2: the head as the base exits 0 and prints no line" "$(seen same)"

echo "test-census.test.sh: row 1, a deleted test and a moved one" >&2
printf 'package a\n' >"$MODULE/a/a_test.go"
printf 'package b\n\nimport "testing"\n\nfunc TestB(t *testing.T) {}\n\nfunc TestKept(t *testing.T) {}\n' >"$MODULE/b/b_test.go"
census moved "$BASE" ./a/ ./b/
judge "$([ "$(cat "$WORK/moved.exit")" = 1 ] &&
  [ "$(cat "$WORK/moved.out")" = "missing: TestGone (in example.com/census/a at $BASE)" ] &&
  ! grep -q TestKept "$WORK/moved.out" && echo 0 || echo 1)" \
  "row 1: a deleted test is missing, named with its base package, and a moved one is not" "$(seen moved)"

echo "test-census.test.sh: row 3, a pattern matching no package" >&2
census none "$BASE" ./nothing/...
judge "$([ "$(cat "$WORK/none.exit")" = 3 ] && grep -q '^UNKNOWN:' "$WORK/none.out" && echo 0 || echo 1)" \
  "row 3: a pattern matching no package is UNKNOWN and exits 3" "$(seen none)"

if [ "$FAILED" -ne 0 ]; then
  echo "test-census.test.sh: failed ($FAILED of $((PASSED + FAILED)))"
  exit 1
fi
echo "test-census.test.sh: passed"
