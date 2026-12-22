#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.test.sh: nineteen cases for refusals, events and verdicts.
# Each refusal case requires a non-zero exit and its own message, with nothing printed past the
# refusal. A stand-in that fails earlier must fail each refusal case. The summary, interleaved
# and -split-bus cases use a temporary Go module. Needs internal/testnats/hooktest/skiponly/.
set -u
here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
out="$(mktemp -d)"
trap 'rm -rf -- "$out"' EXIT
failed=0

# The stand-in: a line forced-order.sh prints when go mod download fails, and its exit status.
early="$out/early-failure.sh"
cat >"$early" <<'EOF'
#!/usr/bin/env bash
echo "forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v2.15.4" >&2
exit 1
EOF
chmod +x "$early"

# judge <script> <log> <message> <absent> <args...>: whether <script> <args...>, run in packages/envoy,
# exits non-zero, prints <message> (fixed text) and prints no line matching <absent> (grep -E). It
# prints why.
judge() {
  local script=$1 log=$2 message=$3 absent=$4 code=0
  shift 4
  (cd "$envoy" && RUNNER_TEMP="$out/runner" "$script" "$@") >"$log" 2>&1 || code=$?
  if [ "$code" -eq 0 ]; then
    echo "exit 0, want a refusal"
    return 1
  fi
  if ! grep -qF -- "$message" "$log"; then
    echo "exit $code without the refusal's message \"$message\"; its last line: $(tail -n 1 "$log")"
    return 1
  fi
  if grep -qE -- "$absent" "$log"; then
    echo "exit $code, but the output holds /$absent/: $(grep -E -- "$absent" "$log" | head -n 1)"
    return 1
  fi
  echo "exit $code: $(grep -F -- "$message" "$log" | head -n 1)"
}

# refused <name> <message> <absent> <args...>
refused() {
  local name=$1 message=$2 absent=$3 why
  shift 3
  if why="$(judge "$early" "$out/$name.control" "$message" "$absent" "$@")"; then
    echo "FAIL $name: the case passes a run that fails early for another reason ($why)"
    failed=$((failed + 1))
    return
  fi
  echo "control $name: a run that fails early for another reason fails the case ($why)"
  if why="$(judge scripts/forced-order.sh "$out/$name" "$message" "$absent" "$@")"; then
    echo "PASS $name: $why"
  else
    echo "FAIL $name: $why: forced-order.sh $*"
    failed=$((failed + 1))
  fi
}

# A package whose forced-order tests all skip runs no forced-order test.
refused skip-only 'forced-order.sh: no TestForcedOrder test ran in: github.com/sjawhar/envoy/internal/testnats/hooktest/skiponly' \
  '^ok[[:space:]]' ./internal/testnats/hooktest/skiponly/
# -drop names a hold point; a name that is none is refused before any line of nats-server is cut
# and before the build, so a control never "fails" on a compile error.
refused drop-not-a-point 'forced-order.sh: -drop stream: no hook of nats-server ' \
  'dropped [0-9]+ hook line|^# github.com/nats-io/nats-server' -drop stream ./internal/testnats/hooktest/
# -server with an empty value is no version, not the default.
refused server-empty "forced-order.sh: -server '' names no version" \
  '^=== RUN' -server '' ./internal/testnats/hooktest/
# -timeout with an empty value is no duration, not go test's 10 minutes.
refused timeout-empty "forced-order.sh: -timeout '' names no duration" \
  '^=== RUN' -timeout '' ./internal/testnats/hooktest/
# -C with an empty value names no module, not the caller's directory.
refused c-empty "forced-order.sh: -C '' names no module directory" \
  '^=== RUN' -C '' ./internal/testnats/hooktest/
# A module whose go.mod replaces nats-server requires one version and links another, and the
# hooked copy would take the replacement's place: the script refuses it rather than hook the
# version the requirement names. The fixture replaces it with a local module, so no go command
# needs the network; its directory is not named for the case, whose log is $out/<case name>. It
# is a module with no workspace, so the case runs with GOWORK=off: a go.work in a directory above
# $TMPDIR would otherwise take it in, and the script would refuse that workspace instead.
mkdir -p "$out/replacing-module/fork"
printf 'module github.com/nats-io/nats-server/v2\n\ngo 1.21\n' >"$out/replacing-module/fork/go.mod"
printf 'module example.com/replaced\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n\nreplace github.com/nats-io/nats-server/v2 => ./fork\n' \
  >"$out/replacing-module/go.mod"
