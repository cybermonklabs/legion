#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=$script_dir/forced-order-run.sh
test2json=$(realpath "${1:?usage: forced-order-run.test.sh <test2json> <forced-order-output>}")
output=$(realpath "${2:?usage: forced-order-run.test.sh <test2json> <forced-order-output>}")
runner_packages=(./pkg)
runner_output=forced-order-output
runner_test2json=test2json

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
srcdir=$work/srcdir
mkdir -p "$srcdir/_main/mod/pkg" "$srcdir/_main/mod/later" "$srcdir/_main/bin" "$work/fake"
ln -s "$test2json" "$srcdir/_main/test2json"
ln -s "$output" "$srcdir/_main/forced-order-output"

cat >"$srcdir/_main/bin/pkg.test" <<'FAKE'
#!/usr/bin/env bash
if [ "$1" = -test.list ]; then
  printf '%s\n' "${LEGION_DEADLINE_END-unset}" >"$FAKE_DIR/discovery-deadline"
  printf '%s\n' "${LEGION_STACKS_AT-unset}" >"$FAKE_DIR/discovery-stacksat"
  printf '%s\n' $FAKE_TESTS
  if [[ ${PWD##*/} == later ]]; then
    if [[ ${FAKE_DISCOVERY_LONG:-} == 1 ]]; then
      for ((i = 0; i < 200; i++)); do
        [[ ! -e "$FAKE_DIR/long-started" ]] || break
        sleep 0.05
      done
      [[ -e "$FAKE_DIR/long-started" ]] || exit 7
      printf 'discovery:%s' "$FAKE_LONG_TEXT" >&2
      touch "$FAKE_DIR/discovery-held" "$FAKE_DIR/release-$FAKE_LONG"
      for ((i = 0; i < 600; i++)); do
        [[ ! -e "$FAKE_DIR/release-discovery" ]] || break
        sleep 0.05
      done
      [[ -e "$FAKE_DIR/release-discovery" ]] || exit 8
      printf ':end\n\ntrailing discovery diagnostic' >&2
    else
      printf 'discovery diagnostic\n' >&2
    fi
    exit "${FAKE_DISCOVERY_STATUS:-0}"
  fi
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
package=${PWD##*/}
touch "$FAKE_DIR/started-$package-$name"
trap 'touch "$FAKE_DIR/finished-$package-$name"' EXIT
printf '%s\n' "$timeout" >"$FAKE_DIR/timeout-$package-$name"
printf '%s\n' "${LEGION_DEADLINE_END-unset}" >"$FAKE_DIR/deadline-$package-$name"
printf '%s\n' "${LEGION_STACKS_AT-unset}" >"$FAKE_DIR/stacksat-$package-$name"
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
    touch "$FAKE_DIR/long-started"
    [[ -z ${FAKE_PEER:-} ]] || touch "$FAKE_DIR/release-$FAKE_PEER"
    hold
    printf ':end\n' ;;
esac
case " ${FAKE_PEER:-} " in
  *" $name "*)
    hold
    echo "peer diagnostic during the long line"
    touch "$FAKE_DIR/release-$FAKE_LONG" ;;
esac
case " ${FAKE_SKIPPED:-} " in
  *" $name "*)
    echo "--- SKIP: $name (0.00s)"
    echo PASS
    exit 0 ;;
esac
case " ${FAKE_FAILING:-} " in
  *" $name "*)
    echo "--- FAIL: $name (0.00s)"
    echo FAIL
    exit 1 ;;
esac
echo "--- PASS: ${FAKE_VERDICT_NAME:-$name} (0.00s)"
echo PASS
case " ${FAKE_PARTIAL:-} " in
  *" $name "*) printf 'trailing diagnostic from %s' "$name" ;;
esac
FAKE
chmod +x "$srcdir/_main/bin/pkg.test"
ln -s pkg.test "$srcdir/_main/bin/later.test"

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
    FAKE_DIR="$work/fake" "$@" bash "$runner" mod example.com/mod bin "$runner_test2json" "$runner_output" "$matrix" "${runner_packages[@]}" >"$work/out" 2>&1 &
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

