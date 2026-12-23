#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../../.." && pwd)
deadline=$root/bazel/sh/deadline.sh
hang=$root/${1:?expected the planted hang rootpath}
shift
hang_args=("$@")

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

run() {
  local name=$1 status=0
  shift
  env -u TESTBRIDGE_TEST_ONLY HANG_SETUP=12s "XML_OUTPUT_FILE=$work/$name.xml" "$@" \
    "$deadline" 24 "$work/parent.sh" "$hang" "${hang_args[@]}" -test.run '^TestHangs$' \
    > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}

began() {
  sed -n 's/^hang: TestHangs began under -test.timeout //p' <<< "$1" | head -n 1
}

deadline_line='ran past its deadline of 24 s'
frame='\.waitForEver('
watchdog='^testwait: the test binary still runs 2s past the end'

first() {
  local n
  n=$(grep -n -m 1 -- "$2" <<< "$1" | cut -d: -f1)
  echo "${n:-0}"
}

before() {
  local a b
  a=$(first "$1" "$2") b=$(first "$1" "$3")
  [ "$a" -gt 0 ] && { [ "$b" -eq 0 ] || [ "$a" -lt "$b" ]; } && echo true || echo false
}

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
