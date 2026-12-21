#!/usr/bin/env bash
# packages/envoy/scripts/telemetry-rig.test.sh
#
# Drives telemetry-rig.sh over recorded `go test -v` outputs through a stub `go` on PATH, so it
# starts no container. The stub answers each test the rig runs by its name: TestOneRecord, the
# direct sender's, TestOneRecordThroughTheListener, the listener's, and
# TestGithubUseViewsGiveTheHandCount, c-github-use's; and, under --replicas 2, the two-replica
# rig's TestTwoReplicaRig, TestNoLoss, TestNoLossControls and TestNoLossCICases. A run whose tests
# passed is a pass and prints the tests' lines, counting each top-level test once and no subtest; a
# run where any test failed is not, and prints the failed check; a run that reported a test not at
# all, as a build failure does, says UNKNOWN; the case reaches go test as an absolute path in
# TELEMETRY_RIG_EVENTS, with each test selected by name in its package; --replicas 2 runs the
# two-replica tests alone, with no case; and a command line with no case, a case that is no
# directory, --replicas 2 with a case or with servers or a reader binary of its own, and a
# --replicas other than 1 or 2, are refused before go runs.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RIG="$SCRIPT_DIR/telemetry-rig.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
failures=0
mkdir -p "$WORK/case" "$WORK/bin"