echo "case: later discovery streams whole stderr lines without blocking an earlier case"
discovery_failures=$FAIL
runner_packages=(./pkg ./later)
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderLong FAKE_LONG=TestForcedOrderLong \
  FAKE_DISCOVERY_LONG=1 FAKE_LONG_TEXT="$long_text"
seen=$(appears '^TestForcedOrderLong: long:.*:end$')
check "the earlier case's complete long line shows while discovery is held" "$seen"
check "discovery has not been released" "$([[ -e "$work/fake/discovery-held" && ! -e "$work/fake/release-discovery" ]] && echo true || echo false)"
touch "$work/fake/release-discovery"
finish
check "discovery and both package cases pass" "$(is "$status" 0)"
check "the earlier diagnostic is not interleaved with discovery" \
  "$([ "$(grep -Fxc "TestForcedOrderLong: long:$long_text:end" <<<"$out")" -eq 2 ] && echo true || echo false)"
check "the discovery diagnostic is a separate complete line" \
  "$([ "$(grep -Fxc "example.com/mod/later discovery: discovery:$long_text:end" <<<"$out")" -eq 1 ] && echo true || echo false)"
check "the trailing discovery diagnostic is flushed" \
  "$(contains "$out" '^example.com/mod/later discovery: trailing discovery diagnostic$')"
check "an empty discovery line stays a serialized physical line" \
  "$(contains "$out" '^example.com/mod/later discovery: $')"
if (( FAIL > discovery_failures )); then
  printf 'later-discovery runner exit=%s; raw output follows:\n' "$status"
  cat "$work/out"
fi

echo "case: discovery failure preserves its status rather than scheduling its stdout names"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA FAKE_DISCOVERY_STATUS=7
finish
check "discovery failure fails the run" "$(is "$status" 1)"
check "discovery names its package and exit" "$(contains "$out" '^FAIL example.com/mod/later (discovery exited 7)$')"
check "the earlier case is allowed to finish" "$([ "$(grep -c '^TestForcedOrderA: ok example.com/mod/pkg$' <<<"$out")" -eq 1 ] && echo true || echo false)"
check "the earlier package's case executed and finished" \
  "$([[ -e "$work/fake/started-pkg-TestForcedOrderA" && -e "$work/fake/finished-pkg-TestForcedOrderA" ]] && echo true || echo false)"
check "the failed discovery schedules no later-package case" \
  "$([[ ! -e "$work/fake/started-later-TestForcedOrderA" && ! -e "$work/fake/finished-later-TestForcedOrderA" ]] && echo true || echo false)"
runner_packages=(./pkg)

echo "case: a case side by side that fails names itself in its failure"
start - "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB" FAKE_FAILING=TestForcedOrderB
finish
check "it exits 1" "$(is "$status" 1)"
check "the failure names the failed case" \
  "$(contains "$out" '^TestForcedOrderB: FAIL example.com/mod/pkg (test process exited [1-9][0-9]*)$')"
check "the failed case's own output is in the log" "$(contains "$out" '^TestForcedOrderB: --- FAIL: TestForcedOrderB')"
check "the other case passes" "$(contains "$out" '^TestForcedOrderA: ok example.com/mod/pkg$')"

echo "case: a case whose events do not all reach the log fails, naming the writer that failed"
mkdir -p "$work/badtee" "$work/failingtee"
printf '#!/usr/bin/env bash\ncat >/dev/null\nexit 3\n' >"$work/badtee/tee"
chmod +x "$work/badtee/tee"
real_tee=$(command -v tee)
cat >"$work/failingtee/tee" <<'BAD'
#!/usr/bin/env bash
"$REAL_TEE" "$@" || exit
exit 3
BAD
chmod +x "$work/failingtee/tee"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA PATH="$work/badtee:$PATH"
finish
check "it exits 1" "$(is "$status" 1)"
check "the failure identifies tee and its exit" \
  "$(contains "$out" 'TestForcedOrderA: FAIL .*tee.*3')"

