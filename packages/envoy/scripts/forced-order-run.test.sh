#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=$script_dir/forced-order-run.sh
test2json=$(realpath "${1:?usage: forced-order-run.test.sh <test2json>}")

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
srcdir=$work/srcdir
mkdir -p "$srcdir/_main/mod/pkg" "$srcdir/_main/bin" "$work/fake"
ln -s "$test2json" "$srcdir/_main/test2json"

# A stand-in for a package's test binary: it lists FAKE_TESTS, writes the -test.timeout it was
# given and the LEGION_DEADLINE_END it sees, and a case FAKE_HELD names waits for its release file
# before it ends. On SIGQUIT it writes the second it came and prints a stack, as Go does.
cat >"$srcdir/_main/bin/pkg.test" <<'FAKE'
#!/usr/bin/env bash
if [ "$1" = -test.list ]; then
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
trap 'date +%s >"$FAKE_DIR/quit-$name"; echo "SIGQUIT: quit"; echo "goroutine 1 [running]:"; exit 2' QUIT
echo "=== RUN   $name"
echo "    fake_test.go:1: $name began"
case " ${FAKE_HELD:-} " in
  *" $name "*)
    for _ in $(seq 600); do
      { [ -e "$FAKE_DIR/release-$name" ] || [ ! -d "$FAKE_DIR" ]; } && break
      sleep 0.05
    done ;;
esac
case " ${FAKE_FAILING:-} " in
  *" $name "*)
    echo "--- FAIL: $name (0.00s)"
    echo FAIL
    exit 1 ;;
esac
echo "--- PASS: $name (0.00s)"
echo PASS
FAKE
chmod +x "$srcdir/_main/bin/pkg.test"

# start <matrix> <LEGION_DEADLINE_END, or - for none> [<variable>=<value>...]: the runner in the
# background, on the one package ./pkg, its output in $work/out.
start() {
  local matrix=$1 end=$2
  shift 2
  local unset=(-u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u TEST_SHARD_STATUS_FILE -u FORCED_ORDER_MAY_SKIP -u GO_TEST_TIMEOUT)
  if [ "$end" = - ]; then
    unset+=(-u LEGION_DEADLINE_END)
  else
    set -- "LEGION_DEADLINE_END=$end" "$@"
  fi
  rm -rf "$work/outputs" "$work/tmp" "$work/fake"
  mkdir -p "$work/outputs" "$work/tmp" "$work/fake"
  env "${unset[@]}" TEST_SRCDIR="$srcdir" TEST_TMPDIR="$work/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs" \
    FAKE_DIR="$work/fake" "$@" bash "$runner" mod example.com/mod bin test2json "$matrix" ./pkg >"$work/out" 2>&1 &
  pid=$!
}

finish() {
  status=0
  wait "$pid" || status=$?
  out=$(cat "$work/out")
}

# appears <pattern>: true once a line of the runner's output matches, false after 10 s without one.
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

# quit_after <case>: the seconds from $began to the SIGQUIT the stand-in got, or none.
quit_after() {
  local at
  at=$(cat "$work/fake/quit-$1" 2>/dev/null) || { echo none; return; }
  echo $((at - began))
}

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
check "no case that ends in time is sent SIGQUIT" "$(is "$(contains "$out" SIGQUIT)" false)"

echo "case: a case side by side that fails names itself in its failure"
start - "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB" FAKE_FAILING=TestForcedOrderB
finish
check "it exits 1" "$(is "$status" 1)"
check "the failure names the failed case" \
  "$(contains "$out" '^TestForcedOrderB: FAIL example.com/mod/pkg (test process exited [1-9][0-9]*)$')"
check "the failed case's own output is in the log" "$(contains "$out" '^TestForcedOrderB: --- FAIL: TestForcedOrderB')"
check "the other case passes" "$(contains "$out" '^TestForcedOrderA: ok example.com/mod/pkg$')"

