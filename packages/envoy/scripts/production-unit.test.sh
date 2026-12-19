#!/usr/bin/env bash
# production-unit.sh over fixture modules, with the go and jq the target declares:
# - a same-named twin pair runs the untagged twin's test too, and a `!(testhooks)` file is found;
# - the run list holds a test with an unnamed *testing.T parameter, one under an aliased testing
#   import and one whose signature is split over lines, and no method or Test<lower-case>
#   function; its control: the script with the sed read it had before testfuncs passes having
#   run the plain test alone;
# - a function named as a test with another signature fails the read, naming it;
# - a fuzz target alone in an untagged-only file, and an example beside a test, fail the read,
#   naming the file, the line and the function; functions named Fuzzy and Examples, which go test
#   reads as neither, do not;
# - a test file neither build compiles under natslive && !testhooks fails the unit, naming the
#   file and its constraint's line, in a package both builds list, in a test-only package that
#   only the untagged build lists, and under smoke && !testhooks in a package whose every file is
#   under smoke, which neither build lists; one under natslive, and one under natslive &&
#   testhooks, pass, and none where go does not read the module's tree (testdata, vendor, . and _
#   directories, a . or _ file, a module of its own) is read;
# - a failing !testhooks test fails the unit naming it, a go test that exits non-zero after every
#   listed test passed fails it, and a compile error fails it with the compiler's message;
# - a tree with no untagged-only test file, and one whose such files declare no test, read UNKNOWN;
# - a test file whose imports go list cannot read in the tagged build fails the unit, naming it;
# - Bazel's TEST_SRCDIR, TEST_WORKSPACE and TEST_TARGET do not reach the inner go test;
# - a named test both builds compile runs untagged, a named test no package declares fails the unit
#   naming it, a test both named and declared in an untagged-only file runs once, and an argument
#   that names no package's test is refused.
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
out=

# check <property> <true|false>...: PASS where each is true, else FAIL, printing the output the case
# read ($out).
check() {
  local property=$1 verdict
  shift
  for verdict in "$@"; do
    if [ "$verdict" != true ]; then
      echo "  FAIL: $property"
      sed 's/^/    | /' <<<"$out"
      FAIL=$((FAIL + 1))
      return 0
    fi
  done
  echo "  PASS: $property"
  PASS=$((PASS + 1))
}
# exits <status glob>: whether the unit's output ($out) ends with an exit status the glob matches.
exits() { [[ "$out" == *$'\nexit '$1 ]] && echo true || echo false; }
# holds <text>: whether the unit's output ($out) holds the text.
holds() { case $out in *"$1"*) echo true ;; *) echo false ;; esac; }

# fixture <name> <file> <text> [<file> <text>...]: the directory $work/<name>, a module
# example.com/fixture whose package p holds each file.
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

