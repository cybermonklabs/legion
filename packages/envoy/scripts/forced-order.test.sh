#!/usr/bin/env bash
# Each refusal must reject the control that exits early for a different reason.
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

refused run-empty "forced-order.sh: -run '' selects no test" \
  '^=== RUN' -run '' ./internal/testnats/hooktest/
refused run-not-forced-order 'forced-order.sh: -run ^TestOther does not start with ^TestForcedOrder' \
  '^=== RUN' -run '^TestOther' ./internal/testnats/hooktest/
refused count-zero "forced-order.sh: -count '0' is no whole number of 1 or more" \
  '^=== RUN' -count 0 ./internal/testnats/hooktest/

fixture="$out/summary-module"
mkdir -p "$fixture/pass"
printf 'module example.com/summary\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n' >"$fixture/go.mod"
printf 'package pass\n\nimport "testing"\n\nfunc TestForcedOrderPasses(t *testing.T) {}\n' >"$fixture/pass/summary_test.go"

# A parent test reporting PASS must not make an unmatched subtest count as executed.
GOWORK=off refused run-subtest-none 'forced-order.sh: no TestForcedOrder test ran in: example.com/summary/pass' \
  '^ok[[:space:]]' -C "$fixture" -run '^TestForcedOrderPasses$/^none$' ./pass

status=0
env -u RUNNER_TEMP GOWORK=off "$here/forced-order.sh" -C "$fixture" -run '^TestForcedOrderPasses$' -count 3 ./pass \
  >"$out/count.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && [ "$(grep -c '^--- PASS: TestForcedOrderPasses ' "$out/count.log")" -eq 3 ]; then
  echo "PASS count: -count 3 ran the selected test 3 times"
else
  echo "FAIL count: exit $status, $(grep -c '^--- PASS: TestForcedOrderPasses ' "$out/count.log") passes, want 3"
  cat "$out/count.log"
  failed=$((failed + 1))
fi

echo "forced-order.test.sh: $failed failed"
[ "$failed" -eq 0 ]