cat >"$srcdir/_main/failing-test2json" <<'BAD'
#!/usr/bin/env bash
"$REAL_TEST2JSON" "$@" || exit
exit 11
BAD
chmod +x "$srcdir/_main/failing-test2json"
cat >"$srcdir/_main/faulty-output" <<'BAD'
#!/usr/bin/env bash
args=("$@")
prefix= line= write_line=0
while (( $# > 0 )); do
  case $1 in
    -prefix) prefix=$2; shift 2 ;;
    -line) line=$2; write_line=1; shift 2 ;;
    *) shift ;;
  esac
done
if (( write_line )); then
  if [[ $prefix == "example.com/mod/later discovery: " && $line == "discovery diagnostic" ]]; then
    [[ ${DISCOVERY_WRITER_STATUS:-0} == 0 ]] || exit "$DISCOVERY_WRITER_STATUS"
  fi
  if [[ ${REFUSE_LATER_VERDICT:-} == 1 && $line == "FAIL example.com/mod/later ("* ]]; then
    exit 17
  fi
  [[ ${REFUSE_VERDICTS:-} != 1 && ${WRITER_FAULT:-} != refuse ]] || exit 17
  exec "$REAL_OUTPUT" "${args[@]}"
fi
"$REAL_OUTPUT" "${args[@]}" || exit
case ${WRITER_FAULT:-} in
  exit) exit 23 ;;
  term) kill -TERM "$$" ;;
esac
BAD
chmod +x "$srcdir/_main/faulty-output"
runner_output=faulty-output
for fault in exit term refuse; do
  echo "case: forced-order-output $fault cannot produce a successful case verdict"
  start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA REAL_OUTPUT="$output" WRITER_FAULT="$fault"
  finish
  case $fault in exit) writer_status=23 ;; term) writer_status=143 ;; refuse) writer_status=17 ;; esac
  check "$fault: it exits 1" "$(is "$status" 1)"
  check "$fault: the failure names the case, writer and exit" \
    "$(contains "$out" "^TestForcedOrderA: FAIL .*forced-order-output.*$writer_status")"
  check "$fault: no ok verdict reaches the log" "$(is "$(contains "$out" '^TestForcedOrderA: ok ')" false)"
done

