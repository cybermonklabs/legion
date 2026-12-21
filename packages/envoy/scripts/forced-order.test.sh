#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.test.sh: twenty-six cases for refusals, events, verdicts,
# the race detector's build, the timeout under a deadline and the run of built test binaries.
# Each refusal case requires a non-zero exit and its own message, with nothing printed past the
# refusal. A stand-in that fails earlier must fail each refusal case. The summary and
# interleaved cases use a temporary Go module. Needs internal/testnats/hooktest/skiponly/.
set -u
# A case that sets no deadline runs with none, under the deadline of the target that runs this
# script too.
unset LEGION_DEADLINE_END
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
# Under a deadline, a timeout that is not whole hours, minutes and seconds cannot be compared with
# what the deadline leaves, and is refused before the build.
LEGION_DEADLINE_END=$(($(date +%s) + 600)) refused timeout-not-whole \
  "forced-order.sh: -timeout 1.5m is not whole hours, minutes and seconds" \
  '^=== RUN|^forced-order.sh: nats-server v[0-9]' -timeout 1.5m ./internal/testnats/hooktest/
# -C with an empty value names no module, not the caller's directory.
refused c-empty "forced-order.sh: -C '' names no module directory" \
  '^=== RUN' -C '' ./internal/testnats/hooktest/
# -tests is a test-name prefix, not a pattern: one that would select more than its prefix's tests
# is refused before the build.
refused tests-not-a-prefix "forced-order.sh: -tests 'Test.*' is no test-name prefix" \
  '^=== RUN|^forced-order.sh: nats-server v[0-9]' -tests 'Test.*' ./internal/testnats/hooktest/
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

# -tests selects its prefix's tests in place of TestForcedOrder's: the package's failing
# TestForcedOrder test does not run, and a package with no test of the prefix is refused.
mkdir -p "$fixture/prefix"
cat >"$fixture/prefix/prefix_test.go" <<'EOF'
package prefix

import "testing"

func TestForcedOrderNotPicked(t *testing.T) { t.Fatal("a TestForcedOrder test ran under -tests") }
func TestPickedRuns(t *testing.T) {}
EOF
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -tests TestPicked ./prefix \
  >"$out/tests-prefix.log" 2>&1 || status=$?
refusal=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -tests TestPicked ./pass \
  >"$out/tests-prefix-none.log" 2>&1 || refusal=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestPickedRuns ' "$out/tests-prefix.log" &&
  ! grep -q 'TestForcedOrderNotPicked' "$out/tests-prefix.log" &&
  [ "$refusal" -ne 0 ] &&
  grep -qxF 'forced-order.sh: no TestPicked test in: example.com/summary/pass' "$out/tests-prefix-none.log"; then
  echo "PASS tests-prefix: -tests runs its prefix's tests alone, and refuses a package with none"
else
  echo "FAIL tests-prefix: exit $status, then $refusal"
  cat "$out/tests-prefix.log" "$out/tests-prefix-none.log"
  failed=$((failed + 1))
fi

# The tests see the nats-server version the build links in ENVOY_FORCED_ORDER_NATS_VERSION, the
# release the module requires where nothing replaces it, since the test binary names the hooked
# copy's directory in its place.
mkdir -p "$fixture/linked"
cat >"$fixture/linked/linked_test.go" <<'EOF'
package linked

import (
	"os"
	"testing"
)

func TestForcedOrderSeesTheLinkedVersion(t *testing.T) {
	if got := os.Getenv("ENVOY_FORCED_ORDER_NATS_VERSION"); got != "v2.15.4" {
		t.Fatalf("ENVOY_FORCED_ORDER_NATS_VERSION is %q, want v2.15.4", got)
	}
}
EOF
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" ./linked >"$out/linked.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderSeesTheLinkedVersion ' "$out/linked.log"; then
  echo "PASS linked: the tests see the version the build links"
else
  echo "FAIL linked: exit $status"
  cat "$out/linked.log"
  failed=$((failed + 1))
fi