GOWORK=off refused replaced 'replaces github.com/nats-io/nats-server/v2 with ./fork' \
  '^forced-order.sh: nats-server v[0-9]' -C "$out/replacing-module" .

# A workspace whose go.work replaces a module with a directory: the script's copy of go.work is in
# another directory, where the relative path would name something else, so it refuses it. A
# replace with a module version, as the root go.work's gorilla/websocket hold is, is copied: every
# other case here runs under that go.work.
mkdir -p "$out/replacing-workspace/fork"
printf 'module example.com/fork\n\ngo 1.21\n' >"$out/replacing-workspace/fork/go.mod"
printf 'module example.com/inworkspace\n\ngo 1.21\n' >"$out/replacing-workspace/go.mod"
printf 'go 1.21\n\nuse .\n\nreplace example.com/fork => ./fork\n' >"$out/replacing-workspace/go.work"
GOWORK="$out/replacing-workspace/go.work" refused workspace-directory-replace \
  'replaces 1 module(s) with a directory, which the copy of it cannot carry' \
  '^forced-order.sh: nats-server v[0-9]' -C "$out/replacing-workspace" .

# The failing fixture prints a line shaped like a package's `ok` line.
# The log must show it once, alongside Go's verdict lines and without an appended summary.
fixture="$out/summary-module"
mkdir -p "$fixture/mixed" "$fixture/pass" "$out/summary-runner" "$out/local"
printf 'module example.com/summary\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n' >"$fixture/go.mod"
cat >"$fixture/mixed/summary_test.go" <<'EOF'
package mixed

import (
	"fmt"
	"testing"
)

func TestForcedOrderPasses(t *testing.T) {}
func TestForcedOrderFails(t *testing.T) {
	fmt.Println("ok\tfixture-output")
	t.Fatal("a fixture failure")
}
func TestForcedOrderSkips(t *testing.T) { t.Skip("a fixture skip") }
EOF
printf 'package pass\n\nimport "testing"\n\nfunc TestForcedOrderPasses(t *testing.T) {}\n' >"$fixture/pass/summary_test.go"
status=0
RUNNER_TEMP="$out/summary-runner" GOWORK=off "$here/forced-order.sh" -C "$fixture" ./mixed \
  >"$out/summary.log" 2>&1 || status=$?
sed 's/\x1b\[[0-9;]*m//g' "$out/summary.log" >"$out/summary.no-color.log"
events=("$out/summary-runner/go-test-events"/forced-order-*.jsonl)
if [ "$status" -eq 1 ] && [ "${#events[@]}" -eq 1 ] && [ -s "${events[0]}" ] &&
  jq -es 'map(select(.Test and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action) == ["pass", "fail", "skip"]' "${events[0]}" >/dev/null &&
  [ "$(grep -cxF $'ok\tfixture-output' "$out/summary.log")" -eq 1 ] &&
  grep -q '^--- PASS: TestForcedOrderPasses ' "$out/summary.log" &&
  grep -q '^--- FAIL: TestForcedOrderFails ' "$out/summary.log" &&
  grep -q '^--- SKIP: TestForcedOrderSkips ' "$out/summary.log" &&
  ! grep -qE '^(DONE |=== (Skipped|Failed|(SKIP|FAIL):))' "$out/summary.no-color.log" &&
  grep -q '^FAIL[[:space:]]\+example.com/summary/mixed' "$out/summary.log" &&
  ! grep -qF 'no TestForcedOrder test ran in:' "$out/summary.log"; then
  echo "PASS summary: Go's verbose verdict and one events file, with no appended summary"
else
  echo "FAIL summary: exit $status"
  cat "$out/summary.log"
  failed=$((failed + 1))
fi

# Both packages' PASS lines can arrive before either package's ok line. A single count
# reset at the first ok would wrongly report the second package as having skipped all tests.
mkdir "$out/interleaved-bin"
cat >"$out/interleaved-bin/go" <<'EOF'
#!/usr/bin/env bash
# List the fixture's tests without compiling them.
if [ "$1" = test ]; then
  for arg in "${@:2}"; do
    [ "$arg" = -list ] || continue
    printf '%s\n' TestForcedOrderPasses
    printf 'ok  \texample.com/summary/pass\t0.001s\n'
    printf '%s\n' TestForcedOrderPasses TestForcedOrderFails TestForcedOrderSkips
    printf 'ok  \texample.com/summary/mixed\t0.001s\n'
    exit 0
  done
fi
if [ "$1 ${2:-}" != "test -json" ]; then
  exec "$REAL_GO" "$@"