for matrix in - TestForcedOrderA; do
  for fault in pass native-fail test2json tee exit term missing-pass test2json-exit test2json-tee tee-exit test2json-tee-exit; do
    runner_test2json=test2json
    fault_env=(FAKE_TESTS=TestForcedOrderA REAL_OUTPUT="$output")
    reports=(1)
    cause=
    case $fault in
      native-fail) fault_env+=(FAKE_FAILING=TestForcedOrderA); cause='test process exited 1' ;;
      test2json)
        runner_test2json=failing-test2json
        fault_env+=(REAL_TEST2JSON="$test2json")
        cause='test process exited 11' ;;
      tee) fault_env+=(PATH="$work/badtee:$PATH"); cause='tee exited 3' ;;
      exit) fault_env+=(WRITER_FAULT=exit); cause='forced-order-output exited 23' ;;
      term) fault_env+=(WRITER_FAULT=term); cause='forced-order-output exited 143' ;;
      missing-pass) fault_env+=(FAKE_VERDICT_NAME=TestForcedOrderOther); cause='TestForcedOrderA did not pass' ;;
      test2json-exit|test2json-tee|tee-exit|test2json-tee-exit)
        reports=(0 1)
        case $fault in
          test2json-exit) cause='forced-order-output exited 23.*test process exited 11' ;;
          test2json-tee) cause='tee exited 3.*test process exited 11' ;;
          tee-exit) cause='forced-order-output exited 23.*tee exited 3' ;;
          test2json-tee-exit) cause='forced-order-output exited 23.*tee exited 3.*test process exited 11' ;;
        esac
        if [[ $fault == test2json-* ]]; then
          runner_test2json=failing-test2json
          fault_env+=(REAL_TEST2JSON="$test2json")
        fi
        if [[ $fault == *tee* ]]; then
          fault_env+=(PATH="$work/failingtee:$PATH" REAL_TEE="$real_tee")
        fi
        if [[ $fault == *exit ]]; then
          fault_env+=(WRITER_FAULT=exit)
        fi ;;
    esac
    for refuse_verdict in "${reports[@]}"; do
      echo "case: $matrix preserves $fault context with verdict refusal $refuse_verdict"
      start "$matrix" "$(in_a_minute)" "${fault_env[@]}" REFUSE_VERDICTS="$refuse_verdict"
      finish
      check "$matrix $fault: the run fails" "$(is "$status" 1)"
      if (( refuse_verdict )); then
        check "$matrix $fault: fallback names package, case and verdict writer 17" \
          "$(contains "$out" '^TestForcedOrderA: FAIL example.com/mod/pkg .*forced-order-output exited 17 while writing a log line')"
        if [[ -n $cause ]]; then
          check "$matrix $fault: the original failure survives before verdict writer 17" \
            "$(contains "$out" "^TestForcedOrderA: FAIL example.com/mod/pkg .*$cause.*forced-order-output exited 17 while writing a log line")"
        fi
      else
        prefix=
        [[ $matrix != - ]] || prefix='TestForcedOrderA: '
        check "$matrix $fault: the verdict names the package, case and every stage failure in order" \
          "$(contains "$out" "^${prefix}FAIL example.com/mod/pkg (TestForcedOrderA.*$cause)$")"
        check "$matrix $fault: no reporting failure is invented" \
          "$(is "$(contains "$out" 'while writing a log line')" false)"
      fi
      case $fault in
        test2json-exit)
          check "$matrix $fault: successful tee contributes no failure" \
            "$(is "$(contains "$out" 'tee exited ')" false)" ;;
        test2json-tee)
          check "$matrix $fault: successful renderer contributes no failure" \
            "$(is "$(contains "$out" 'output did not all reach the log: forced-order-output exited ')" false)" ;;
        tee-exit)
          check "$matrix $fault: successful test process contributes no failure" \
            "$(is "$(contains "$out" 'test process exited ')" false)" ;;
      esac
      check "$matrix $fault: no refused case ok is replayed" \
        "$(is "$(contains "$out" '^\(TestForcedOrderA: \)\?ok example.com/mod/pkg$')" false)"
      case $fault in
        pass|test2json|exit|term|test2json-exit|test2json-tee|tee-exit|test2json-tee-exit)
          check "$matrix $fault: the case's native PASS remains visible" \
            "$(contains "$out" '--- PASS: TestForcedOrderA (0.00s)')" ;;
        native-fail)
          check "$matrix $fault: the case's native failure remains visible" \
            "$(contains "$out" '--- FAIL: TestForcedOrderA (0.00s)')" ;;
      esac
      check "$matrix $fault: the native case executed and finished" \
        "$([[ -e "$work/fake/started-pkg-TestForcedOrderA" && -e "$work/fake/finished-pkg-TestForcedOrderA" ]] && echo true || echo false)"
    done
  done
done
runner_test2json=test2json

echo "case: discovery refuses stdout names when its diagnostics cannot be written"
runner_packages=(./pkg ./later)
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA REAL_OUTPUT="$output" DISCOVERY_WRITER_STATUS=19
finish
check "discovery writer refusal fails the run" "$(is "$status" 1)"
check "the refusal names discovery, forced-order-output and its exit" \
  "$(contains "$out" '^example.com/mod/later discovery: FAIL .*forced-order-output exited 19')"
check "the earlier package's case executed and finished" \
  "$([[ -e "$work/fake/started-pkg-TestForcedOrderA" && -e "$work/fake/finished-pkg-TestForcedOrderA" ]] && echo true || echo false)"
check "the earlier package's successful verdict remains visible" \
  "$(contains "$out" '^TestForcedOrderA: ok example.com/mod/pkg$')"
check "failed diagnostics schedule no later-package case" \
  "$([[ ! -e "$work/fake/started-later-TestForcedOrderA" && ! -e "$work/fake/finished-later-TestForcedOrderA" ]] && echo true || echo false)"

