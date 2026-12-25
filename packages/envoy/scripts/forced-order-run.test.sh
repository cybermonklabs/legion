#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=$script_dir/forced-order-run.sh
test2json=$(realpath "${1:?usage: forced-order-run.test.sh <test2json> <forced-order-output>}")
output=$(realpath "${2:?usage: forced-order-run.test.sh <test2json> <forced-order-output>}")

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
srcdir=$work/srcdir
mkdir -p "$srcdir/_main/mod/pkg" "$srcdir/_main/bin" "$work/fake"
ln -s "$test2json" "$srcdir/_main/test2json"
ln -s "$output" "$srcdir/_main/forced-order-output"

cat >"$srcdir/_main/bin/pkg.test" <<'FAKE'
#!/usr/bin/env bash
if [ "$1" = -test.list ]; then
  printf '%s\n' "${LEGION_DEADLINE_END-unset}" >"$FAKE_DIR/discovery-deadline"
  printf '%s\n' "${LEGION_STACKS_AT-unset}" >"$FAKE_DIR/discovery-stacksat"
  printf '%s\n' $FAKE_TESTS
  exit 0
fi
name= timeout=
while [ "$#" -gt 0 ]; do
  case $1 in
    -test.run) name=${2#^} name=${name%\$}; shift 2 ;;
    -test.timeout) timeout=$2; shift 2 ;;
    *) shift ;;
  esac
done
printf '%s\n' "$timeout" >"$FAKE_DIR/timeout-$name"
printf '%s\n' "${LEGION_DEADLINE_END-unset}" >"$FAKE_DIR/deadline-$name"
printf '%s\n' "${LEGION_STACKS_AT-unset}" >"$FAKE_DIR/stacksat-$name"
stacks_due=
[ -z "${LEGION_STACKS_AT:-}" ] || stacks_due=$(((LEGION_STACKS_AT + 2) * 1000000))
now() { echo "${EPOCHREALTIME//[!0-9]/}"; }
hold() {
  for ((i = 0; i < ${FAKE_HOLD_ATTEMPTS:-600}; i++)); do
    if [ -n "$stacks_due" ] && (($(now) >= stacks_due)); then
      echo "testwait: the test binary still runs 2s past the end of bazel/sh/deadline.sh's budget. Every goroutine's stack:"
      echo "goroutine 1 [running]:"
      stacks_due=
    fi
    [ ! -e "$FAKE_DIR/release-$name" ] || return
    sleep 0.05
  done
  echo "$name: its release file did not arrive before the fixture's hold guard expired" >&2
  exit 1
}
echo "=== RUN   $name"
echo "    fake_test.go:1: $name began"
case " ${FAKE_HELD:-} " in *" $name "*) hold ;; esac
case " ${FAKE_LONG:-} " in
  *" $name "*)
    printf 'long:%s' "$FAKE_LONG_TEXT"
    touch "$FAKE_DIR/release-$FAKE_PEER"
    hold
    printf ':end\n' ;;
esac
case " ${FAKE_PEER:-} " in
  *" $name "*)
    hold
    echo "peer diagnostic during the long line"
    touch "$FAKE_DIR/release-$FAKE_LONG" ;;
esac
case " ${FAKE_FAILING:-} " in
  *" $name "*)
    echo "--- FAIL: $name (0.00s)"
    echo FAIL
    exit 1 ;;
esac
echo "--- PASS: $name (0.00s)"
echo PASS
case " ${FAKE_PARTIAL:-} " in
  *" $name "*) printf 'trailing diagnostic from %s' "$name" ;;
esac
FAKE
chmod +x "$srcdir/_main/bin/pkg.test"

start() {
  local matrix=$1 end=$2
  shift 2
  local unset=(-u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u TEST_SHARD_STATUS_FILE -u FORCED_ORDER_MAY_SKIP -u GO_TEST_TIMEOUT -u LEGION_STACKS_AT)
  if [ "$end" = - ]; then
    unset+=(-u LEGION_DEADLINE_END)
  else
    set -- "LEGION_DEADLINE_END=$end" "$@"
  fi
  rm -rf "$work/outputs" "$work/tmp" "$work/fake"
  mkdir -p "$work/outputs" "$work/tmp" "$work/fake"
  env "${unset[@]}" TEST_SRCDIR="$srcdir" TEST_TMPDIR="$work/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs" \
    FAKE_DIR="$work/fake" "$@" bash "$runner" mod example.com/mod bin test2json forced-order-output "$matrix" ./pkg >"$work/out" 2>&1 &
  pid=$!
}