# Under a deadline, each test binary's timeout is what the deadline leaves at that binary's own
# start less 60 s. The fixture test fails where its deadline comes more than 10 s later, room for
# the second the launcher's clock drops and the binary's start on a loaded runner.
budget_test() {
  cat <<EOF
package $1

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestForcedOrderEndsWithinItsBudget(t *testing.T) {
	end, err := strconv.ParseInt(os.Getenv("LEGION_DEADLINE_END"), 10, 64)
	if err != nil {
		t.Fatalf("LEGION_DEADLINE_END: %v", err)
	}
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the test has no deadline")
	}
	if late := deadline.Sub(time.Unix(end-60, 0)); late > 10*time.Second {
		t.Fatalf("the test's timeout ends %s after the deadline less 60 s", late.Round(time.Second))
	}
	if marker := os.Getenv("FORCED_ORDER_FIRST_ENDED"); marker != "" {
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("this package started before the first one ended: %v", err)
		}
	}
}
EOF
}
mkdir -p "$fixture/budget" "$fixture/budgetfirst" "$fixture/budgetsecond"
budget_test budget >"$fixture/budget/budget_test.go"
budget_test budgetsecond >"$fixture/budgetsecond/budget_test.go"
cat >"$fixture/budgetfirst/first_test.go" <<'EOF'
package budgetfirst

import (
	"os"
	"testing"
	"time"
)