fi
if [ "${FORCED_ORDER_INTERLEAVED_FAILURE:-}" = 1 ]; then
  cat <<'EVENTS'
{"Action":"output","Package":"example.com/summary/pass","Output":"long-line-first-chunk"}
{"Action":"output","Package":"example.com/summary/mixed","Test":"TestForcedOrderFails","Output":"--- FAIL: TestForcedOrderFails (0.00s)\n"}
{"Action":"fail","Package":"example.com/summary/mixed","Test":"TestForcedOrderFails","Elapsed":0}
{"Action":"output","Package":"example.com/summary/mixed","Output":"FAIL\texample.com/summary/mixed\t0.001s\n"}
{"Action":"fail","Package":"example.com/summary/mixed","Elapsed":0.001}
{"Action":"output","Package":"example.com/summary/pass","Output":"-rest-of-line\n"}
{"Action":"output","Package":"example.com/summary/pass","Test":"TestForcedOrderPasses","Output":"--- PASS: TestForcedOrderPasses (0.00s)\n"}
{"Action":"pass","Package":"example.com/summary/pass","Test":"TestForcedOrderPasses","Elapsed":0}
{"Action":"output","Package":"example.com/summary/pass","Output":"ok  \texample.com/summary/pass\t0.001s\n"}
{"Action":"pass","Package":"example.com/summary/pass","Elapsed":0.001}
EVENTS
  exit 1
fi
for pkg in example.com/summary/pass example.com/summary/mixed; do
  printf '{"Action":"start","Package":"%s"}\n' "$pkg"
  printf '{"Action":"run","Package":"%s","Test":"TestForcedOrderPasses"}\n' "$pkg"
  if [ "${FORCED_ORDER_PARTIAL_CHUNK:-}" = 1 ] && [ "$pkg" = example.com/summary/mixed ]; then
    printf '{"Action":"skip","Package":"%s","Test":"TestForcedOrderPasses"}\n' "$pkg"
    continue
  fi
  printf '{"Action":"output","Package":"%s","Test":"TestForcedOrderPasses","Output":"--- PASS: TestForcedOrderPasses (0.00s)\\n"}\n' "$pkg"
  printf '{"Action":"pass","Package":"%s","Test":"TestForcedOrderPasses","Elapsed":0}\n' "$pkg"
done
for pkg in example.com/summary/pass example.com/summary/mixed; do
  if [ "${FORCED_ORDER_PARTIAL_CHUNK:-}" = 1 ] && [ "$pkg" = example.com/summary/mixed ]; then
    printf '%s\n' '{"Action":"output","Package":"example.com/summary/pass","Output":"partial-chunk-no-newline"}'
  fi
  printf '{"Action":"output","Package":"%s","Output":"ok \\t%s\\t0.001s\\n"}\n' "$pkg" "$pkg"
  printf '{"Action":"pass","Package":"%s","Elapsed":0.001}\n' "$pkg"
done
EOF
chmod +x "$out/interleaved-bin/go"

status=0
env -u RUNNER_TEMP TMPDIR="$out/local" GOWORK=off REAL_GO="$(type -P go)" PATH="$out/interleaved-bin:$PATH" FORCED_ORDER_PARTIAL_CHUNK=0 \
  "$here/forced-order.sh" -C "$fixture" ./pass ./mixed \
  >"$out/local.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderPasses' "$out/local.log" &&
  grep -q '^ok[[:space:]]\+example.com/summary/pass' "$out/local.log" &&
  grep -q '^ok[[:space:]]\+example.com/summary/mixed' "$out/local.log" &&
  ! grep -q 'no TestForcedOrder test ran in:' "$out/local.log" &&
  [ -z "$(find "$out/local" -mindepth 1 -print)" ]; then
  echo "PASS local: interleaved passing packages keep their verdicts, and the run leaves no file behind"
else
  echo "FAIL local: exit $status"
  cat "$out/local.log"
  failed=$((failed + 1))
fi

# test2json can split long output lines across events. Another package's unterminated
# chunk must not hide the skip-only package's ok event or its replacement FAIL line.
status=0
env -u RUNNER_TEMP GOWORK=off REAL_GO="$(type -P go)" PATH="$out/interleaved-bin:$PATH" FORCED_ORDER_PARTIAL_CHUNK=1 \
  "$here/forced-order.sh" -C "$fixture" ./pass ./mixed \
  >"$out/partial-chunk.log" 2>&1 || status=$?
