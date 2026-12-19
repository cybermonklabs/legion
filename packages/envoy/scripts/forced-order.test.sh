#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.test.sh: twenty cases for refusals, events, verdicts and
# shards. Each refusal case requires a non-zero exit and its own message, with nothing printed past
# the refusal. A stand-in that fails earlier must fail each refusal case. The summary, interleaved
# and shard cases use temporary Go modules. Needs internal/testnats/hooktest/skiponly/.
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
# -spread with an empty value names no package, not every package.
refused spread-empty "forced-order.sh: -spread '' names no package" \
  '^=== RUN' -spread '' ./internal/testnats/hooktest/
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

# Bazel's sharding (a target's shard_count): every run of a shard has TEST_TOTAL_SHARDS and its own
# TEST_SHARD_INDEX. The shard fixture's packages a, b and c declare seven forced-order tests, b
# repeating a name of a; halfskip declares one test that runs and one that skips. The argv stand-in
# records each go test -json command line and runs the real go.
sharded="$out/shard-module"
mkdir -p "$sharded/a" "$sharded/b" "$sharded/c" "$sharded/halfskip" "$out/argv-bin" "$out/shard-bin"
printf 'module example.com/shard\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n' >"$sharded/go.mod"
cat >"$sharded/a/a_test.go" <<'EOF'
package a

import "testing"

func TestForcedOrderAOne(t *testing.T)   {}
func TestForcedOrderATwo(t *testing.T)   {}
func TestForcedOrderAThree(t *testing.T) {}
func TestForcedOrderShared(t *testing.T) {}
EOF
cat >"$sharded/b/b_test.go" <<'EOF'
package b

import "testing"

func TestForcedOrderShared(t *testing.T) {}
func TestForcedOrderBOne(t *testing.T)   {}
EOF
printf 'package c\n\nimport "testing"\n\nfunc TestForcedOrderCOne(t *testing.T) {}\n' >"$sharded/c/c_test.go"
cat >"$sharded/halfskip/halfskip_test.go" <<'EOF'
package halfskip

import "testing"

func TestForcedOrderARuns(t *testing.T)  {}
func TestForcedOrderBSkips(t *testing.T) { t.Skip("a fixture skip") }
EOF
listed="$(printf 'example.com/shard/%s\n' 'a TestForcedOrderAOne' 'a TestForcedOrderATwo' 'a TestForcedOrderAThree' \
  'a TestForcedOrderShared' 'b TestForcedOrderShared' 'b TestForcedOrderBOne' 'c TestForcedOrderCOne' | LC_ALL=C sort)"
cat >"$out/argv-bin/go" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-} ${2:-}" = "test -json" ]; then
  printf '%s\n' "$*" >>"$GO_ARGV_LOG"
fi
exec "$REAL_GO" "$@"
EOF
chmod +x "$out/argv-bin/go"

# shard_run <name> <command...>: runs <command> with no shard variable but those it sets itself,
# its events under $out/<name>, its go test -json command lines in $out/<name>.argv, its log in
# $out/<name>.log and its exit status in $out/<name>.status.
shard_run() {
  local name=$1 status=0
  shift
  mkdir -p "$out/$name"
  : >"$out/$name.argv"
  env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u TEST_SHARD_STATUS_FILE -u GO_TEST_TIMEOUT \
    RUNNER_TEMP="$out/$name" GOWORK=off GO_ARGV_LOG="$out/$name.argv" REAL_GO="$(type -P go)" \
    PATH="$out/argv-bin:$PATH" "$@" >"$out/$name.log" 2>&1 || status=$?
  echo "$status" >"$out/$name.status"
}

# ran <name>: each top-level forced-order test whose verdict run <name>'s events report, as
# "<package> <test>", sorted.
ran() {
  cat "$out/$1"/go-test-events/forced-order-*.jsonl 2>/dev/null |
    jq -rR 'fromjson? | objects | select(.Test != null and (.Test | test("^TestForcedOrder[^/]*$"))
      and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | "\(.Package) \(.Test)"' |
    LC_ALL=C sort
}

