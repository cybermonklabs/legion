#!/usr/bin/env bash
# production-unit.sh over fixture modules, with the go and jq the target declares: a same-named
# twin pair runs the untagged twin's test too, a `!(testhooks)` file is found, a failing
# !testhooks test fails the unit naming it, a tree with no such file reads UNKNOWN, a test file
# whose imports go list cannot read in the tagged build fails the unit, a named test both builds
# compile runs untagged, a named test no package declares fails the unit naming it, a test both
# named and declared in an untagged-only file runs once, and an argument that names no package's
# test is refused.
#
# //packages/envoy/scripts:production_unit_test runs it; each fixture is a module of its own.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GOWORK=off GOFLAGS=-mod=mod
PASS=0
FAIL=0

check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}

# fixture <name> <file> <text> [<file> <text>...]: a module example.com/<name> holding package p.
fixture() {
  local root="$work/$1"
  shift
  mkdir -p "$root/p"
  printf 'module example.com/fixture\n\ngo 1.21\n' >"$root/go.mod"
  printf 'package p\n' >"$root/p/p.go"
  while [ "$#" -gt 0 ]; do
    printf '%s' "$2" >"$root/p/$1"
    shift 2
  done
  echo "$root"
}

# unit <root> [<argument>...]: production-unit.sh's output, then its exit status on the last line.
unit() {
  local root=$1 status=0 out
  shift
  out=$(cd "$root" && bash "$script_dir/production-unit.sh" "$@" 2>&1) || status=$?
  printf '%s\nexit %s\n' "$out" "$status"
}

test_file() { # test_file <constraint> <test> <body>
  printf '//go:build %s\n\npackage p\n\nimport "testing"\n\nfunc %s(t *testing.T) {\n\t%s\n}\n' "$1" "$2" "$3"
}

echo "case: a same-named twin pair runs the untagged twin's test, beside the file's other tests"
root=$(fixture twins \
  twin_testhooks_test.go "$(test_file testhooks TestTwin 't.Log("tagged")')" \
  twin_nohooks_test.go "$(test_file '!testhooks' TestTwin 't.Log("untagged")')" \
  only_nohooks_test.go "$(test_file '!testhooks' TestOnly 't.Log("only")')")
out=$(unit "$root")
check "it passes" "$([[ "$out" == *$'\nexit 0' ]] && echo true || echo false)"
check "it runs both TestOnly and the twin's TestTwin" "$([[ "$out" == *"2 test(s) passed untagged: TestOnly TestTwin"* ]] && echo true || echo false)"

echo "case: a file under //go:build !(testhooks) is found"
root=$(fixture parenthesised paren_nohooks_test.go "$(test_file '!(testhooks)' TestParenthesised 't.Log("ok")')")
out=$(unit "$root")
check "it runs TestParenthesised and passes" "$([[ "$out" == *"passed untagged: TestParenthesised"*$'\nexit 0' ]] && echo true || echo false)"

echo "case: a failing !testhooks test fails the unit, naming it"
root=$(fixture failing \
  fails_nohooks_test.go "$(test_file '!testhooks' TestFails 't.Fatal("planted")')" \
  passes_nohooks_test.go "$(test_file '!testhooks' TestPasses 't.Log("ok")')")
out=$(unit "$root")
check "it exits 1" "$([[ "$out" == *$'\nexit 1' ]] && echo true || echo false)"
check "it names TestFails alone as without its pass" "$([[ "$out" == *"without their own top-level pass: TestFails"$'\n'* ]] && echo true || echo false)"

echo "case: a tree with no untagged-only test file reads UNKNOWN"
root=$(fixture none plain_test.go "$(printf 'package p\n\nimport "testing"\n\nfunc TestPlain(t *testing.T) {}\n')")
out=$(unit "$root")
check "it exits 1 saying UNKNOWN" "$([[ "$out" == *"UNKNOWN"*$'\nexit 1' ]] && echo true || echo false)"

echo "case: a test file whose imports go list cannot read in the tagged build fails the unit"
root=$(fixture broken \
  broken_testhooks_test.go "$(printf '//go:build testhooks\n\npackage p\n\nimport (\n\t"testing\n')" \
  kept_nohooks_test.go "$(test_file '!testhooks' TestKept 't.Log("ok")')")
out=$(unit "$root")
check "it exits non-zero" "$([[ "$out" != *$'\nexit 0' ]] && echo true || echo false)"

echo "case: a named test that both builds compile runs untagged and passes"
root=$(fixture named plain_test.go "$(printf 'package p\n\nimport "testing"\n\nfunc TestNamed(t *testing.T) {}\n\nfunc TestOther(t *testing.T) {}\n')")
out=$(unit "$root" ./p:TestNamed)
check "it runs TestNamed alone and passes" "$([[ "$out" == *"1 test(s) passed untagged: TestNamed"*$'\nexit 0' ]] && echo true || echo false)"

echo "case: a named test that no package declares fails the unit, naming it"
out=$(unit "$root" ./p:TestNamed ./p:TestNoSuchTest)
check "it exits 1" "$([[ "$out" == *$'\nexit 1' ]] && echo true || echo false)"
check "it names TestNoSuchTest alone as without its pass" "$([[ "$out" == *"without their own top-level pass: TestNoSuchTest"$'\n'* ]] && echo true || echo false)"

echo "case: a test both named and declared in an untagged-only file runs once and passes"
root=$(fixture both only_nohooks_test.go "$(test_file '!testhooks' TestBoth 't.Log("ok")')")
out=$(unit "$root" ./p:TestBoth)
check "it runs TestBoth once and passes" "$([[ "$out" == *"1 test(s) passed untagged: TestBoth"*$'\nexit 0' ]] && echo true || echo false)"

echo "case: an argument that is no <package directory>:<test> is refused"
out=$(unit "$root" p:TestNamed)
check "it exits 2 naming the argument" "$([[ "$out" == *"p:TestNamed is no <package directory>:<test>"*$'\nexit 2' ]] && echo true || echo false)"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