if [ "$status" -ne 0 ] &&
  grep -qxF $'FAIL\texample.com/summary/mixed\t(forced-order.sh: every TestForcedOrder test of the package skipped, so none ran)' "$out/partial-chunk.log" &&
  grep -qxF 'forced-order.sh: no TestForcedOrder test ran in: example.com/summary/mixed' "$out/partial-chunk.log" &&
  ! grep -qE '^ok[[:blank:]]+example\.com/summary/mixed[[:blank:]]' "$out/partial-chunk.log"; then
  echo "PASS partial-chunk: unterminated output does not hide the skip-only package"
else
  echo "FAIL partial-chunk: exit $status"
  cat "$out/partial-chunk.log"
  failed=$((failed + 1))
fi

# An open line from the passing package must not swallow the failing test's verdict.
status=0
env -u RUNNER_TEMP GOWORK=off REAL_GO="$(type -P go)" PATH="$out/interleaved-bin:$PATH" FORCED_ORDER_INTERLEAVED_FAILURE=1 \
  "$here/forced-order.sh" -C "$fixture" ./pass ./mixed \
  >"$out/interleaved-failure.log" 2>&1 || status=$?
if [ "$status" -eq 1 ] &&
  grep -qxF -- '--- FAIL: TestForcedOrderFails (0.00s)' "$out/interleaved-failure.log" &&
  grep -qxF $'FAIL\texample.com/summary/mixed\t0.001s' "$out/interleaved-failure.log" &&
  grep -qxF $'ok  \texample.com/summary/pass\t0.001s' "$out/interleaved-failure.log" &&
  grep -qxF 'long-line-first-chunk' "$out/interleaved-failure.log" &&
  ! grep -qF 'no TestForcedOrder test ran in:' "$out/interleaved-failure.log"; then
  echo "PASS interleaved-failure: an open line from another package does not hide Go's verdicts"
else
  echo "FAIL interleaved-failure: exit $status"
  cat "$out/interleaved-failure.log"
  failed=$((failed + 1))
fi

# -split-bus: a stand-in go writes a stand-in bus test binary for `go test -c`, which lists three
# tests and, under FORCED_ORDER_SPLIT, leaves one out, ends one twice, skips them all, fails one or
# hangs in the last one; go tool test2json is Go's own. The census must refuse each wrong set and
# name the test.
mkdir -p "$out/split-bin" "$fixture/internal/bus"
cat >"$out/split-bin/go" <<'EOF'
#!/usr/bin/env bash
if [ "$1" = test ]; then
  for arg in "${@:2}"; do
    [ "$arg" = -list ] || continue
    printf '%s\n' TestForcedOrderA TestForcedOrderB TestForcedOrderC
    printf 'ok  \texample.com/summary/internal/bus\t0.001s\n'
    exit 0
  done
  for at in $(seq 2 "$#"); do
    [ "${!at}" = -c ] || continue
    for out in $(seq 2 "$#"); do
      [ "${!out}" = -o ] || continue
      next=$((out + 1))
      cat >"${!next}" <<'BINARY'
#!/usr/bin/env bash
names=(TestForcedOrderA TestForcedOrderB TestForcedOrderC)
run=
for arg; do
  case $arg in
    -test.list) printf '%s\n' "${names[@]}"; exit 0 ;;
    -test.run=*) run=${arg#-test.run=} ;;
  esac
done
status=0
for name in "${names[@]}"; do
  [[ $name =~ $run ]] || continue
  case ${FORCED_ORDER_SPLIT:-}:$name in
    missing:TestForcedOrderC) continue ;;
  esac
  printf '=== RUN   %s\n' "$name"
  case ${FORCED_ORDER_SPLIT:-}:$name in
    skip:*) printf -- '--- SKIP: %s (0.00s)\n' "$name" ;;
    fail:TestForcedOrderB) printf -- '--- FAIL: %s (0.00s)\n' "$name"; status=1 ;;
    hang:TestForcedOrderC) exec sleep 300 ;;
    duplicate:TestForcedOrderA) printf -- '--- PASS: %s (0.00s)\n=== RUN   %s\n--- PASS: %s (0.00s)\n' "$name" "$name" "$name" ;;
    *) printf -- '--- PASS: %s (0.00s)\n' "$name" ;;
  esac
done
if [ "$status" -eq 0 ]; then echo PASS; else echo FAIL; fi
exit "$status"
BINARY
      chmod +x "${!next}"
      exit 0
    done
  done
fi
exec "$REAL_GO" "$@"
EOF
chmod +x "$out/split-bin/go"