# events_packages <name>: each package run <name>'s events name, sorted.
events_packages() {
  cat "$out/$1"/go-test-events/forced-order-*.jsonl 2>/dev/null |
    jq -rR 'fromjson? | objects | .Package // empty' | LC_ALL=C sort -u
}

shard_run shard-none "$here/forced-order.sh" -C "$sharded" ./a ./b ./c
shard_run shard-total0 env TEST_TOTAL_SHARDS=0 "$here/forced-order.sh" -C "$sharded" ./a ./b ./c
shard_run shard-total1 env TEST_TOTAL_SHARDS=1 TEST_SHARD_INDEX=0 "$here/forced-order.sh" -C "$sharded" ./a ./b ./c
shard_run shard-total1-spread env TEST_TOTAL_SHARDS=1 TEST_SHARD_INDEX=0 \
  "$here/forced-order.sh" -C "$sharded" -spread ./a ./a ./b ./c
for index in 0 1; do
  shard_run "shard-$index" env TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX="$index" \
    TEST_SHARD_STATUS_FILE="$out/shard-$index.shard" "$here/forced-order.sh" -C "$sharded" -spread ./a ./a ./b ./c
done

# With no shard variable, Bazel's TEST_TOTAL_SHARDS=0 of an unsharded target, or one shard, with or
# without -spread, the run is today's: one go test of every package named, with -run
# ^TestForcedOrder, running every test.
want_argv='test -json -modfile=<copy> -tags odatrace -race -count=1 -v -timeout 10m -run ^TestForcedOrder ./a ./b ./c'
why=
for name in shard-none shard-total0 shard-total1 shard-total1-spread; do
  argv="$(sed 's/-modfile=[^ ]*/-modfile=<copy>/' "$out/$name.argv")"
  if [ "$(cat "$out/$name.status")" != 0 ]; then
    why+=" $name exited $(cat "$out/$name.status");"
  elif [ "$argv" != "$want_argv" ]; then
    why+=" $name ran go $argv;"
  elif [ "$(ran "$name")" != "$listed" ]; then
    why+=" $name ran $(ran "$name" | paste -sd ',');"
  elif grep -q '^forced-order.sh: shard' "$out/$name.log"; then
    why+=" $name printed a shard line;"
  fi
done
if [ -z "$why" ]; then
  echo "PASS shard-one-or-none: one shard, or none, runs go test as before, every test once"
else
  echo "FAIL shard-one-or-none:$why"
  cat "$out/shard-total1-spread.log"
  failed=$((failed + 1))
fi

# Two shards, a's tests dealt over them and b and c whole: each runs, and tells Bazel it read its
# shard; no listed test runs on both, the two run the whole list between them, each runs a package
# only where it holds a test of it, and b and c run on one shard each.
first="$(ran shard-0)" second="$(ran shard-1)"
why=
for index in 0 1; do
  [ "$(cat "$out/shard-$index.status")" = 0 ] || why+=" shard $index exited $(cat "$out/shard-$index.status");"
  [ -f "$out/shard-$index.shard" ] || why+=" shard $index did not touch TEST_SHARD_STATUS_FILE;"
  grep -q ' TestForcedOrderA' <<<"$(ran "shard-$index")" || why+=" shard $index ran no test of a;"
  [ "$(events_packages "shard-$index")" = "$(ran "shard-$index" | cut -d' ' -f1 | LC_ALL=C sort -u)" ] ||
    why+=" shard $index ran a package it holds no test of: $(events_packages "shard-$index" | paste -sd ',');"
done
both="$(LC_ALL=C comm -12 <(printf '%s\n' "$first") <(printf '%s\n' "$second"))"
[ -z "$both" ] || why+=" both shards ran $(paste -sd ',' <<<"$both");"
[ "$(printf '%s\n%s\n' "$first" "$second" | LC_ALL=C sort)" = "$listed" ] ||
  why+=" the shards ran $(printf '%s\n%s\n' "$first" "$second" | LC_ALL=C sort | paste -sd ','), not the list;"