finish() {
  status=0
  wait "$pid" || status=$?
  out=$(cat "$work/out")
}

appears() {
  for _ in $(seq 200); do
    if grep -q -- "$1" "$work/out"; then
      echo true
      return
    fi
    sleep 0.05
  done
  echo false
}

lines_without() { grep -vc -- "$2" <<<"$1" || true; }

in_a_minute() { echo $(($(date +%s) + 60)); }

stacks_line='testwait: the test binary still runs 2s past'

echo "case: a case's output reaches the log while the case still runs"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderHeld FAKE_HELD=TestForcedOrderHeld
seen=$(appears 'TestForcedOrderHeld began')
touch "$work/fake/release-TestForcedOrderHeld"
finish
check "the held case's first lines show before it ends" "$seen"
check "it passes once released" "$(is "$status" 0)"

echo "case: cases a shard runs side by side lead each line with their names"
start - "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB"
finish
check "it exits 0" "$(is "$status" 0)"
check "A's run line names A" "$(contains "$out" '^TestForcedOrderA: === RUN   TestForcedOrderA$')"
check "B's log line names B" "$(contains "$out" '^TestForcedOrderB:     fake_test.go:1: TestForcedOrderB began$')"
check "each verdict names its case" \
  "$(is "$(contains "$out" '^TestForcedOrderA: ok example.com/mod/pkg$')$(contains "$out" '^TestForcedOrderB: ok example.com/mod/pkg$')" truetrue)"
check "no line goes unnamed" "$(is "$(lines_without "$out" '^TestForcedOrder[AB]: ')" 0)"
check "no case that ends in time prints its stacks" "$(is "$(contains "$out" "$stacks_line")" false)"