# The `go` on PATH: it answers `go test -run ^<test>$` with the output recorded for <test> and its
# exit code, and a test with no recorded output as go test answers a -run that matches no test. It
# appends each call's arguments to $WORK/go-args and the case it was handed to $WORK/go-events.
cat >"$WORK/bin/go" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$WORK/go-args"
printf '%s\n' "\${TELEMETRY_RIG_EVENTS:-}" >>"$WORK/go-events"
test=
while [ \$# -gt 0 ]; do
  if [ "\$1" = -run ]; then
    test="\${2#^}"
    test="\${test%\\\$}"
  fi
  shift
done
if [ -f "$WORK/outputs/\$test" ]; then
  cat "$WORK/outputs/\$test"
  exit "\$(cat "$WORK/outputs/\$test.exit")"
fi
printf 'testing: warning: no tests to run\nPASS\nok  \tgithub.com/sjawhar/envoy/internal/dispatch/telemetry\t0.010s [no tests to run]\n'
EOF
chmod +x "$WORK/bin/go"

# record sets what the stub answers for test $1: the output $2 and the exit code $3. With no
# argument it forgets every recorded output and the stub's calls.
record() {
  if [ $# -eq 0 ]; then
    rm -rf "$WORK/outputs" "$WORK/go-args" "$WORK/go-events"
    return
  fi
  mkdir -p "$WORK/outputs"
  printf '%s\n' "$2" >"$WORK/outputs/$1"
  printf '%s\n' "$3" >"$WORK/outputs/$1.exit"
}

# run_rig runs the rig with the stub on PATH and answers its output and exit code in $out and
# $code.
run_rig() {
  set +e
  out="$(cd "$WORK" && PATH="$WORK/bin:$PATH" TELEMETRY_RIG_OUTPUT="$WORK/output.txt" "$RIG" "$@" 2>&1)"
  code=$?
  set -e
}

# check_row reports one row: the exit code it wants, and a line its output must hold.
check_row() {
  local label="$1" want_code="$2" want_text="$3"
  if [ "$code" -ne "$want_code" ]; then
    echo "FAIL: $label exits $code, want $want_code: $out" >&2
    failures=$((failures + 1))
    return
  fi
  if [ -n "$want_text" ] && ! grep -qF -- "$want_text" <<<"$out"; then
    echo "FAIL: $label does not say '$want_text': $out" >&2
    failures=$((failures + 1))
    return
  fi
  printf 'PASS: %s\n' "$label"
}

# check_fact reports one row that holds or does not: $2 is the command that must succeed.
check_fact() {
  local label="$1"
  shift
  if "$@"; then
    printf 'PASS: %s\n' "$label"
  else
    echo "FAIL: $label" >&2
    failures=$((failures + 1))
  fi
}

passed='=== RUN   TestOneRecord
=== RUN   TestOneRecord/daemon-state
    cases.go:331: daemon-state/01-three-events.json: first way: the message on notifications.legion.lg.state is 3 copies in events.bus
    --- PASS: TestOneRecord/daemon-state (12.10s)
=== RUN   TestOneRecord/case
    --- PASS: TestOneRecord/case (11.00s)
--- PASS: TestOneRecord (31.20s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	31.300s'

# The listener's test as a run of it logs: cases of listener routes delivered twice, the CI lane's
# among them, one of another route named as having none, and its own controls of the routes.
listener_passed='=== RUN   TestOneRecordThroughTheListener
    event_store_route_test.go:111: ENVOY_CI_LANE=on: each workflow_job and workflow_run delivery is stored on ENVOY_CI_EVENTS
=== RUN   TestOneRecordThroughTheListener/ci-job
    event_store_route_test.go:125: ci-job/01-queued.json: github-ci answered 200, duplicate false; the stream stored 1 on [notifications.ci.acme.gadgets.workflow_job]
    --- PASS: TestOneRecordThroughTheListener/ci-job (24.40s)
=== RUN   TestOneRecordThroughTheListener/ci-run
    event_store_route_test.go:125: ci-run/01-requested.json: github-ci answered 200, duplicate false; the stream stored 1 on [notifications.ci.acme.gadgets.workflow_run]
    --- PASS: TestOneRecordThroughTheListener/ci-run (22.10s)
    event_store_route_test.go:121: dispatch-record: no listener route sends a publish of route [dispatch-outbox]; TestOneRecord sends it directly
=== RUN   TestOneRecordThroughTheListener/daemon-state
    event_store_route_test.go:125: daemon-state/01-three-events.json: listener-publish answered 200, duplicate false; the stream stored 1 on [notifications.legion.lg.state]
    --- PASS: TestOneRecordThroughTheListener/daemon-state (13.16s)
    event_store_route_test.go:139: control: the stream holds 1 messages under publish.bad44c5cb0e0bc15f474c67cb970374a
--- PASS: TestOneRecordThroughTheListener (35.15s)
PASS
ok  	github.com/sjawhar/envoy/cmd/listener	35.222s'

# c-github-use's test as a run of it logs: the views give the hand count, and a wrong copy fails.
github_use_passed='=== RUN   TestGithubUseViewsGiveTheHandCount
    github_use_test.go:250: c-github-use: 663 messages published, 1 of them on the retired CI subject; the views give the hand count: 32 rows of calls, 30 rows of refused calls, 9 quota readings, 3 holds
    github_use_test.go:280: control: the wrong copy "sequence gaps ignored" fails the comparison:
--- PASS: TestGithubUseViewsGiveTheHandCount (61.20s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	61.300s'

record
record TestOneRecord "$passed" 0
record TestOneRecordThroughTheListener "$listener_passed" 0
record TestGithubUseViewsGiveTheHandCount "$github_use_passed" 0
run_rig --events case
check_row "a run whose three tests passed" 0 "passed=3 failed=0"
check_row "a passing run prints the test's lines" 0 "first way: the message on notifications.legion.lg.state is 3 copies"
check_row "a passing run prints the listener test's lines" 0 "daemon-state/01-three-events.json: listener-publish answered 200, duplicate false"
check_row "a passing run prints the CI lane's lines" 0 "ci-job/01-queued.json: github-ci answered 200, duplicate false"
check_row "a passing run prints c-github-use's lines" 0 "c-github-use: 663 messages published, 1 of them on the retired CI subject; the views give the hand count"
check_row "a passing run names where go test's output is kept" 0 "output: $WORK/output.txt"
check_fact "each test gets the case as an absolute path" test "$(sort -u "$WORK/go-events")" = "$WORK/case"
check_fact "the rig runs TestOneRecord of the event store's package by name" grep -qxF -- "test -v -count=1 -timeout 30m -run ^TestOneRecord\$ ./internal/dispatch/telemetry/" "$WORK/go-args"
check_fact "the rig runs TestOneRecordThroughTheListener of the listener's package by name" grep -qxF -- "test -v -count=1 -timeout 30m -run ^TestOneRecordThroughTheListener\$ ./cmd/listener/" "$WORK/go-args"
check_fact "the rig runs TestGithubUseViewsGiveTheHandCount of the event store's package by name" grep -qxF -- "test -v -count=1 -timeout 30m -run ^TestGithubUseViewsGiveTheHandCount\$ ./internal/dispatch/telemetry/" "$WORK/go-args"

record
record TestOneRecord "$passed" 0
record TestOneRecordThroughTheListener '=== RUN   TestOneRecordThroughTheListener
    event_store_route_test.go:127: control: under one idempotency_key the sends answered duplicate false then false and stored 1 then 1
--- FAIL: TestOneRecordThroughTheListener (30.00s)
FAIL
FAIL	github.com/sjawhar/envoy/cmd/listener	30.100s' 1
record TestGithubUseViewsGiveTheHandCount "$github_use_passed" 0
run_rig --events case
check_row "a run whose listener test failed" 1 "passed=2 failed=1"
check_row "a run whose listener test failed prints its failed check" 1 "control: under one idempotency_key the sends answered duplicate false then false"

record
record TestOneRecord "$passed" 0
record TestOneRecordThroughTheListener "$listener_passed" 0
record TestGithubUseViewsGiveTheHandCount '=== RUN   TestGithubUseViewsGiveTheHandCount
    github_use_test.go:248: the views differ from the hand count:
        calls: the views give 1 more than the hand count: 2026-12-18 11:00:00	installation	171974194	broker	airlock:default	core	2xx	118	collected
--- FAIL: TestGithubUseViewsGiveTheHandCount (40.00s)
FAIL
FAIL	github.com/sjawhar/envoy/internal/dispatch/telemetry	40.100s' 1
run_rig --events case
check_row "a run whose c-github-use test failed" 1 "passed=2 failed=1"
check_row "a run whose c-github-use test failed prints its differing figure" 1 "the views differ from the hand count:"

record
record TestOneRecord '=== RUN   TestOneRecord
=== RUN   TestOneRecord/daemon-state
    cases.go:251: daemon-state/rows answered after the stream delivered each message again:
    --- FAIL: TestOneRecord/daemon-state (30.00s)
--- FAIL: TestOneRecord (30.00s)
FAIL
FAIL	github.com/sjawhar/envoy/internal/dispatch/telemetry	30.100s' 1
record TestOneRecordThroughTheListener "$listener_passed" 0
record TestGithubUseViewsGiveTheHandCount "$github_use_passed" 0
run_rig --events case
check_row "a run whose TestOneRecord failed" 1 "passed=2 failed=1"
check_row "a failed run prints the failed check" 1 "daemon-state/rows answered after the stream delivered each message again:"

record
record TestOneRecord '# github.com/sjawhar/envoy/internal/dispatch/telemetry
internal/dispatch/telemetry/migrate.go:1:1: syntax error' 1
record TestOneRecordThroughTheListener "$listener_passed" 0
record TestGithubUseViewsGiveTheHandCount "$github_use_passed" 0
run_rig --events case
check_row "a run that reported no test" 1 "UNKNOWN: go test reported no run of TestOneRecord (exit 1)"

record
record TestOneRecordThroughTheListener "$listener_passed" 0
record TestGithubUseViewsGiveTheHandCount "$github_use_passed" 0
run_rig --events case
check_row "a run of a test that matches no test" 1 "UNKNOWN: go test reported no run of TestOneRecord (exit 0)"

record
record TestOneRecord "$passed" 0
run_rig
check_row "a command line with no case" 2 "usage: telemetry-rig.sh --events <dir>"
run_rig --events missing
check_row "a case that is no directory" 2 "missing is not a directory"
check_fact "a refused command line runs no go test" test ! -e "$WORK/go-args"

# The two-replica rig's tests as runs of them log: the rig's own, k-no-loss and its controls, and
# its CI cases.
rig_passed='=== RUN   TestTwoReplicaRig
    no_loss_test.go:466: two replicas: one message gives one row on clickhouse-1 within 1.204s: 1 messages in events.bus (1 copies), 1 rows of legion_state_events read with FINAL for 1 events
    no_loss_test.go:466: two replicas: one message gives one row on clickhouse-2 within 0s: 1 messages in events.bus (1 copies), 1 rows of legion_state_events read with FINAL for 1 events
    no_loss_test.go:482: two replicas: with clickhouse-1 stopped, clickhouse-2 read the message within 3.112s: 1 messages in events.bus (1 copies), 1 rows of legion_state_events read with FINAL for 1 events
    no_loss_test.go:485: two replicas: clickhouse-1, started again, held it within 0s: 1 messages in events.bus (1 copies), 1 rows of legion_state_events read with FINAL for 1 events
--- PASS: TestTwoReplicaRig (122.40s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	122.500s'
no_loss_passed='=== RUN   TestNoLoss
    no_loss_test.go:261: k-no-loss: killed clickhouse-2, which the reader inserted into, after message 250 of 1000
    no_loss_test.go:290: k-no-loss: after the two kills clickhouse-1 holds 1000 messages in events.bus (1031 copies), 1000 rows of legion_state_events read with FINAL for 1000 events
    no_loss_test.go:297: control: keyed on nothing, the typed view counts the 31 events whose messages the stream delivered again after a kill as 62 rows, two or more each, which the one-row check fails
    no_loss_test.go:307: k-no-loss: with clickhouse-1 stopped, clickhouse-2 held each of the 100 messages 2.417s after the first publish: 100 messages in events.bus (100 copies), 100 rows of legion_state_events read with FINAL for 100 events
    no_loss_test.go:330: k-no-loss: after both servers started again clickhouse-2 holds 50 messages in events.bus (50 copies), 50 rows of legion_state_events read with FINAL for 50 events
--- PASS: TestNoLoss (690.10s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	690.200s'
controls_passed='=== RUN   TestNoLossControls
    no_loss_test.go:344: control: with clickhouse-2 stopped, the reader at quorum 2 logged TOO_FEW_LIVE_REPLICAS 3 times in 4.01s and clickhouse-1 holds none of the 100 messages
    no_loss_test.go:372: control: the reader that falls back to drop acknowledged each of the 50 messages (0 unread, 0 unacknowledged) and clickhouse-1 holds 0 messages in events.bus (0 copies), 0 rows of legion_state_events read with FINAL for 0 events; events.bus lacks [1 2 3], so the check of the last batch fails on it
--- PASS: TestNoLossControls (240.00s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	240.100s'
ci_passed='=== RUN   TestNoLossCICases
    no_loss_test.go:517: CI cases on clickhouse-1: a redelivery after the 2m0s duplicate window, a fan-out copy on a second subject and a second App'"'"'s delivery are 4 messages in events.bus and 1 row of events.ci_jobs read with FINAL (keyed on nothing, 4 rows, deliveries a,b)
--- PASS: TestNoLossCICases (190.00s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	190.100s'

record
record TestTwoReplicaRig "$rig_passed" 0
record TestNoLoss "$no_loss_passed" 0
record TestNoLossControls "$controls_passed" 0
record TestNoLossCICases "$ci_passed" 0
run_rig --replicas 2
check_row "a two-replica run whose four tests passed" 0 "passed=4 failed=0"
check_row "a two-replica run prints the rig's one row read from each server" 0 "one message gives one row on clickhouse-2"
check_row "a two-replica run prints the read from the other server with one stopped" 0 "with clickhouse-1 stopped, clickhouse-2 read the message within"
check_row "a two-replica run prints k-no-loss's counts" 0 "after the two kills clickhouse-1 holds 1000 messages in events.bus"
check_row "a two-replica run prints the quorum control" 0 "the reader at quorum 2 logged TOO_FEW_LIVE_REPLICAS"
check_row "a two-replica run prints the CI cases" 0 "1 row of events.ci_jobs read with FINAL"
for run in TestTwoReplicaRig TestNoLoss TestNoLossControls TestNoLossCICases; do
  check_fact "--replicas 2 runs $run of the event store's package by name" grep -qxF -- "test -v -count=1 -timeout 30m -run ^$run\$ ./internal/dispatch/telemetry/" "$WORK/go-args"
done
check_fact "--replicas 2 runs four tests and none of one server" test "$(wc -l <"$WORK/go-args")" -eq 4
check_fact "--replicas 2 hands go test no case" test "$(sort -u "$WORK/go-events")" = ""

record
record TestTwoReplicaRig "$rig_passed" 0
record TestNoLoss '=== RUN   TestNoLoss
    no_loss_test.go:170: k-no-loss one replica down: clickhouse-2 did not hold each of the 100 messages and one row of each event within 1m0s: it holds 97 messages in events.bus (97 copies), 97 rows of legion_state_events read with FINAL for 97 events; events.bus lacks [12 40 77]
--- FAIL: TestNoLoss (400.00s)
FAIL
FAIL	github.com/sjawhar/envoy/internal/dispatch/telemetry	400.100s' 1
record TestNoLossControls "$controls_passed" 0
record TestNoLossCICases "$ci_passed" 0
run_rig --replicas 2
check_row "a two-replica run whose k-no-loss failed" 1 "passed=3 failed=1"
check_row "a two-replica run prints k-no-loss's failed check" 1 "did not hold each of the 100 messages and one row of each event within 1m0s"

record
record TestTwoReplicaRig "$rig_passed" 0
record TestNoLoss "$no_loss_passed" 0
record TestNoLossCICases "$ci_passed" 0
run_rig --replicas 2
check_row "a two-replica run that reported no run of a test" 1 "UNKNOWN: go test reported no run of TestNoLossControls (exit 0)"

record
run_rig --replicas 2 --events case
check_row "--replicas 2 with a case" 2 "--replicas 2 takes no case"
run_rig --replicas 3
check_row "--replicas other than 1 or 2" 2 "--replicas is 1 or 2, not 3"
run_rig --replicas
check_row "--replicas with no count" 2 "usage: telemetry-rig.sh --events <dir> | --replicas 2"
set +e
out="$(cd "$WORK" && PATH="$WORK/bin:$PATH" TELEMETRY_CLICKHOUSE_URL=http://127.0.0.1:8123 "$RIG" --replicas 2 2>&1)"
code=$?
set -e
check_row "--replicas 2 beside a running ClickHouse" 2 "so it takes no TELEMETRY_CLICKHOUSE_URL"
check_fact "a refused two-replica command line runs no go test" test ! -e "$WORK/go-args"

if [ "$failures" -ne 0 ]; then
  echo "$failures rows failed" >&2
  exit 1
fi