for matrix in - TestForcedOrderA; do
  for fault in process diagnostics composed; do
    echo "case: $matrix preserves discovery $fault status when its failure report is refused"
    fault_env=(FAKE_TESTS=TestForcedOrderA REAL_OUTPUT="$output" REFUSE_LATER_VERDICT=1)
    causes=()
    if [[ $fault != diagnostics ]]; then
      fault_env+=(FAKE_DISCOVERY_STATUS=7)
      causes+=('discovery exited 7')
    fi
    if [[ $fault != process ]]; then
      fault_env+=(DISCOVERY_WRITER_STATUS=19)
      causes+=('forced-order-output exited 19 while writing discovery diagnostics')
    fi
    start "$matrix" "$(in_a_minute)" "${fault_env[@]}"
    finish
    check "$matrix $fault: discovery failure fails the run" "$(is "$status" 1)"
    for cause in "${causes[@]}"; do
      check "$matrix $fault: the original discovery failure ($cause) and reporting writer 17 stay distinct" \
        "$(contains "$out" "FAIL example.com/mod/later ($cause).*forced-order-output exited 17 while writing a log line")"
    done
    check "$matrix $fault: the earlier package's case executed and finished" \
      "$([[ -e "$work/fake/started-pkg-TestForcedOrderA" && -e "$work/fake/finished-pkg-TestForcedOrderA" ]] && echo true || echo false)"
    prefix=
    [[ $matrix != - ]] || prefix='TestForcedOrderA: '
    check "$matrix $fault: the earlier package's legitimate ok remains visible" \
      "$(contains "$out" "^${prefix}ok example.com/mod/pkg$")"
    check "$matrix $fault: the earlier case's native PASS remains visible" \
      "$(contains "$out" '--- PASS: TestForcedOrderA (0.00s)')"
    check "$matrix $fault: the later listed case never executes" \
      "$([[ ! -e "$work/fake/started-later-TestForcedOrderA" && ! -e "$work/fake/finished-later-TestForcedOrderA" ]] && echo true || echo false)"
  done
done
runner_packages=(./pkg)

echo "case: no listed tests retains its diagnostic when the writer refuses it"
start - "$(in_a_minute)" FAKE_TESTS= REAL_OUTPUT="$output" REFUSE_VERDICTS=1
finish
check "empty discovery fails the run" "$(is "$status" 1)"
check "empty discovery retains its package, diagnostic and writer status" \
  "$(contains "$out" '^FAIL example.com/mod/pkg (no TestForcedOrder test listed).*forced-order-output exited 17 while writing a log line')"
check "empty discovery executes no case" \
  "$([[ ! -e "$work/fake/started-pkg-TestForcedOrderA" ]] && echo true || echo false)"

echo "case: an unscheduled shard retains its diagnostic when the writer refuses it"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA REAL_OUTPUT="$output" REFUSE_VERDICTS=1 \
  TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX=1 TEST_SHARD_STATUS_FILE="$work/tmp/shard-status"
finish
check "the unscheduled shard fails the run" "$(is "$status" 1)"
check "the unscheduled shard retains its identity, diagnostic and writer status" \
  "$(contains "$out" '^FAIL example.com/mod (shard 1 of 2 did not schedule its cases).*forced-order-output exited 17 while writing a log line')"
check "the other shard's listed case never executes here" \
  "$([[ ! -e "$work/fake/started-pkg-TestForcedOrderA" && ! -e "$work/fake/finished-pkg-TestForcedOrderA" ]] && echo true || echo false)"
runner_output=forced-order-output

echo "case: a wrong passing name or an unapproved skip does not pass the requested case"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA FAKE_VERDICT_NAME=TestForcedOrderOther
finish
check "a different passing name fails" "$(is "$status" 1)"
check "the requested case did not pass" "$(contains "$out" '^TestForcedOrderA: FAIL .*TestForcedOrderA did not pass')"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA FAKE_SKIPPED=TestForcedOrderA
finish
check "an unapproved skip fails" "$(is "$status" 1)"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA FAKE_SKIPPED=TestForcedOrderA FORCED_ORDER_MAY_SKIP=TestForcedOrderA
finish
check "an explicitly allowed skip passes" "$(is "$status" 0)"