func TestForcedOrderTakesItsTime(t *testing.T) {
	time.Sleep(20 * time.Second)
	if err := os.WriteFile(os.Getenv("FORCED_ORDER_FIRST_ENDED"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}
EOF
status=0
LEGION_DEADLINE_END=$(($(date +%s) + 240)) GOWORK=off "$here/forced-order.sh" -C "$fixture" -timeout 10m ./budget \
  >"$out/deadline.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderEndsWithinItsBudget ' "$out/deadline.log" &&
  grep -qE "^forced-order.sh: budget.test's timeout is [0-9]+s, what the deadline leaves at its start" "$out/deadline.log"; then
  echo "PASS deadline: the test binary's timeout ends before the deadline"
else
  echo "FAIL deadline: exit $status"
  cat "$out/deadline.log"
  failed=$((failed + 1))
fi

# With one package at a time, the second starts once the first has slept 20 s, which the second
# checks by the file the first writes as it ends: a cap taken once, at the list step or before the
# build, gives it a timeout that ends past the deadline less 60 s.
status=0
LEGION_DEADLINE_END=$(($(date +%s) + 300)) FORCED_ORDER_FIRST_ENDED="$out/budget-first-ended" GOFLAGS=-p=1 GOWORK=off \
  "$here/forced-order.sh" -C "$fixture" -timeout 10m ./budgetfirst ./budgetsecond >"$out/deadline-two-packages.log" 2>&1 ||
  status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderTakesItsTime ' "$out/deadline-two-packages.log" &&
  grep -q '^--- PASS: TestForcedOrderEndsWithinItsBudget ' "$out/deadline-two-packages.log"; then
  echo "PASS deadline-two-packages: a package that starts later gets what the deadline leaves at its start"
else
  echo "FAIL deadline-two-packages: exit $status"
  cat "$out/deadline-two-packages.log"
  failed=$((failed + 1))
fi

# A timeout of 0, which go reads as none, takes what the deadline leaves, as a flag and from
# GO_TEST_TIMEOUT.
status=0
LEGION_DEADLINE_END=$(($(date +%s) + 240)) GOWORK=off "$here/forced-order.sh" -C "$fixture" -timeout 0s ./budget \
  >"$out/timeout-zero.log" 2>&1 || status=$?
LEGION_DEADLINE_END=$(($(date +%s) + 240)) GO_TEST_TIMEOUT=0s GOWORK=off "$here/forced-order.sh" -C "$fixture" ./budget \
  >>"$out/timeout-zero.log" 2>&1 || status=$((status + $?))
if [ "$status" -eq 0 ] && [ "$(grep -c '^--- PASS: TestForcedOrderEndsWithinItsBudget ' "$out/timeout-zero.log")" -eq 2 ]; then
  echo "PASS timeout-zero: a timeout of 0 under a deadline takes what the deadline leaves"
else
  echo "FAIL timeout-zero: exit $status"
  cat "$out/timeout-zero.log"
  failed=$((failed + 1))
fi

# -binaries runs the test binaries a -build-only run built, with the checks a build's run makes: a
# package whose tests all skip is refused, -tests selects its prefix's tests and refuses a package
# with none, Go's verdict lines are written, the tests see the version the build linked, and each
# binary's timeout is held within the deadline at its own start. Each binary's output reaches the
# log while the binary runs: the streams fixture waits, as it runs, for its own line in the log. A
# binary that ends with no verdict of its package, as the hang fixture does on its timeout, gets
# its package's FAIL line.
mkdir -p "$fixture/streams" "$fixture/hang"
cat >"$fixture/streams/streams_test.go" <<'EOF'
package streams

import (
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestForcedOrderStreams(t *testing.T) {
	line := "forced-order.sh printed this line while its test ran"
	fmt.Println(line)
	log := os.Getenv("FORCED_ORDER_STREAM_LOG")
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		got, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(got, []byte(line+"\n")) {
			return
		}
	}
	t.Fatalf("%s did not show this test's line in a minute", log)
}
EOF
cat >"$fixture/hang/hang_test.go" <<'EOF'
package hang

import (
	"testing"
	"time"
)

func TestForcedOrderHangs(t *testing.T) {
	time.Sleep(time.Hour)
}
EOF
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -norace -build-only "$out/binaries" \
  ./mixed ./pass ./prefix ./linked ./budget ./streams ./hang \
  >"$out/build-only.log" 2>&1 || status=$?
(cd "$envoy" && "$here/forced-order.sh" -norace -build-only "$out/skip-only-binaries" ./internal/testnats/hooktest/skiponly/) \
  >>"$out/build-only.log" 2>&1 || status=$?
if [ "$status" -ne 0 ]; then
  echo "FAIL build-only: exit $status"
  cat "$out/build-only.log"
  failed=$((failed + 1))
fi
if why="$(judge scripts/forced-order.sh "$out/given-skip-only" \
  'forced-order.sh: no TestForcedOrder test ran in: github.com/sjawhar/envoy/internal/testnats/hooktest/skiponly' \
  '^ok[[:space:]]' -binaries "$out/skip-only-binaries" ./internal/testnats/hooktest/skiponly/)"; then
  echo "PASS given-skip-only: $why"
else
  echo "FAIL given-skip-only: $why"
  failed=$((failed + 1))
fi
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -binaries "$out/binaries" -tests TestPicked ./prefix \
  >"$out/given-tests-prefix.log" 2>&1 || status=$?
refusal=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -binaries "$out/binaries" -tests TestPicked ./pass \
  >"$out/given-tests-prefix-none.log" 2>&1 || refusal=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestPickedRuns ' "$out/given-tests-prefix.log" &&
  ! grep -q 'TestForcedOrderNotPicked' "$out/given-tests-prefix.log" &&
  [ "$refusal" -ne 0 ] &&
  grep -qxF 'forced-order.sh: no TestPicked test in: example.com/summary/pass' "$out/given-tests-prefix-none.log"; then
  echo "PASS given-tests-prefix: -tests runs its prefix's tests alone, and refuses a package with none"
else
  echo "FAIL given-tests-prefix: exit $status, then $refusal"
  cat "$out/given-tests-prefix.log" "$out/given-tests-prefix-none.log"
  failed=$((failed + 1))
fi
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -binaries "$out/binaries" ./mixed >"$out/given-summary.log" 2>&1 || status=$?
if [ "$status" -eq 1 ] &&
  [ "$(grep -cxF $'ok\tfixture-output' "$out/given-summary.log")" -eq 1 ] &&
  grep -q '^--- PASS: TestForcedOrderPasses ' "$out/given-summary.log" &&
  grep -q '^--- FAIL: TestForcedOrderFails ' "$out/given-summary.log" &&
  grep -q '^--- SKIP: TestForcedOrderSkips ' "$out/given-summary.log" &&
  grep -q '^FAIL[[:space:]]\+example.com/summary/mixed' "$out/given-summary.log"; then
  echo "PASS given-summary: Go's verbose verdict, its package's FAIL line among them"
else
  echo "FAIL given-summary: exit $status"
  cat "$out/given-summary.log"
  failed=$((failed + 1))
fi
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -binaries "$out/binaries" ./linked >"$out/given-linked.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderSeesTheLinkedVersion ' "$out/given-linked.log" &&
  grep -q '^ok[[:space:]]\+example.com/summary/linked' "$out/given-linked.log"; then
  echo "PASS given-linked: the tests see the version the build linked, from the binaries' nats-version"
else
  echo "FAIL given-linked: exit $status"
  cat "$out/given-linked.log"
  failed=$((failed + 1))
fi
status=0
LEGION_DEADLINE_END=$(($(date +%s) + 240)) GOWORK=off "$here/forced-order.sh" -C "$fixture" -binaries "$out/binaries" \
  -timeout 10m ./budget >"$out/given-deadline.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderEndsWithinItsBudget ' "$out/given-deadline.log" &&
  grep -qE "^forced-order.sh: budget.test's timeout is [0-9]+s, what the deadline leaves at its start" "$out/given-deadline.log"; then
  echo "PASS given-deadline: a given binary's timeout ends before the deadline"
else
  echo "FAIL given-deadline: exit $status"
  cat "$out/given-deadline.log"
  failed=$((failed + 1))
fi
status=0
# shellcheck disable=SC2094 # the fixture reads the log this run writes
FORCED_ORDER_STREAM_LOG="$out/given-streams.log" GOWORK=off "$here/forced-order.sh" -C "$fixture" \
  -binaries "$out/binaries" ./streams >"$out/given-streams.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderStreams ' "$out/given-streams.log"; then
  echo "PASS given-streams: a binary's output reaches the log while it runs"
else
  echo "FAIL given-streams: exit $status"
  cat "$out/given-streams.log"
  failed=$((failed + 1))
fi
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -binaries "$out/binaries" -timeout 3s ./hang \
  >"$out/given-no-verdict.log" 2>&1 || status=$?
if [ "$status" -ne 0 ] && grep -q '^panic: test timed out after 3s' "$out/given-no-verdict.log" &&
  grep -qE $'^FAIL\texample.com/summary/hang\t\\(forced-order.sh: the test binary exited [0-9]+ with no verdict of its package\\)$' \
    "$out/given-no-verdict.log"; then
  echo "PASS given-no-verdict: a binary that ends with no verdict of its package gets its package's FAIL line"
else
  echo "FAIL given-no-verdict: exit $status"
  cat "$out/given-no-verdict.log"
  failed=$((failed + 1))
fi

# -norace builds the tests without the race detector, and a run without it builds them with it.
mkdir -p "$fixture/race"
cat >"$fixture/race/race_on.go" <<'EOF'
//go:build race

package race

const detector = true
EOF
cat >"$fixture/race/race_off.go" <<'EOF'
//go:build !race

package race

const detector = false
EOF
cat >"$fixture/race/race_test.go" <<'EOF'
package race

import "testing"

func TestRaceDetectorOff(t *testing.T) {
	if detector {
		t.Fatal("built with the race detector")
	}
}
EOF
status=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -tests TestRaceDetectorOff -norace ./race \
  >"$out/norace.log" 2>&1 || status=$?
raced=0
GOWORK=off "$here/forced-order.sh" -C "$fixture" -tests TestRaceDetectorOff ./race \
  >"$out/race.log" 2>&1 || raced=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestRaceDetectorOff ' "$out/norace.log" &&
  [ "$raced" -ne 0 ] && grep -q '^--- FAIL: TestRaceDetectorOff ' "$out/race.log"; then
  echo "PASS norace: -norace builds without the race detector, and a run without it builds with it"
else
  echo "FAIL norace: exit $status, then $raced"
  cat "$out/norace.log" "$out/race.log"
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

echo "forced-order.test.sh: $failed failed of 26"
[ "$failed" -eq 0 ]
