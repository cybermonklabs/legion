# shellcheck shell=bash
# The read a live proof makes of a Go test's own result line. A run of `go test`, or of a test
# binary built with `go test -c`, exits 0 when its -run pattern matches no test, and exits 0 when
# the test it runs calls t.Skip, so a proof that read the exit status alone would pass a renamed
# test, or one that skipped, having proved nothing. So a proof reads the test's own line:
# `go test -v` (a test binary's -test.v) prints `--- PASS: <name> (<seconds>s)` at the start of
# the line for a top-level test, and four spaces deeper for each level of subtest.
# Sourced, never run: it defines go_tests_passed, sets no variable, and needs nothing of its
# caller's.

# go_tests_passed LOG NAME... returns 0, printing nothing, when for each NAME a line of the file
# LOG starts with `--- PASS: NAME (`, read as fixed text and never as a pattern. The line must
# start at its first column, so `--- PASS: TestFooBar (` is no line of TestFoo's, and a subtest's
# indented line is no line of any NAME's. Otherwise it prints on stdout one line, the NAMEs that
# have no such line, in the order given and separated by single spaces, and returns 1, so each
# caller names them in its own FAIL line:
#
#   missing=$(go_tests_passed "$log" TestA TestB) || fail "no --- PASS line for $missing"
#
# A LOG the shell cannot open counts every NAME as missing, and the shell names the file on
# stderr. With no NAME it says so on stderr and returns 2, since an empty list would pass any run.
# With an empty NAME it says so on stderr and returns 2 too, before it reads LOG: that NAME's
# line, `--- PASS:  (`, is one no run prints, yet the missing list could not name it, so it would
# pass any run. The prefix reaches awk through the environment of its one command rather than
# through -v, which reads backslash escapes in the value, and awk's index() matches it as fixed
# text, where grep would read a pattern. LOG reaches awk on stdin, never as an operand: awk reads
# an operand of `-` as its stdin, and one of the form name=value as a variable to set, after which
# it reads its stdin, so either would read the caller's stdin in place of LOG.
go_tests_passed() {
  if [ "$#" -lt 2 ]; then
    echo "go_tests_passed: name at least one test" >&2
    return 2
  fi
  local log=$1 name missing=''
  shift
  for name in "$@"; do
    if [ -z "$name" ]; then
      echo "go_tests_passed: a test name is empty" >&2
      return 2
    fi
  done
  for name in "$@"; do
    GO_TESTS_PASSED_LINE="--- PASS: $name (" awk '
      { if (substr($0, 1, 1) == "\026") $0 = substr($0, 2) }
      index($0, ENVIRON["GO_TESTS_PASSED_LINE"]) == 1 { found = 1; exit }
      END { exit !found }
    ' <"$log" || missing+="${missing:+ }$name"
  done
  [ -n "$missing" ] || return 0
  printf '%s\n' "$missing"
  return 1
}
