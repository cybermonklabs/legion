#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.test.sh: nine cases for refusals, events and verdicts.
# Each refusal case requires a non-zero exit and its own message, with nothing printed past the
# refusal. A stand-in that fails earlier must fail each refusal case. The summary and
# interleaved cases use a temporary Go module. Needs internal/testnats/hooktest/skiponly/.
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
echo "forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v2.15.1" >&2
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
printf 'module example.com/replaced\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.1\n\nreplace github.com/nats-io/nats-server/v2 => ./fork\n' \
  >"$out/replacing-module/go.mod"
GOWORK=off refused replaced 'replaces github.com/nats-io/nats-server/v2 with ./fork' \
  '^forced-order.sh: nats-server v[0-9]' -C "$out/replacing-module" .

# -download, which a CI step runs under retry_fetch before the step that tests: it reaches the
# read of nats-server's tree and stops there, and a failed read fails it. A stand-in go first on
# PATH writes the first three words of each go command it is asked for to a log and runs the real
# go, except in two cases: `go test`, which no -download run may reach, is refused, and the tree's
# two reads, `go list -m -json` and `go mod download`, fail when the case asks, as a proxy
# answering 504 makes them for a module no cache holds. So a run that falls through into the
# build, one that stops before the read, and one that passes over a failed read each fail a case.
realgo="$(command -v go)"
mkdir -p "$out/go-stand-in"
cat >"$out/go-stand-in/go" <<EOF
#!/usr/bin/env bash
args=("\$@")
[ "\${args[0]:-}" != -C ] || args=("\${args[@]:2}")
printf '%s\n' "\${args[*]:0:3}" >>"\$GO_STAND_IN_LOG"
if [ "\${args[0]:-}" = test ]; then
  echo "go stand-in: no -download run may reach go test" >&2
  exit 1
fi
if [ -n "\${GO_STAND_IN_FAIL_DOWNLOAD:-}" ] && { [ "\${args[*]:0:3}" = 'list -m -json' ] || [ "\${args[*]:0:2}" = 'mod download' ]; }; then
  echo "go: the module proxy answered 504 Gateway Timeout (the go stand-in)" >&2
  exit 1
fi
exec "$realgo" "\$@"
EOF
chmod +x "$out/go-stand-in/go"

# download <name> <fail the download: 1 or empty>: runs -download through the stand-in, and prints
# its exit status.
download() {
  local name=$1 code=0
  : >"$out/$name.go"
  (cd "$envoy" && PATH="$out/go-stand-in:$PATH" GO_STAND_IN_LOG="$out/$name.go" GO_STAND_IN_FAIL_DOWNLOAD=$2 \
    scripts/forced-order.sh -download ./internal/testnats/hooktest/) >"$out/$name" 2>&1 || code=$?
  echo "$code"
}

# -download stops after the read of nats-server's tree: it exits 0, asked go for that read (`go
# list -m -json`, then `go mod download` where no cache holds the tree) and for no go test, and
# says the server is in the module cache.
code="$(download download-only '')"
if [ "$code" -ne 0 ]; then
  why="exit $code, want 0; its last line: $(tail -n 1 "$out/download-only")"
elif ! grep -qx 'list -m -json' "$out/download-only.go"; then
  why="exit 0, but it asked go for no read of the tree (it asked: $(paste -sd , "$out/download-only.go"))"
elif grep -q '^test' "$out/download-only.go"; then
  why="exit 0, but it asked go for a test"
elif ! grep -qF 'forced-order.sh: -download: nats-server v' "$out/download-only"; then
  why="exit 0 without the -download line; its last line: $(tail -n 1 "$out/download-only")"
else
  why=""
fi
if [ -z "$why" ]; then
  echo "PASS download-only: $(grep -F 'forced-order.sh: -download:' "$out/download-only")"
else
  echo "FAIL download-only: $why"
  failed=$((failed + 1))
fi

# A read that fails fails -download, with the script's own line naming it: retry_fetch reads the
# exit status, so a -download that passed over the failure would leave the test step to make the
# read again, with no retry.
code="$(download download-failed 1)"
if [ "$code" -eq 0 ]; then
  why="exit 0, want a refusal; its last line: $(tail -n 1 "$out/download-failed")"
elif ! grep -q '^mod download' "$out/download-failed.go"; then
  why="exit $code before the download (it asked go: $(paste -sd , "$out/download-failed.go"))"
elif ! grep -qF 'forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v' "$out/download-failed"; then
  why="exit $code without the script's own line; its last line: $(tail -n 1 "$out/download-failed")"
elif grep -q '^test' "$out/download-failed.go"; then
  why="exit $code, but it asked go for a test"
else
  why=""
fi
if [ -z "$why" ]; then
  echo "PASS download-failed: exit $code: $(grep -F 'could not fetch' "$out/download-failed")"
else
  echo "FAIL download-failed: $why"
  failed=$((failed + 1))
fi


# The failing fixture prints a line shaped like a package's `ok` line.
# The log must show it once, alongside Go's verdict lines and without an appended summary.
fixture="$out/summary-module"
mkdir -p "$fixture/mixed" "$fixture/pass" "$out/summary-runner" "$out/local"
printf 'module example.com/summary\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.1\n' >"$fixture/go.mod"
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

echo "forced-order.test.sh: $failed failed of 11"
[ "$failed" -eq 0 ]
