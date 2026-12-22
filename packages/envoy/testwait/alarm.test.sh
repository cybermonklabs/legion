#!/usr/bin/env bash
# Harness of testwait.Run and testwait's watchdog (run.go) against bazel/sh/deadline.sh: a rules_go
# test binary that hangs past deadline.sh's budget prints every goroutine's stack before
# deadline.sh's TERM, whether it hangs in a test, after a TestMain setup longer than deadline.sh's
# lead, or in that TestMain's own setup or teardown, outside go test's alarm. The binary is the
# planted hang testdata/hang/hang_test.go (the target hang_test), and it runs as CI runs a Go test
# with services: deadline.sh runs a parent that, like rules_itest's service runner, runs the test
# binary as its child and kills it on TERM (SIGKILL, as the runner's exec.CommandContext does once
# its context ends), so whatever the binary has not printed by the TERM is lost. XML_OUTPUT_FILE is
# set, so rules_go runs the binary as its wrapper and an inner whose output the wrapper copies, as
# under bazel test.
#
# Each case gives the binary a deadline of 24 s, so deadline.sh's budget for it ends at 19 s, 5 s
# before its TERM (TEST_TIMEOUT=19, LEGION_DEADLINE_END), and testwait's watchdog prints at 21 s.
# The first two give it a TestMain setup of 12 s, longer than the lead, which leaves the binary
# about 7 s on either side to start TestHangs; TestHangs prints that it began and the -test.timeout
# it runs under:
#   through Run    the TestMain runs its tests through testwait.Run, which sets the alarm to the
#                  budget's end, about 7 s after its tests begin: TestHangs began under a
#                  -test.timeout under 19 s, the alarm's panic and the hung test's stack reach the
#                  output, and the binary fails before the TERM and before the watchdog;
#   without Run    the control: the TestMain calls m.Run itself, so TestHangs began under
#                  -test.timeout 19s, the alarm comes 19 s after its tests begin, 31 s into the run,
#                  past the TERM at 24 s, as before testwait.Run: no alarm fires, only the
#                  watchdog's dump comes before the TERM, the parent kills the binary at the TERM,
#                  and deadline.sh names its deadline;
#   setup hang     the TestMain's setup sleeps 60 s: the watchdog's line and the TestMain's stack
#                  in its sleep come before the TERM;
#   teardown hang  the test passes and the TestMain then waits for ever, after m.Run has stopped
#                  go test's alarm: no alarm fires, and the watchdog's line and the TestMain's stack
#                  in its wait come before the TERM.
#
# Its first argument names the planted hang in the runfiles; the rest are the planted hang's own
# arguments, as the go_test macro gives them (-test.paniconexit0), before its -test.run.
#
# Run under Bazel, which builds the binary: bazel test //packages/envoy/testwait:alarm_test
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../../.." && pwd)
deadline=$root/bazel/sh/deadline.sh
hang=$root/${1:?expected the planted hang rootpath}
shift
hang_args=("$@")

# The reporter of .github/scripts/test-lib.sh, as bazel/sh/deadline.test.sh holds it.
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
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -q -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

