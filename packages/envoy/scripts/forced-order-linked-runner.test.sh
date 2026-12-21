#!/usr/bin/env bash
# A passing package cannot hide another package's failure, and the runner obeys the Go process limit.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
test2json=${1:?expected the SDK test2json executable}
test2json=$(realpath "$test2json")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/module/pass" "$work/module/skip" "$work/module/empty" "$work/module/fail" "$work/no-go"
cat >"$work/bin/pass.test" <<'EOF'
#!/usr/bin/env bash
printf '\026=== RUN   TestForcedOrderRuns\n\026--- PASS: TestForcedOrderRuns (0.00s)\n\026PASS\n'
EOF
cat >"$work/bin/skip.test" <<'EOF'
#!/usr/bin/env bash
printf '\026=== RUN   TestForcedOrderSkips\n\026--- SKIP: TestForcedOrderSkips (0.00s)\n\026PASS\n'
EOF
cat >"$work/bin/empty.test" <<'EOF'
#!/usr/bin/env bash
printf '\026testing: warning: no tests to run\n\026PASS\n'
EOF
cat >"$work/bin/fail.test" <<'EOF'
#!/usr/bin/env bash
printf '\026=== RUN   TestForcedOrderFails\n\026--- FAIL: TestForcedOrderFails (0.00s)\n\026FAIL\n'
exit 1
EOF
cat >"$work/no-go/go" <<'EOF'
#!/usr/bin/env bash
touch "$GO_CALLED"
exit 99
EOF
chmod +x "$work/bin/"*.test "$work/no-go/go"
export PATH="$work/no-go:$PATH" GO_CALLED="$work/go-called"
export TEST_UNDECLARED_OUTPUTS_DIR="$work/events" RUNNER_TEMP="$work"

run() {
  bash "$here/forced-order-linked.sh" "$test2json" "$work/bin" -C "$work/module" "$@"
}

refused() {
  local pkg=$1 message=$2
  if run ./pass/ "./$pkg/" >"$work/$pkg.log" 2>&1; then
    echo "forced-order-linked-runner.test.sh: $pkg passed unexpectedly" >&2
    return 1
  fi
  grep -F -- "$message" "$work/$pkg.log" || { cat "$work/$pkg.log" >&2; return 1; }
  grep -F -- '--- PASS: TestForcedOrderRuns' "$work/$pkg.log"
}

refused skip 'no TestForcedOrder test ran in: github.com/sjawhar/envoy/skip'
refused empty 'no TestForcedOrder test ran in: github.com/sjawhar/envoy/empty'
refused fail '--- FAIL: TestForcedOrderFails'
rm "$work/bin/fail.test"
refused fail 'missing test binary'
run ./pass/
[[ ! -e $GO_CALLED ]]
events=("$work/events"/forced-order-pass-*.jsonl)
[[ ${#events[@]} -eq 5 && -s ${events[0]} && ! -e $work/go-test-events ]]

mkdir "$work/module/slot-first" "$work/module/slot-second"
mkfifo "$work/hold-slot"
export SLOT_DIR="$work/slot" SLOT_FIFO="$work/hold-slot"
cat >"$work/bin/slot-first.test" <<'EOF'
#!/usr/bin/env bash
if ! mkdir "$SLOT_DIR" 2>/dev/null; then
  echo 'package started while the slot was held' >&2
  exit 1
fi
trap 'rmdir "$SLOT_DIR"' EXIT
read -r -t 1 _ <>"$SLOT_FIFO" || true
printf '\026=== RUN   TestForcedOrderSlot\n\026--- PASS: TestForcedOrderSlot (0.00s)\n\026PASS\n'
EOF
cp "$work/bin/slot-first.test" "$work/bin/slot-second.test"
chmod +x "$work/bin/"slot-*.test
if GOMAXPROCS=2 run ./slot-first/ ./slot-second/ >"$work/parallel.log" 2>&1; then
  echo 'concurrency control did not see two packages overlap' >&2
  exit 1
fi
grep -F 'package started while the slot was held' "$work/parallel.log"
GOMAXPROCS=1 run ./slot-first/ ./slot-second/
echo 'forced-order-linked-runner.test.sh: passed'