for package in b c; do
  holders="$(cat <(cut -d' ' -f1 <<<"$first" | sort -u) <(cut -d' ' -f1 <<<"$second" | sort -u) |
    grep -cxF "example.com/shard/$package")"
  [ "$holders" = 1 ] || why+=" $package ran on $holders shards;"
done
if [ -z "$why" ]; then
  echo "PASS shard-partition: each listed test runs on exactly one of two shards, and a whole package on one"
else
  echo "FAIL shard-partition:$why"
  cat "$out/shard-0.log" "$out/shard-1.log"
  failed=$((failed + 1))
fi

# A shard whose own tests of a package all skip fails that package, as a whole run does.
for index in 0 1; do
  shard_run "halfskip-$index" env TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX="$index" \
    "$here/forced-order.sh" -C "$sharded" -spread ./halfskip ./halfskip
done
refusing=() passing=()
for index in 0 1; do
  log="$out/halfskip-$index.log"
  if [ "$(cat "$out/halfskip-$index.status")" = 1 ] &&
    grep -qxF $'FAIL\texample.com/shard/halfskip\t(forced-order.sh: every TestForcedOrder test of the package skipped, so none ran)' "$log" &&
    grep -qxF 'forced-order.sh: no TestForcedOrder test ran in: example.com/shard/halfskip' "$log"; then
    refusing+=("$index")
  elif [ "$(cat "$out/halfskip-$index.status")" = 0 ]; then
    passing+=("$index")
  fi
done
if [ "${#refusing[@]}" -eq 1 ] && [ "${#passing[@]}" -eq 1 ]; then
  echo "PASS shard-skip-only: the shard whose test skips fails, and the shard whose test runs passes"
else
  echo "FAIL shard-skip-only: shards that refused: ${refusing[*]:-none}; shards that passed: ${passing[*]:-none}"
  cat "$out/halfskip-0.log" "$out/halfskip-1.log"
  failed=$((failed + 1))
fi

# With c dealt before b, b's TestForcedOrderShared lands on another shard than a's, and the -run of
# the shard that runs b and part of a would run a's too: both shards refuse before go test runs.
why=
for index in 0 1; do
  shard_run "collision-$index" env TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX="$index" \
    "$here/forced-order.sh" -C "$sharded" -spread ./a ./a ./c ./b
  [ "$(cat "$out/collision-$index.status")" = 1 ] || why+=" shard $index exited $(cat "$out/collision-$index.status");"
  grep -qF "forced-order.sh: the shards' go test runs would not run each listed forced-order test once: example.com/shard/a TestForcedOrderShared would run on 2 shards" \
    "$out/collision-$index.log" || why+=" shard $index did not name the test;"
  [ ! -s "$out/collision-$index.argv" ] || why+=" shard $index ran go test;"
done
if [ -z "$why" ]; then
  echo "PASS shard-collision: a test name two shards' runs would both match is refused before go test runs"
else
  echo "FAIL shard-collision:$why"
  cat "$out/collision-0.log"
  failed=$((failed + 1))
fi

# The shard stand-in lists four forced-order tests of example.com/shard/a without compiling them,
# and reports a pass for each test its -run pattern names but the last (FAKE_RUN=less), or for every
# listed test, whatever the pattern (FAKE_RUN=all, or unset).
cat >"$out/shard-bin/go" <<'EOF'
#!/usr/bin/env bash
names=(TestForcedOrderAOne TestForcedOrderATwo TestForcedOrderAThree TestForcedOrderAFour)
if [ "$1" = test ]; then
  for arg in "${@:2}"; do
    [ "$arg" = -list ] || continue
    printf '%s\n' "${names[@]}"
    printf 'ok  \texample.com/shard/a\t0.001s\n'
    exit 0
  done
fi
if [ "$1 ${2:-}" != "test -json" ]; then
  exec "$REAL_GO" "$@"
fi
printf '%s\n' "$*" >>"$GO_ARGV_LOG"
pattern=
while [ "$#" -gt 0 ]; do
  [ "$1" != -run ] || pattern=$2
  shift