echo "case: cases a matrix shard runs one after another keep Go's own lines"
start TestForcedOrderB "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB"
finish
check "it exits 0" "$(is "$status" 0)"
check "A's run line is Go's" "$(contains "$out" '^=== RUN   TestForcedOrderA$')"
check "B's verdict is the package's" "$(contains "$out" '^ok example.com/mod/pkg$')"

echo "case: a case keeps go test's alarm as GO_TEST_TIMEOUT sets it and never sees LEGION_DEADLINE_END"
start - "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB"
finish
check "it exits 0" "$(is "$status" 0)"
check "the alarm is go test's default, 10m" "$(is "$(cat "$work/fake/timeout-TestForcedOrderA")" 10m)"
check "the binary has no LEGION_DEADLINE_END" "$(is "$(cat "$work/fake/deadline-TestForcedOrderA")" unset)"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA GO_TEST_TIMEOUT=3m
finish
check "GO_TEST_TIMEOUT sets the alarm" "$(is "$(cat "$work/fake/timeout-TestForcedOrderA")" 3m)"

echo "case: a case still running 2 s past the end of the budget is named, then sent SIGQUIT"
began=$(date +%s)
start - "$began" FAKE_TESTS="TestForcedOrderA TestForcedOrderHeld" FAKE_HELD=TestForcedOrderHeld
finish
quit=$(quit_after TestForcedOrderHeld)
check "it exits 1" "$(is "$status" 1)"
check "the quit came 2 or 3 s after the budget's end ($quit s)" "$(contains "$quit" '^[23]$')"
check "the runner names the held case" \
  "$(contains "$out" '^TestForcedOrderHeld: forced-order-run.sh: TestForcedOrderHeld still runs at [0-9:.]*Z, 2 s past the end of the deadline budget and before its TERM: it is sent SIGQUIT')"
check "the held case's stack follows, under its name" "$(contains "$out" '^TestForcedOrderHeld: SIGQUIT: quit$')"
named=$(grep -n 'forced-order-run.sh: TestForcedOrderHeld still runs' <<<"$out" | cut -d: -f1)
stack=$(grep -n '^TestForcedOrderHeld: SIGQUIT: quit$' <<<"$out" | cut -d: -f1)
check "the naming line comes before the stack" "$([ "${named:-0}" -gt 0 ] && [ "${named:-0}" -lt "${stack:-0}" ] && echo true || echo false)"
check "the failure names the case and the quit" \
  "$(contains "$out" '^TestForcedOrderHeld: FAIL example.com/mod/pkg (TestForcedOrderHeld was sent SIGQUIT past the end of the deadline budget; its stacks above ended by [0-9:.]*Z)$')"
check "the case that ended in time passes" "$(contains "$out" '^TestForcedOrderA: ok example.com/mod/pkg$')"

echo "case: a case that starts past the budget's end is sent SIGQUIT after 1 s"
began=$(date +%s)
start TestForcedOrderHeld "$((began - 10))" FAKE_TESTS=TestForcedOrderHeld FAKE_HELD=TestForcedOrderHeld
finish
quit=$(quit_after TestForcedOrderHeld)
check "it exits 1" "$(is "$status" 1)"
check "the quit came 1 or 2 s after the case began ($quit s)" "$(contains "$quit" '^[12]$')"
check "a matrix shard's line names the case without a prefix" \
  "$(contains "$out" '^forced-order-run.sh: TestForcedOrderHeld still runs at ')"

echo "control: a run without deadline.sh's LEGION_DEADLINE_END, or with one that is no epoch second, runs no case"
for end in - soon; do
  start - "$end" FAKE_TESTS=TestForcedOrderA
  finish
  check "LEGION_DEADLINE_END $end: it exits 2" "$(is "$status" 2)"
  check "LEGION_DEADLINE_END $end: it names LEGION_DEADLINE_END" "$(contains "$out" "^forced-order-run.sh: LEGION_DEADLINE_END=")"
  check "LEGION_DEADLINE_END $end: it starts no test binary" "$(is "$(ls "$work/fake")" '')"
done

summary "forced-order-run.sh streams each case's output and quits a case past the deadline's budget"
