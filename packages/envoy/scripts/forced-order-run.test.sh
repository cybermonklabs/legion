#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=${FORCED_ORDER_RUNNER:-$script_dir/forced-order-run.sh}
deadline=$script_dir/../../../bazel/sh/deadline.sh
fixture=$TEST_SRCDIR/$1
test2json=$TEST_SRCDIR/$2
fixture_option=${3:?the fixture option is required}
work=$(mktemp -d "${TEST_TMPDIR:?}/forced-order-run.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/runfiles/_main/fixture/package" "$work/runfiles/_main/binaries" "$work/runfiles/_main/packages/envoy/scripts"
cat >"$work/runfiles/_main/binaries/package.test" <<SH
#!/usr/bin/env bash
exec $(printf '%q ' "$fixture" "$fixture_option")"\$@"
SH
chmod +x "$work/runfiles/_main/binaries/package.test"
ln -s "$test2json" "$work/runfiles/_main/test2json"
ln -s "$script_dir/go-test-report.sh" "$work/runfiles/_main/packages/envoy/scripts/go-test-report.sh"

run() {
  local name=$1 stage=$2 timeout=$3 matrix=$4
  local out=$work/$name
  mkdir -p "$out/events" "$out/tmp"
  (
    unset LEGION_DEADLINE_END TEST_SHARD_STATUS_FILE XML_OUTPUT_FILE GO_TEST_RUN_FROM_BAZEL
    export TEST_SRCDIR=$work/runfiles TEST_UNDECLARED_OUTPUTS_DIR=$out/events TEST_TMPDIR=$out/tmp
    export TEST_TOTAL_SHARDS=1 TEST_SHARD_INDEX=0
    export GO_TEST_WRAP=0
    export FORCED_ORDER_FIXTURE_STAGE=$stage GO_TEST_TIMEOUT=$timeout
    bash "$deadline" 9 bash "$runner" fixture example/fixture binaries test2json "$matrix" ./package
  ) >"$out/log" 2>&1 &
  pid=$!
}

require_output() {
  local log=$1 text=$2
  if ! grep -Fq -- "$text" "$log"; then
    printf 'missing diagnostic %s in %s\n' "$text" "$log" >&2
    cat -- "$log" >&2
    exit 1
  fi
}

expect_status() {
  local want=$1 name=$2 status=0
  wait "$pid" || status=$?
  if [[ $status != "$want" ]]; then
    printf '%s: exited %s, want %s\n' "$name" "$status" "$want" >&2
    cat -- "$work/$name/log" >&2
    exit 1
  fi
}

for stage in setup test teardown list; do
  run "$stage" "$stage" 10m -
  status=0
  wait "$pid" || status=$?
  if (( status == 0 )); then
    printf '%s: a hanging process passed\n' "$stage" >&2
    exit 1
  fi
  if [[ $stage == test ]]; then
    [[ $status == 1 ]] || { cat -- "$work/$stage/log" >&2; exit 1; }
    require_output "$work/$stage/log" 'panic: test timed out after'
  else
    require_output "$work/$stage/log" "fixture: blocked TestMain $stage"
    require_output "$work/$stage/log" 'testwait: the test binary still runs'
    require_output "$work/$stage/log" 'Every goroutine'
  fi
  require_output "$work/$stage/log" 'goroutine '
  if [[ $stage != list ]]; then
    require_output "$work/$stage/log" 'fixture: passing sibling'
    jq -es 'any(.[]; .Test == "TestForcedOrderBPasses" and .Action == "pass")' \
      "$work/$stage/events/"*/*.jsonl >/dev/null
    if [[ $stage == test ]]; then
      jq -es 'any(.[]; (.Output // "" | contains("panic: test timed out after")))' \
        "$work/$stage/events/"*/*.jsonl >/dev/null
    else
      jq -es 'any(.[]; (.Output // "" | contains("testwait: the test binary still runs")))' \
        "$work/$stage/events/"*/*.jsonl >/dev/null
    fi
  fi
  printf 'PASS: %s diagnostics survived a hanging process\n' "$stage"
done

run shorter test 50ms -
expect_status 1 shorter
require_output "$work/shorter/log" 'panic: test timed out after 50ms'
require_output "$work/shorter/log" 'fixture: passing sibling'

for name in zero default; do
  timeout=
  [[ $name != zero ]] || timeout=0
  run "$name" test "$timeout" -
  expect_status 1 "$name"
  require_output "$work/$name/log" 'panic: test timed out after'
done

run passing pass '' -
expect_status 0 passing
require_output "$work/passing/log" 'fixture: passing sibling'

run failed failed 1s -
expect_status 1 failed
require_output "$work/failed/log" 'fixture: selected case failed'
require_output "$work/failed/log" 'fixture: passing sibling'

run skipped skipped 1s -
expect_status 1 skipped
require_output "$work/skipped/log" 'TestForcedOrderAHangs did not pass'

FORCED_ORDER_MAY_SKIP=TestForcedOrderAHangs run allowed-skip skipped 1s -
expect_status 0 allowed-skip

run missing-matrix pass 1s TestForcedOrderMissing
expect_status 1 missing-matrix
require_output "$work/missing-matrix/log" 'did not schedule its cases'
printf 'PASS: shorter, zero and default alarms, failures, skips and required matrix selection\n'