echo "case: a long diagnostic stays one physical line while another case writes beside it"
printf -v long_text '%20000s' ''
long_text=${long_text// /x}
start - "$(in_a_minute)" FAKE_TESTS="TestForcedOrderLong TestForcedOrderPeer" \
  FAKE_LONG=TestForcedOrderLong FAKE_PEER=TestForcedOrderPeer FAKE_LONG_TEXT="$long_text" FAKE_PARTIAL=TestForcedOrderLong
finish
check "both cases pass" "$(is "$status" 0)"
check "the long diagnostic has one prefix and no inserted bytes" \
  "$([ "$(grep -Fxc "TestForcedOrderLong: long:$long_text:end" <<<"$out")" -eq 1 ] && echo true || echo false)"
check "the peer's diagnostic has its own complete line" \
  "$(contains "$out" '^TestForcedOrderPeer: peer diagnostic during the long line$')"
check "a trailing partial diagnostic gets a newline before the verdict" \
  "$(contains "$out" '^TestForcedOrderLong: trailing diagnostic from TestForcedOrderLong$')"
check "the long case's verdict has its own line" "$(contains "$out" '^TestForcedOrderLong: ok example.com/mod/pkg$')"

echo "case: a case side by side that fails names itself in its failure"
start - "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB" FAKE_FAILING=TestForcedOrderB
finish
check "it exits 1" "$(is "$status" 1)"
check "the failure names the failed case" \
  "$(contains "$out" '^TestForcedOrderB: FAIL example.com/mod/pkg (test process exited [1-9][0-9]*)$')"
check "the failed case's own output is in the log" "$(contains "$out" '^TestForcedOrderB: --- FAIL: TestForcedOrderB')"
check "the other case passes" "$(contains "$out" '^TestForcedOrderA: ok example.com/mod/pkg$')"

echo "case: a case whose events do not all reach the log fails, naming the writer that failed"
mkdir -p "$work/badtee"
printf '#!/usr/bin/env bash\ncat >/dev/null\nexit 3\n' >"$work/badtee/tee"
chmod +x "$work/badtee/tee"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA PATH="$work/badtee:$PATH"
finish
check "it exits 1" "$(is "$status" 1)"
check "the failure identifies tee and its exit" \
  "$(contains "$out" 'TestForcedOrderA: FAIL .*tee.*3')"

echo "case: malformed test2json output fails the case, naming forced-order-output"
cat >"$srcdir/_main/bad-test2json" <<'BAD'
#!/usr/bin/env bash
printf '{"Output":\n'
BAD
chmod +x "$srcdir/_main/bad-test2json"
rm -rf "$work/outputs" "$work/tmp" "$work/fake"
mkdir -p "$work/outputs" "$work/tmp" "$work/fake"
env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u TEST_SHARD_STATUS_FILE -u FORCED_ORDER_MAY_SKIP -u GO_TEST_TIMEOUT -u LEGION_STACKS_AT \
  LEGION_DEADLINE_END="$(in_a_minute)" TEST_SRCDIR="$srcdir" TEST_TMPDIR="$work/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs" \
  FAKE_DIR="$work/fake" FAKE_TESTS=TestForcedOrderA \
  bash "$runner" mod example.com/mod bin bad-test2json forced-order-output - ./pkg >"$work/out" 2>&1 &
pid=$!
finish
check "malformed test2json exits 1" "$(is "$status" 1)"
check "the failure names forced-order-output" "$(contains "$out" '^TestForcedOrderA: FAIL forced-order-output')"

echo "case: cases a matrix shard runs one after another keep Go's own lines"
start TestForcedOrderB "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB"
finish
check "it exits 0" "$(is "$status" 0)"
check "A's run line is Go's" "$(contains "$out" '^=== RUN   TestForcedOrderA$')"
check "B's verdict is the package's" "$(contains "$out" '^ok example.com/mod/pkg$')"

echo "case: a case keeps go test's alarm as GO_TEST_TIMEOUT sets it, never sees LEGION_DEADLINE_END, and gets LEGION_STACKS_AT"
end=$(in_a_minute)
start - "$end" FAKE_TESTS="TestForcedOrderA TestForcedOrderB"
finish
check "it exits 0" "$(is "$status" 0)"
check "the alarm is go test's default, 10m" "$(is "$(cat "$work/fake/timeout-TestForcedOrderA")" 10m)"
check "the binary has no LEGION_DEADLINE_END" "$(is "$(cat "$work/fake/deadline-TestForcedOrderA")" unset)"
check "LEGION_STACKS_AT is the budget's end" "$(is "$(cat "$work/fake/stacksat-TestForcedOrderA")" "$end")"
check "discovery has no LEGION_DEADLINE_END" "$(is "$(cat "$work/fake/discovery-deadline")" unset)"
check "discovery gets the same LEGION_STACKS_AT" "$(is "$(cat "$work/fake/discovery-stacksat")" "$end")"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA GO_TEST_TIMEOUT=3m
finish
check "GO_TEST_TIMEOUT sets the alarm" "$(is "$(cat "$work/fake/timeout-TestForcedOrderA")" 3m)"

echo "case: a held case's stacks reach the log 2 s past the budget's end while it still runs"
start - "$(date +%s)" FAKE_TESTS="TestForcedOrderA TestForcedOrderHeld" FAKE_HELD=TestForcedOrderHeld
seen=$(appears "^TestForcedOrderHeld: $stacks_line")
touch "$work/fake/release-TestForcedOrderHeld"
finish
check "its stacks show, under its name, before it ends" "$seen"
check "its stack follows the line" "$(contains "$out" '^TestForcedOrderHeld: goroutine 1 \[running\]:$')"
check "the case that ended in time printed none" "$(is "$(contains "$out" "^TestForcedOrderA: $stacks_line")" false)"
check "it runs on, and passes once released" "$(is "$status" 0)"

echo "case: a missing release file fails rather than letting the fixture pass"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderHeld FAKE_HELD=TestForcedOrderHeld FAKE_HOLD_ATTEMPTS=1
finish
check "the guard expiry fails the run" "$(is "$status" 1)"
check "the held case did not pass" "$(is "$(contains "$out" '^TestForcedOrderHeld: --- PASS:')" false)"

echo "control: a run without deadline.sh's LEGION_DEADLINE_END, or with one that is no epoch second, runs no case"
for end in - soon; do
  start - "$end" FAKE_TESTS=TestForcedOrderA
  finish
  check "LEGION_DEADLINE_END $end: it exits 2" "$(is "$status" 2)"
  check "LEGION_DEADLINE_END $end: it names LEGION_DEADLINE_END" "$(contains "$out" "^forced-order-run.sh: LEGION_DEADLINE_END=")"
  check "LEGION_DEADLINE_END $end: it starts no test binary" "$(is "$(ls "$work/fake")" '')"
done

summary "forced-order-run.sh streams each case's output and arms testwait's stacks at the deadline's budget"
