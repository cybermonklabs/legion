#!/usr/bin/env bash
# Run the prebuilt hooked race tests from each package's own directory, as go test does.
set -euo pipefail

root=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
module=$1
import_prefix=$2
binaries=$root/$3
test2json=$root/$4
shift 4
[ "$#" -gt 0 ] || { echo "forced-order-run.sh: no packages to run" >&2; exit 2; }
events_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
mkdir -p "$events_dir"

run_package() {
  local path=${1#./} binary events status=0
  binary=$binaries/${path##*/}.test
  events=$(mktemp "$events_dir/forced-order-${path##*/}.XXXXXX.jsonl")
  local test=TestForcedOrderAPublishIsAnsweredBeforeItsConsumersCountIt
  if [ "$module" = packages/daemon ]; then test=TestForcedOrderACreateNobodyAnsweredIsRetiredAndNeverSelected; fi
  if [ "$module" = packages/envoy ] && [ "$path" != internal/testnats/hooktest ]; then test='TestForcedOrder.*'; fi
  (
    cd "$root/$module/$path"
    "$test2json" -t -p "$import_prefix/$path" "$binary" \
      -test.paniconexit0 -test.v=test2json -test.count=1 -test.timeout "${GO_TEST_TIMEOUT:-10m}" -test.run "^$test$"
  ) >"$events" || status=$?
  jq -j '.Output // empty' "$events"
  if (( status != 0 )); then
    echo "FAIL $import_prefix/$path (test process exited $status)" >&2
    return "$status"
  fi
  if ! jq -es 'any(.[]; .Action == "pass" and (.Test // "" | test("^TestForcedOrder[^/]*$")))' "$events" >/dev/null; then
    echo "FAIL $import_prefix/$path (no TestForcedOrder test ran)" >&2
    return 1
  fi
  echo "ok $import_prefix/$path"
}

# Each package has its own process-wide hook. Run them beside one another, but keep each log intact.
pids=()
logs=()
for package; do
  log="$TEST_TMPDIR/${package##*/}.log"
  run_package "$package" >"$log" 2>&1 &
  pids+=("$!")
  logs+=("$log")
done
failed=0
for index in "${!pids[@]}"; do
  wait "${pids[$index]}" || failed=1
  cat -- "${logs[$index]}"
done
exit "$failed"