[ -x "$hang" ] || { echo "the planted hang $hang is not in the runfiles: run this harness under Bazel" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The stand-in for rules_itest's service runner: it runs its arguments as its child and, on TERM,
# kills that child with SIGKILL and ends with the child's status.
cat > "$work/parent.sh" <<'EOF'
#!/usr/bin/env bash
"$@" &
child=$!
trap 'echo "parent: TERM, killing the test binary"; kill -KILL "$child" 2>/dev/null' TERM
status=0
wait "$child" || status=$?
# A trapped TERM ends wait early; wait again for the child's own end.
while kill -0 "$child" 2>/dev/null; do
  status=0
  wait "$child" || status=$?
done
exit "$status"
EOF
chmod +x "$work/parent.sh"

# run <name> [<variable>=<value>...]: runs the planted hang's TestHangs under deadline.sh's 24 s,
# through the parent, with HANG_SETUP=12s and the variables given; its stdout and stderr together
# in $work/<name>.out and its status in $work/<name>.status. TESTBRIDGE_TEST_ONLY is the harness's
# own selection, not the binary's.
run() {
  local name=$1 status=0
  shift
  env -u TESTBRIDGE_TEST_ONLY HANG_SETUP=12s "XML_OUTPUT_FILE=$work/$name.xml" "$@" \
    "$deadline" 24 "$work/parent.sh" "$hang" "${hang_args[@]}" -test.run '^TestHangs$' \
    > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}

# began <output>: the -test.timeout TestHangs says it began under, "" where it did not begin.
began() {
  sed -n 's/^hang: TestHangs began under -test.timeout //p' <<< "$1" | head -n 1
}

deadline_line='ran past its deadline of 24 s'
# The hung test's frame, as Go's traceback prints it after the package's import path, which
# rules_go derives from the target: <import path>.waitForEver(...).
frame='\.waitForEver('
# The line testwait's watchdog prints before every goroutine's stack, 2 s past the budget's end.
watchdog='^testwait: the test binary still runs 2s past the end'

# first <output> <pattern>: the number of the first line of output that matches pattern, 0 where none
# does.
first() {
  local n
  n=$(grep -n -m 1 -- "$2" <<< "$1" | cut -d: -f1)
  echo "${n:-0}"
}

# before <output> <earlier> <later>: true where a line matches earlier and comes before the first
# line that matches later, or no line matches later.
before() {
  local a b
  a=$(first "$1" "$2") b=$(first "$1" "$3")
  [ "$a" -gt 0 ] && { [ "$b" -eq 0 ] || [ "$a" -lt "$b" ]; } && echo true || echo false
}

# shown <name> <failures before the case>: prints the case's output where one of its checks failed,
# so a failure shows what the binary printed.
shown() {
  [ "$FAIL" -eq "$2" ] || { echo "  the output of $1:"; while IFS= read -r line; do echo "    | $line"; done < "$work/$1.out"; }
}

echo "through Run"
failed=$FAIL
run through
out=$(cat "$work/through.out")
check "the TestMain's setup ran first" "$(contains "$out" '^hang: setup done')"
timeout=$(began "$out")
check "TestHangs began under a -test.timeout testwait.Run shortened from TEST_TIMEOUT's 19s (read '$timeout')" \
  "$( [ -n "$timeout" ] && [ "$timeout" != 19s ] && echo true || echo false)"
check "go test's alarm fired" "$(contains "$out" '^panic: test timed out after')"
check "the alarm names the hung test" "$(contains "$out" 'TestHangs')"
check "the hung test's goroutine stack reached the output" "$(contains "$out" "$frame")"
check "the binary failed, with no deadline line" "$( [ "$(cat "$work/through.status")" -ne 0 ] && [ "$(contains "$out" "$deadline_line")" = false ] && echo true || echo false)"
check "it ended before the TERM: the parent got none" "$(is "$(contains "$out" '^parent: TERM')" false)"
check "it ended before testwait's watchdog" "$(is "$(contains "$out" "$watchdog")" false)"
shown through "$failed"

echo "without Run"
failed=$FAIL
run without HANG_WITHOUT_RUN=1
out=$(cat "$work/without.out")
check "the TestMain's setup ran first" "$(contains "$out" '^hang: setup done')"
check "TestHangs began under TEST_TIMEOUT's 19s, an alarm due past the TERM (read '$(began "$out")')" "$(is "$(began "$out")" 19s)"
check "the TERM reached the parent, which killed the binary" "$(contains "$out" '^parent: TERM')"
check "deadline.sh named its deadline and failed with timeout's status" "$( [ "$(contains "$out" "$deadline_line")" = true ] && [ "$(cat "$work/without.status")" -eq 124 ] && echo true || echo false)"
check "go test's alarm never fired" "$(is "$(contains "$out" 'panic: test timed out')" false)"
check "only testwait's watchdog printed the hung test's stack, before the TERM" "$(before "$out" "$watchdog" '^parent: TERM')"
shown without "$failed"

echo "setup hang"
failed=$FAIL
run setup HANG_SETUP=60s
out=$(cat "$work/setup.out")
check "the setup never ended" "$(is "$(contains "$out" '^hang: setup done')" false)"
check "testwait's watchdog said why, before the TERM" "$(before "$out" "$watchdog" '^parent: TERM')"
check "the TestMain's stack in its setup reached the output" "$( [ "$(contains "$out" '\.TestMain(')" = true ] && [ "$(contains "$out" 'time\.Sleep')" = true ] && echo true || echo false)"
check "the run went on to the TERM, and deadline.sh named its deadline" "$( [ "$(contains "$out" "$deadline_line")" = true ] && [ "$(cat "$work/setup.status")" -eq 124 ] && echo true || echo false)"
shown setup "$failed"

echo "teardown hang"
failed=$FAIL
run teardown HANG_SETUP=1s HANG_TEARDOWN=1
out=$(cat "$work/teardown.out")
check "the test ran and the teardown began" "$( [ -n "$(began "$out")" ] && [ "$(contains "$out" '^hang: teardown began')" = true ] && echo true || echo false)"
check "go test's alarm, stopped when m.Run returned, never fired" "$(is "$(contains "$out" 'panic: test timed out')" false)"
check "testwait's watchdog said why, before the TERM" "$(before "$out" "$watchdog" '^parent: TERM')"
check "the TestMain's stack in its teardown reached the output" "$(contains "$out" "$frame")"
check "the run went on to the TERM, and deadline.sh named its deadline" "$( [ "$(contains "$out" "$deadline_line")" = true ] && [ "$(cat "$work/teardown.status")" -eq 124 ] && echo true || echo false)"
shown teardown "$failed"

summary "a TestMain that runs its tests through testwait.Run prints go test's alarm and every goroutine's stack before deadline.sh's TERM, one that calls m.Run itself gets no alarm before it, and testwait's watchdog prints the stacks of a setup or a teardown that hangs before the TERM"