echo "case: malformed test2json output fails the case, naming forced-order-output"
cat >"$srcdir/_main/bad-test2json" <<'BAD'
#!/usr/bin/env bash
printf '{"Output":\n'
BAD
chmod +x "$srcdir/_main/bad-test2json"
runner_test2json=bad-test2json
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA
finish
check "malformed test2json exits 1" "$(is "$status" 1)"
check "the failure names forced-order-output" "$(contains "$out" '^TestForcedOrderA: FAIL forced-order-output')"
runner_test2json=test2json

echo "case: a nonzero test2json exit fails even after valid passing events"
runner_test2json=failing-test2json
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA REAL_TEST2JSON="$test2json"
finish
check "a nonzero test2json exit fails the case" "$(is "$status" 1)"
check "the case reports the test process's exit status" "$(contains "$out" '^TestForcedOrderA: FAIL .*test process exited 11')"
check "test2json failure emits no ok verdict" "$(is "$(contains "$out" '^TestForcedOrderA: ok ')" false)"
runner_test2json=test2json

echo "case: cases a matrix shard runs one after another keep Go's own lines"
start TestForcedOrderB "$(in_a_minute)" FAKE_TESTS="TestForcedOrderA TestForcedOrderB"
finish
check "it exits 0" "$(is "$status" 0)"
check "A's run line is Go's" "$(contains "$out" '^=== RUN   TestForcedOrderA$')"
check "B's verdict is the package's" "$(contains "$out" '^ok example.com/mod/pkg$')"

echo "case: a held matrix case prints unprefixed stacks and can pass after release"
start TestForcedOrderHeld "$(date +%s)" FAKE_TESTS=TestForcedOrderHeld FAKE_HELD=TestForcedOrderHeld
seen=$(appears "^$stacks_line")
stack_seen=$(appears '^goroutine 1 \[running\]:$')
check "the matrix watchdog header shows while held" "$seen"
check "the matrix stack shows while held" "$stack_seen"
check "the held matrix case has not passed" "$(is "$(contains "$(cat "$work/out")" '^--- PASS: TestForcedOrderHeld')" false)"
touch "$work/fake/release-TestForcedOrderHeld"
finish
check "the released matrix case exits 0" "$(is "$status" 0)"
check "the released case's own PASS is unprefixed" "$(contains "$out" '^--- PASS: TestForcedOrderHeld')"
check "the matrix package verdict is unprefixed" "$(contains "$out" '^ok example.com/mod/pkg$')"
check "no matrix line has a case prefix" "$(is "$(contains "$out" '^TestForcedOrderHeld: ')" false)"

echo "case: a case keeps go test's alarm as GO_TEST_TIMEOUT sets it, never sees LEGION_DEADLINE_END, and gets LEGION_STACKS_AT"
end=$(in_a_minute)
start - "$end" FAKE_TESTS="TestForcedOrderA TestForcedOrderB"
finish
check "it exits 0" "$(is "$status" 0)"
check "the alarm is go test's default, 10m" "$(is "$(cat "$work/fake/timeout-pkg-TestForcedOrderA")" 10m)"
check "the binary has no LEGION_DEADLINE_END" "$(is "$(cat "$work/fake/deadline-pkg-TestForcedOrderA")" unset)"
check "LEGION_STACKS_AT is the budget's end" "$(is "$(cat "$work/fake/stacksat-pkg-TestForcedOrderA")" "$end")"
check "discovery has no LEGION_DEADLINE_END" "$(is "$(cat "$work/fake/discovery-deadline")" unset)"
check "discovery gets the same LEGION_STACKS_AT" "$(is "$(cat "$work/fake/discovery-stacksat")" "$end")"
start - "$(in_a_minute)" FAKE_TESTS=TestForcedOrderA GO_TEST_TIMEOUT=3m
finish
check "GO_TEST_TIMEOUT sets the alarm" "$(is "$(cat "$work/fake/timeout-pkg-TestForcedOrderA")" 3m)"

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