# split_case <name> <mode> <want status> <message>...: forced-order.sh -split-bus on the stand-in,
# with FORCED_ORDER_SPLIT=<mode> and ./internal/bus/ and $split_extra as its packages, exits <want
# status> (any non-zero for "fail") and prints each message (a fixed string).
split_case() {
  local name=$1 mode=$2 want=$3 status=0 message
  shift 3
  # shellcheck disable=SC2086 # split_extra is a list of package words
  env RUNNER_TEMP="$out/$name.runner" GOWORK=off REAL_GO="$(type -P go)" PATH="$out/split-bin:$PATH" FORCED_ORDER_SPLIT="$mode" \
    TEST_UNDECLARED_OUTPUTS_DIR="$out/$name.outputs" \
    "$here/forced-order.sh" -C "$fixture" -split-bus ./internal/bus/ ${split_extra:-} >"$out/$name.log" 2>&1 || status=$?
  if { [ "$want" = fail ] && [ "$status" -eq 0 ]; } || { [ "$want" != fail ] && [ "$status" -ne "$want" ]; }; then
    echo "FAIL $name: exit $status, want $want"
    cat "$out/$name.log"
    failed=$((failed + 1))
    return
  fi
  for message; do
    if ! grep -qF -- "$message" "$out/$name.log"; then
      echo "FAIL $name: exit $status without \"$message\""
      cat "$out/$name.log"
      failed=$((failed + 1))
      return
    fi
  done
  echo "PASS $name: exit $status"
}
split_case split-complete '' 0 'bus process 1/3: run TestForcedOrderA' 'bus process 1/3: pass TestForcedOrderA' \
  'bus process 1/3: 1 ended, 1 passed, 0 skipped: TestForcedOrderA' \
  'bus process 3/3: 1 ended, 1 passed, 0 skipped: TestForcedOrderC'
# The summaries are output events of the bus package, after every process's events.
events=("$out/split-complete.runner/go-test-events"/forced-order-*.jsonl)
if [ "${#events[@]}" -eq 1 ] && [ -f "${events[0]}" ] &&
  [ "$(tail -n 3 "${events[0]}" | jq -r 'select(.Action == "output" and .Package == "github.com/sjawhar/envoy/internal/bus") | .Output' |
    grep -c '^forced-order\.sh: bus process [123]/3: 1 ended, 1 passed, 0 skipped: TestForcedOrder[ABC]$')" -eq 3 ]; then
  echo "PASS split-events: the three summaries end the events file"
else
  echo "FAIL split-events: the events file does not end with the three summaries"
  cat "${events[@]}"
  failed=$((failed + 1))
fi
split_case split-missing missing fail '-split-bus: of the 3 listed bus tests: TestForcedOrderC never ended'
split_case split-duplicate duplicate fail '-split-bus: of the 3 listed bus tests: TestForcedOrderA ended 2 times'
split_case split-all-skipped skip fail '-split-bus: of the 3 listed bus tests: none passed'
split_case split-failure fail 1 '--- FAIL: TestForcedOrderB' 'bus process 2/3 failed'
# A package beside the bus processes fails the run too: ./mixed holds a failing test.
split_extra=./mixed split_case split-other-failure '' 1 '--- FAIL: TestForcedOrderFails'

# A deadline's TERM to the process group, as bazel/sh/deadline.sh's timeout sends it, must leave the
# running bus test named in the log and its process's events in the test's outputs.
status=0
env -u RUNNER_TEMP GOWORK=off REAL_GO="$(type -P go)" PATH="$out/split-bin:$PATH" FORCED_ORDER_SPLIT=hang \
  TEST_UNDECLARED_OUTPUTS_DIR="$out/split-deadline.outputs" \
  timeout --signal=TERM --kill-after=10s 120 "$here/forced-order.sh" -C "$fixture" -split-bus ./internal/bus/ \
  >"$out/split-deadline.log" 2>&1 &
deadline=$!
for _ in $(seq 600); do
  grep -qF 'bus process 3/3: run TestForcedOrderC' "$out/split-deadline.log" && break
  sleep 0.1
done
kill -TERM "$deadline" 2>/dev/null
wait "$deadline" || status=$?
if [ "$status" -ne 0 ] && grep -qF 'bus process 3/3: run TestForcedOrderC' "$out/split-deadline.log" &&
  grep -qF '"Test":"TestForcedOrderC"' "$out/split-deadline.outputs/forced-order-bus-3.jsonl"; then
  echo "PASS split-deadline: exit $status, the running test named and its process's events kept"
else
  echo "FAIL split-deadline: exit $status"
  cat "$out/split-deadline.log"
  failed=$((failed + 1))
fi

echo "forced-order.test.sh: $failed failed of 19"
[ "$failed" -eq 0 ]