done
ran=("${names[@]}")
if [ "${FAKE_RUN:-}" = less ]; then
  pattern=${pattern#^(}
  IFS='|' read -r -a ran <<<"${pattern%)\$}"
  unset 'ran[-1]'
fi
for name in "${ran[@]}"; do
  printf '{"Action":"pass","Package":"example.com/shard/a","Test":"%s","Elapsed":0}\n' "$name"
done
printf '{"Action":"output","Package":"example.com/shard/a","Output":"ok  \\texample.com/shard/a\\t0.001s\\n"}\n'
printf '{"Action":"pass","Package":"example.com/shard/a","Elapsed":0.001}\n'
EOF
chmod +x "$out/shard-bin/go"

# A shard index Bazel never gives is refused before anything is built. REAL_GO is read before PATH
# names the stand-in, which would otherwise run itself.
REAL_GO="$(type -P go)" PATH="$out/shard-bin:$PATH" GO_ARGV_LOG=/dev/null GOWORK=off TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX=2 \
  refused shard-index "forced-order.sh: TEST_SHARD_INDEX '2' names no shard of 2" \
  '^forced-order.sh: nats-server v[0-9]' -C "$sharded" ./a
# A -spread package the run does not list is refused before any test runs.
REAL_GO="$(type -P go)" PATH="$out/shard-bin:$PATH" GO_ARGV_LOG=/dev/null GOWORK=off \
  refused spread-unlisted 'forced-order.sh: -spread ./b names no package the run lists' \
  '^forced-order.sh: shard|"Action"' -C "$sharded" -spread ./b ./a

# A test the shard holds that go test did not run, or a test another shard holds that it ran, fails
# the shard, naming the test: the first would run on no shard, the second on two.
shard_run shard-held-not-run env FAKE_RUN=less TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX=0 \
  PATH="$out/shard-bin:$PATH" "$here/forced-order.sh" -C "$sharded" -spread ./a ./a
if [ "$(cat "$out/shard-held-not-run.status")" = 1 ] &&
  grep -qE '^forced-order.sh: shard 1 of 2 did not run forced-order tests it holds: example\.com/shard/a TestForcedOrder' "$out/shard-held-not-run.log"; then
  echo "PASS shard-held-not-run: a test the shard holds and did not run fails the shard"
else
  echo "FAIL shard-held-not-run: exit $(cat "$out/shard-held-not-run.status")"
  cat "$out/shard-held-not-run.log"
  failed=$((failed + 1))
fi
shard_run shard-ran-elsewhere env FAKE_RUN=all TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX=0 \
  PATH="$out/shard-bin:$PATH" "$here/forced-order.sh" -C "$sharded" -spread ./a ./a
if [ "$(cat "$out/shard-ran-elsewhere.status")" = 1 ] &&
  grep -qE '^forced-order.sh: shard 1 of 2 ran forced-order tests another shard holds: example\.com/shard/a TestForcedOrder' "$out/shard-ran-elsewhere.log"; then
  echo "PASS shard-ran-elsewhere: a test another shard holds that this shard ran fails the shard"
else
  echo "FAIL shard-ran-elsewhere: exit $(cat "$out/shard-ran-elsewhere.status")"
  cat "$out/shard-ran-elsewhere.log"
  failed=$((failed + 1))
fi

# More shards than there is work to deal leaves a shard with nothing to run: it is refused, not
# passed.
shard_run shard-empty env TEST_TOTAL_SHARDS=5 TEST_SHARD_INDEX=4 \
  PATH="$out/shard-bin:$PATH" "$here/forced-order.sh" -C "$sharded" -spread ./a ./a
if [ "$(cat "$out/shard-empty.status")" = 1 ] &&
  grep -qF 'forced-order.sh: shard 5 of 5 holds no forced-order test: the run has fewer whole packages and tests of -spread packages to deal than shards' "$out/shard-empty.log" &&
  [ ! -s "$out/shard-empty.argv" ]; then
  echo "PASS shard-empty: a shard that holds no test is refused before go test runs"
else
  echo "FAIL shard-empty: exit $(cat "$out/shard-empty.status")"
  cat "$out/shard-empty.log"
  failed=$((failed + 1))
fi

echo "forced-order.test.sh: $failed failed of 20"
[ "$failed" -eq 0 ]