# unit <root> [<argument>...]: production-unit.sh's output in <root> (or the output of the script
# UNIT_SCRIPT names), then its exit status on the last line.
unit() {
  local root=$1 status=0 output
  shift
  output=$(cd "$root" && bash "${UNIT_SCRIPT:-$script_dir/production-unit.sh}" "$@" 2>&1) || status=$?
  printf '%s\nexit %s\n' "$output" "$status"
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
check "it runs both TestOnly and the twin's TestTwin, and passes" "$(holds "2 test(s) passed untagged: TestOnly TestTwin")" "$(exits 0)"

echo "case: a file under //go:build !(testhooks) is found"
root=$(fixture parenthesised paren_nohooks_test.go "$(test_file '!(testhooks)' TestParenthesised 't.Log("ok")')")
out=$(unit "$root")
check "it runs TestParenthesised and passes" "$(holds "passed untagged: TestParenthesised")" "$(exits 0)"

echo "case: the run list holds an unnamed parameter, an aliased testing import and a split signature"
shapes=$(fixture shapes \
  shapes_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' 'import "testing"' '' \
    'type suite struct{}' '' 'func TestNormal(t *testing.T) {}' '' 'func TestUnnamed(*testing.T) {}' '' \
    'func TestSplit(' '	t *testing.T,' ') {' '}' '' 'func Testable(n int) int { return n }' '' \
    'func (suite) TestMethod(t *testing.T) {}')" \
  aliased_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' 'import tt "testing"' '' \
    'func TestAliased(t *tt.T) {}')")
out=$(unit "$shapes")
check "it runs TestAliased, TestNormal, TestSplit and TestUnnamed, not TestMethod or Testable, and passes" \
  "$(holds "4 test(s) passed untagged: TestAliased TestNormal TestSplit TestUnnamed")" "$(exits 0)"

echo "control: production-unit.sh with the sed read it had before testfuncs drops those three tests"
mkdir "$work/sed-read"
# The read before testfuncs: each line `func TestX(<name> *testing.T)...` of each file.
cat >"$work/sed-read/read.sh" <<'EOF'
declared=$(for file in "${files[@]}"; do sed -nE "s|^func (Test[A-Za-z0-9_]*)\([A-Za-z0-9_]+ \*testing\.T\).*|${file%/*} \1|p" "$file"; done)
EOF
awk -v read="$work/sed-read/read.sh" '
  /^[ \t]*declared=\$\(/ { while ((getline line < read) > 0) print line; skip = 1; next }
  skip { if ($0 ~ /^[ \t]*}$/) skip = 0; next }
  { print }' "$script_dir/production-unit.sh" >"$work/sed-read/production-unit.sh"
out=$(UNIT_SCRIPT="$work/sed-read/production-unit.sh" unit "$shapes")
check "the copy reads with sed and passes having run TestNormal alone, so the case above fails on it" \
  "$(holds "1 test(s) passed untagged: TestNormal")" "$(exits 0)" \
  "$(grep -q 'declared=.*go run' "$work/sed-read/production-unit.sh" && echo false || echo true)"

echo "case: a function named as a test with another signature fails the read, naming it"
root=$(fixture wrong wrong_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' 'import "testing"' '' \
  'func TestWrong(b *testing.B) {}')")
mkdir "$root/q"
test_file '!testhooks' TestFine 't.Log("ok")' | sed 's/^package p$/package q/' >"$root/q/fine_nohooks_test.go"
out=$(unit "$root")
check "it exits 1 naming TestWrong, though package q passes" \
  "$(holds "TestWrong is named as a test but is not func TestWrong(*testing.T)")" "$(exits 1)"

echo "case: an untagged-only file that holds only a fuzz target fails the read, naming it"
root=$(fixture fuzz fuzz_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' 'import "testing"' '' \
  'func FuzzX(f *testing.F) {}')")
mkdir "$root/q"
test_file '!testhooks' TestFine 't.Log("ok")' | sed 's/^package p$/package q/' >"$root/q/fine_nohooks_test.go"
out=$(unit "$root")
check "it exits 1 naming fuzz_nohooks_test.go:7 and FuzzX, though package q passes" \
  "$(holds "/p/fuzz_nohooks_test.go:7:1: FuzzX is a fuzz target")" "$(exits 1)"

echo "case: an untagged-only file that holds a test and an example fails the read, naming the example"
root=$(fixture example example_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' \
  'import (' '	"fmt"' '	"testing"' ')' '' 'func Y() string { return "y" }' '' 'func TestBeside(t *testing.T) {}' '' \
  'func ExampleY() {' '	fmt.Println(Y())' '	// Output: y' '}')")
out=$(unit "$root")
check "it exits 1 naming example_nohooks_test.go:14 and ExampleY" \
  "$(holds "/p/example_nohooks_test.go:14:1: ExampleY is an example")" "$(exits 1)"

echo "case: functions named Fuzzy and Examples, which go test reads as neither, beside a test pass"
# go test's vet reads Examples as naming the identifier s, so the file declares s.
root=$(fixture lookalikes lookalikes_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' \
  'import "testing"' '' 'type s struct{}' '' 'func Fuzzy(n int) int { return n }' '' 'func Examples() {}' '' \
  'func TestLookalikes(t *testing.T) {}')")
out=$(unit "$root")
check "it runs TestLookalikes and passes" "$(holds "1 test(s) passed untagged: TestLookalikes")" "$(exits 0)"

echo "case: a test file neither build compiles under natslive && !testhooks fails the unit, naming it"
root=$(fixture neither \
  live_nohooks_test.go "$(test_file 'natslive && !testhooks' TestLive 't.Log("live")')" \
  only_nohooks_test.go "$(test_file '!testhooks' TestOnly 't.Log("only")')")
out=$(unit "$root")
check "it exits 1 naming live_nohooks_test.go:1 and its constraint" \
  "$(holds "/p/live_nohooks_test.go:1:1: //go:build natslive && !testhooks negates testhooks")" "$(exits 1)"

echo "case: such a file in a test-only package that only the untagged build lists fails the unit, naming it"
root=$(fixture testonly only_nohooks_test.go "$(test_file '!testhooks' TestOnly 't.Log("only")')")
mkdir "$root/q"
test_file '!testhooks' TestQ 't.Log("q")' | sed 's/^package p$/package q/' >"$root/q/q_nohooks_test.go"
test_file 'natslive && !testhooks' TestLive 't.Log("live")' | sed 's/^package p$/package q/' >"$root/q/live_nohooks_test.go"
out=$(unit "$root")
check "it exits 1 naming q/live_nohooks_test.go:1 and its constraint" \
  "$(holds "/q/live_nohooks_test.go:1:1: //go:build natslive && !testhooks negates testhooks")" "$(exits 1)"

echo "case: such a file in a package whose every file is under smoke, which neither build lists, fails the unit"
root=$(fixture smoke only_nohooks_test.go "$(test_file '!testhooks' TestOnly 't.Log("only")')")
mkdir "$root/smoke"
printf '//go:build smoke\n\npackage smoke\n' >"$root/smoke/smoke.go"
test_file smoke TestSmoke 't.Log("smoke")' | sed 's/^package p$/package smoke/' >"$root/smoke/smoke_test.go"
test_file 'smoke && !testhooks' TestSmokeUntagged 't.Log("smoke")' | sed 's/^package p$/package smoke/' \
  >"$root/smoke/smoke_nohooks_test.go"
out=$(unit "$root")
check "it exits 1 naming smoke/smoke_nohooks_test.go:1 and its constraint" \
  "$(holds "/smoke/smoke_nohooks_test.go:1:1: //go:build smoke && !testhooks negates testhooks")" "$(exits 1)"

echo "case: test files neither build compiles under natslive, and under natslive && testhooks, pass"
root=$(fixture suites \
  live_test.go "$(test_file natslive TestLive 't.Log("live")')" \
  live_testhooks_test.go "$(test_file 'natslive && testhooks' TestLiveHooks 't.Log("live")')" \
  only_nohooks_test.go "$(test_file '!testhooks' TestOnly 't.Log("only")')")
out=$(unit "$root")
check "it reads both, runs TestOnly alone and passes" \
  "$(holds "none of the 2 test file(s) that neither build compiles negates testhooks")" \
  "$(holds "1 test(s) passed untagged: TestOnly")" "$(exits 0)"

echo "case: such files where go does not read the module's tree are not read"
root=$(fixture skipped only_nohooks_test.go "$(test_file '!testhooks' TestOnly 't.Log("only")')")
for dir in p/testdata vendor/v _under .dot nested; do
  mkdir -p "$root/$dir"
  test_file 'natslive && !testhooks' TestLive 't.Log("live")' >"$root/$dir/live_nohooks_test.go"
done
printf 'module example.com/nested\n\ngo 1.21\n' >"$root/nested/go.mod"
test_file 'natslive && !testhooks' TestLive 't.Log("live")' >"$root/p/_live_nohooks_test.go"
out=$(unit "$root")
check "it reads none of them, runs TestOnly alone and passes" \
  "$(holds "none of the 0 test file(s) that neither build compiles negates testhooks")" \
  "$(holds "1 test(s) passed untagged: TestOnly")" "$(exits 0)"

echo "case: a failing !testhooks test fails the unit, naming it"
root=$(fixture failing \
  fails_nohooks_test.go "$(test_file '!testhooks' TestFails 't.Fatal("planted")')" \
  passes_nohooks_test.go "$(test_file '!testhooks' TestPasses 't.Log("ok")')")
out=$(unit "$root")
check "it exits 1, naming TestFails alone as without its pass" \
  "$(holds "without their own top-level pass: TestFails"$'\n')" "$(exits 1)"

echo "case: a go test that exits non-zero after every listed test passed fails the unit"
root=$(fixture status status_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' \
  'import (' '	"os"' '	"testing"' ')' '' 'func TestMain(m *testing.M) {' '	m.Run()' '	os.Exit(1)' '}' '' \
  'func TestRuns(t *testing.T) {}')")
out=$(unit "$root")
check "it exits 1 on go test's status, with no test missing its pass" \
  "$(holds "go test exited 1; without their own top-level pass: none")" "$(exits 1)"

echo "case: a compile error in an untagged-only file fails the unit with the compiler's message"
root=$(fixture compile compile_nohooks_test.go "$(test_file '!testhooks' TestCompiles '_ = notDeclared')")
out=$(unit "$root")
check "it exits 1 and the log holds the compiler's message" "$(holds "undefined: notDeclared")" "$(exits 1)"

echo "case: a tree with no untagged-only test file reads UNKNOWN"
root=$(fixture none plain_test.go "$(printf 'package p\n\nimport "testing"\n\nfunc TestPlain(t *testing.T) {}\n')")
out=$(unit "$root")
check "it exits 1 saying UNKNOWN" "$(holds "UNKNOWN: no test file is in the untagged build alone")" "$(exits 1)"

echo "case: untagged-only test files that declare no test read UNKNOWN"
root=$(fixture helpers helpers_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' 'import "testing"' '' \
  'func helper(t *testing.T) { t.Helper() }')")
out=$(unit "$root")
check "it names the package as declaring no test and exits 1 saying UNKNOWN" \
  "$(holds "its untagged-only test files declare no test")" \
  "$(holds "UNKNOWN: the untagged-only test files declare no test")" "$(exits 1)"

echo "case: a test file whose imports go list cannot read in the tagged build fails the unit"
root=$(fixture broken \
  broken_testhooks_test.go "$(printf '//go:build testhooks\n\npackage p\n\nimport (\n\t"testing\n')" \
  kept_nohooks_test.go "$(test_file '!testhooks' TestKept 't.Log("ok")')")
out=$(unit "$root")
check "it exits non-zero naming broken_testhooks_test.go" "$(holds "broken_testhooks_test.go")" "$(exits '[1-9]*')"

echo "case: Bazel's test variables do not reach the inner go test"
root=$(fixture bazel bazel_nohooks_test.go "$(printf '%s\n' '//go:build !testhooks' '' 'package p' '' \
  'import (' '	"os"' '	"testing"' ')' '' 'func TestNoBazelVariables(t *testing.T) {' \
  '	for _, name := range []string{"TEST_SRCDIR", "TEST_WORKSPACE", "TEST_TARGET"} {' \
  '		if value, ok := os.LookupEnv(name); ok {' '			t.Errorf("%s=%s reached the inner go test", name, value)' \
  '		}' '	}' '}')")
out=$(export TEST_SRCDIR=/runfiles TEST_WORKSPACE=_main TEST_TARGET=//packages/envoy:production_unit && unit "$root")
check "with the three set, TestNoBazelVariables passes" "$(holds "1 test(s) passed untagged: TestNoBazelVariables")" "$(exits 0)"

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
