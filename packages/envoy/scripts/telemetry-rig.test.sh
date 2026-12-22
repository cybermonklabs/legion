#!/usr/bin/env bash
# packages/envoy/scripts/telemetry-rig.test.sh
#
# Drives telemetry-rig.sh over recorded `-test.v` outputs through a stub `bazel` that BAZEL names,
# so it builds nothing and starts no container. The stub answers each test the rig runs by its
# name: TestOneRecord, the direct sender's, TestOneRecordThroughTheListener, the listener's, and
# TestGithubUseViewsGiveTheHandCount, c-github-use's; and, under --replicas 2, the two-replica
# rig's TestTwoReplicaRig, TestNoLoss, TestNoLossControls and TestNoLossCICases. A run whose tests
# passed is a pass and prints the tests' lines, counting each top-level test once and no subtest; a
# run where any test failed is not, and prints the failed check; a run that reported a test not at
# all, as a build failure does, says UNKNOWN; the case reaches each test as an absolute path in
# --test_env=TELEMETRY_RIG_EVENTS, with each test selected by name in the container target that
# holds it, and each server a person gives the tests reaches them as a --test_env of its own;
# --replicas 2 runs the two-replica tests alone, each in the two-replica part that holds it, with
# no case; and a command line with no case, a case that is no directory, --replicas 2 with a case
# or with servers or a reader binary of its own, and a --replicas other than 1 or 2, are refused
# before bazel runs.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RIG="$SCRIPT_DIR/telemetry-rig.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
failures=0
mkdir -p "$WORK/case" "$WORK/bin"

# The container target that holds each test the rig runs, as the BUILD files define them:
# internal/dispatch/telemetry's CONTAINER_PARTS and TWO_REPLICA_PARTS, and cmd/listener's
# EVENT_STORE, which its event_store_containers_test runs.
cat >"$WORK/targets" <<'EOF'
TestOneRecord //packages/envoy/internal/dispatch/telemetry:telemetry_containers_one_record_test
TestOneRecordThroughTheListener //packages/envoy/cmd/listener:event_store_containers_test
TestGithubUseViewsGiveTheHandCount //packages/envoy/internal/dispatch/telemetry:telemetry_containers_3_test
TestTwoReplicaRig //packages/envoy/internal/dispatch/telemetry:telemetry_containers_two_replicas_test
TestNoLoss //packages/envoy/internal/dispatch/telemetry:telemetry_containers_no_loss_test
TestNoLossControls //packages/envoy/internal/dispatch/telemetry:telemetry_containers_no_loss_controls_test
TestNoLossCICases //packages/envoy/internal/dispatch/telemetry:telemetry_containers_two_replicas_test
EOF

# The `bazel` BAZEL names: it answers `bazel test <target> … --test_arg=-test.run=^<test>$ …` with
# the output recorded for <test> and its exit code, and a test with no recorded output as a
# -test.run that matches no test answers. A test asked of a target other than the one that holds
# it ($WORK/targets) is answered as Bazel answers a target no BUILD file declares, exit 1 and no
# test run. It appends each call's arguments to $WORK/bazel-args and the case its
# --test_env=TELEMETRY_RIG_EVENTS named to $WORK/bazel-events.
cat >"$WORK/bin/bazel" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$WORK/bazel-args"
test=
target=
for arg in "\$@"; do
  case "\$arg" in
    //*) target="\$arg" ;;
    --test_env=TELEMETRY_RIG_EVENTS=*) printf '%s\n' "\${arg#--test_env=TELEMETRY_RIG_EVENTS=}" >>"$WORK/bazel-events" ;;
    --test_arg=-test.run=*)
      test="\${arg#--test_arg=-test.run=^}"
      test="\${test%\\\$}"
      ;;
  esac
done
if ! grep -qxF -- "\$test \$target" "$WORK/targets"; then
  printf "ERROR: Skipping '%s': no such target '%s' holding %s\nERROR: Couldn't start the build. Unable to run tests\n" "\$target" "\$target" "\$test"
  exit 1
fi
if [ -f "$WORK/outputs/\$test" ]; then
  cat "$WORK/outputs/\$test"
  exit "\$(cat "$WORK/outputs/\$test.exit")"
fi
printf 'testing: warning: no tests to run\nPASS\n'
EOF
chmod +x "$WORK/bin/bazel"

# record sets what the stub answers for test $1: the output $2 and the exit code $3. With no
# argument it forgets every recorded output and the stub's calls.
record() {
  if [ $# -eq 0 ]; then
    rm -rf "$WORK/outputs" "$WORK/bazel-args" "$WORK/bazel-events"
    return
  fi
  mkdir -p "$WORK/outputs"
  printf '%s\n' "$2" >"$WORK/outputs/$1"
  printf '%s\n' "$3" >"$WORK/outputs/$1.exit"
}

# run_rig runs the rig with the stub as BAZEL, and none of the servers a person can give the tests,
# and answers its output and exit code in $out and $code.
run_rig() {
  run_rig_with -- "$@"
}

# run_rig_with is run_rig with the variables before -- set in the rig's environment.
run_rig_with() {
  local vars=()
  while [ "$1" != -- ]; do
    vars+=("$1")
    shift
  done
  shift
  set +e
  out="$(cd "$WORK" && env -u TELEMETRY_CLICKHOUSE_URL -u TELEMETRY_CLICKHOUSE_NATIVE -u TELEMETRY_NATS_URL \
    -u TELEMETRY_READER_BIN ${vars[@]+"${vars[@]}"} BAZEL="$WORK/bin/bazel" TELEMETRY_RIG_OUTPUT="$WORK/output.txt" \
    "$RIG" "$@" 2>&1)"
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
check_row "a passing run names where bazel test's output is kept" 0 "output: $WORK/output.txt"
check_fact "each test gets the case as an absolute path" test "$(sort -u "$WORK/bazel-events")" = "$WORK/case"
check_fact "the rig runs TestOneRecord of its container part by name" grep -qxF -- "test //packages/envoy/internal/dispatch/telemetry:telemetry_containers_one_record_test --test_env=TELEMETRY_RIG_EVENTS=$WORK/case --test_env=GO_TEST_WRAP_TESTV=0 --test_arg=-test.v --test_arg=-test.run=^TestOneRecord\$ --test_output=all --nocache_test_results" "$WORK/bazel-args"
check_fact "the rig runs TestOneRecordThroughTheListener of the listener's container target by name" grep -qxF -- "test //packages/envoy/cmd/listener:event_store_containers_test --test_env=TELEMETRY_RIG_EVENTS=$WORK/case --test_env=GO_TEST_WRAP_TESTV=0 --test_arg=-test.v --test_arg=-test.run=^TestOneRecordThroughTheListener\$ --test_output=all --nocache_test_results" "$WORK/bazel-args"
check_fact "the rig runs TestGithubUseViewsGiveTheHandCount of its container part by name" grep -qxF -- "test //packages/envoy/internal/dispatch/telemetry:telemetry_containers_3_test --test_env=TELEMETRY_RIG_EVENTS=$WORK/case --test_env=GO_TEST_WRAP_TESTV=0 --test_arg=-test.v --test_arg=-test.run=^TestGithubUseViewsGiveTheHandCount\$ --test_output=all --nocache_test_results" "$WORK/bazel-args"
check_fact "each test runs with GO_TEST_WRAP_TESTV 0 (rules_go's ParseBool), so -test.v prints plain lines and no test2json framing" test "$(grep -c -- '--test_env=GO_TEST_WRAP_TESTV=0 --test_arg=-test.v ' "$WORK/bazel-args")" = 3

record
record TestOneRecord "$passed" 0
record TestOneRecordThroughTheListener "$listener_passed" 0
record TestGithubUseViewsGiveTheHandCount "$github_use_passed" 0
run_rig_with TELEMETRY_NATS_URL=nats://127.0.0.1:4222 TELEMETRY_CLICKHOUSE_URL=http://127.0.0.1:8123 -- --events case
check_row "a run given running servers" 0 "passed=3 failed=0"
check_fact "each server a person gives reaches each test as a --test_env of its own" test "$(grep -c -- '--test_env=TELEMETRY_CLICKHOUSE_URL --test_env=TELEMETRY_NATS_URL --test_env=GO_TEST_WRAP_TESTV=0' "$WORK/bazel-args")" = 3
check_fact "a server no one gives reaches no test" test "$(grep -c -- 'TELEMETRY_READER_BIN' "$WORK/bazel-args")" = 0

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
check_row "a run that reported no test" 1 "UNKNOWN: bazel test reported no run of TestOneRecord (exit 1)"

record
record TestOneRecordThroughTheListener "$listener_passed" 0
record TestGithubUseViewsGiveTheHandCount "$github_use_passed" 0
run_rig --events case
check_row "a run of a test that matches no test" 1 "UNKNOWN: bazel test reported no run of TestOneRecord (exit 0)"

record
record TestOneRecord "$passed" 0
run_rig
check_row "a command line with no case" 2 "usage: telemetry-rig.sh --events <dir>"
run_rig --events missing
check_row "a case that is no directory" 2 "missing is not a directory"
check_fact "a refused command line runs no bazel test" test ! -e "$WORK/bazel-args"

# The two-replica rig's tests as runs of them log: the rig's own, k-no-loss and its controls, and
# its CI cases.
rig_passed='=== RUN   TestTwoReplicaRig
    no_loss_test.go:651: two replicas: one message gives one row on clickhouse-1 within 1.204s: events.bus: 1 seqs of 1-1 in 1 copies, lacking []; legion_state_events FINAL: 1 rows, seqs of 1-1 not one row []; seqs outside 1-1 []
    no_loss_test.go:651: two replicas: one message gives one row on clickhouse-2 within 1.21s: events.bus: 1 seqs of 1-1 in 1 copies, lacking []; legion_state_events FINAL: 1 rows, seqs of 1-1 not one row []; seqs outside 1-1 []
    no_loss_test.go:671: two replicas: with clickhouse-1 stopped, clickhouse-2 read the message whole 3.112s after its publish: events.bus: 1 seqs of 1-1 in 1 copies, lacking []; legion_state_events FINAL: 1 rows, seqs of 1-1 not one row []; seqs outside 1-1 []
    no_loss_test.go:674: two replicas: clickhouse-1, started again, held it within 2.5s: events.bus: 1 seqs of 1-1 in 1 copies, lacking []; legion_state_events FINAL: 1 rows, seqs of 1-1 not one row []; seqs outside 1-1 []
--- PASS: TestTwoReplicaRig (122.40s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	122.500s'
no_loss_passed='=== RUN   TestNoLoss
    no_loss_test.go:450: k-no-loss: the server'"'"'s kill: the barrier holds the reader'"'"'s insert 813447dd-15c4-4890-8c4e-bff4c58d5d91 on clickhouse-2, begun at 2026-12-22T01:23:54.457Z, of the 25 messages [226 227 228 229 230 231 232 233 234 235 236 237 238 239 240 241 242 243 244 245 246 247 248 249 250]
    no_loss_test.go:454: k-no-loss: the kill of clickhouse-2 met the insert 813447dd-15c4-4890-8c4e-bff4c58d5d91 held on clickhouse-2: it returned at 2026-12-22T01:23:55.834Z, 38.623s before the insert could leave the barrier
    no_loss_test.go:497: k-no-loss: after the two kills clickhouse-1 holds events.bus: 1000 seqs of 1-1000 in 1050 copies, lacking []; legion_state_events FINAL: 1000 rows, seqs of 1-1000 not one row []; seqs outside 1-1000 []
    no_loss_test.go:391: control: the reader'"'"'s kill: on clickhouse-1 the 25 messages of the held insert 65ca6f93-001d-460d-b35d-f244b9dbc351 are 50 copies in events.bus, each message'"'"'s copies of one envelope event_id; keyed on nothing the typed view counts their events as 50 rows, which the one-row check fails, and legion_state_events FINAL as one row each; keyed on the envelope'"'"'s event_id they would be 25 rows, since a delivery again carries its envelope
    no_loss_test.go:438: control: on clickhouse-1 one owner event published in two envelopes of two event_ids is 2 rows of a replacing table keyed on the envelope'"'"'s event_id and 1 row of legion_state_events FINAL, keyed on the owner'"'"'s event
    no_loss_test.go:512: k-no-loss: with clickhouse-1 stopped, clickhouse-2 held each of the 100 messages whole 2.417s after the first publish, inside the 1m0s bound: events.bus: 100 seqs of 1-100 in 100 copies, lacking []; legion_state_events FINAL: 100 rows, seqs of 1-100 not one row []; seqs outside 1-100 []
    no_loss_test.go:542: k-no-loss: after both servers started again clickhouse-2 holds events.bus: 50 seqs of 1-50 in 50 copies, lacking []; legion_state_events FINAL: 50 rows, seqs of 1-50 not one row []; seqs outside 1-50 []
--- PASS: TestNoLoss (690.10s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	690.200s'
controls_passed='=== RUN   TestNoLossControls
    no_loss_test.go:612: control: with clickhouse-2 stopped, the reader at quorum 2 logged ClickHouse'"'"'s error 285 (code: 285) 3 times in 4.01s, clickhouse-1'"'"'s system.errors counts it 3 times, 0 before, and clickhouse-1 holds none of the 100 messages
    no_loss_test.go:752: control: with both servers stopped, the reader that falls back to drop moved the durable'"'"'s acknowledgement floor by exactly the 50 messages published, from 412 to 462, in 50 deliveries
    no_loss_test.go:762: control: after both servers started again clickhouse-1 holds no row of the 50 messages, raw or typed, so the check of the last batch fails on the reader that falls back to drop
--- PASS: TestNoLossControls (240.00s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/telemetry	240.100s'
ci_passed='=== RUN   TestNoLossCICases
    no_loss_test.go:918: CI cases on clickhouse-1: a redelivery after the 2m0s duplicate window, a fan-out copy on a second subject and a second App'"'"'s delivery are exactly the four messages published in events.bus and one row of events.ci_jobs read with FINAL, "acme/no-loss\t9100\t1\t421337\tcompleted\tb" (keyed on nothing, 4 rows)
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
check_row "a two-replica run prints the read from the other server with one stopped" 0 "with clickhouse-1 stopped, clickhouse-2 read the message whole"
check_row "a two-replica run prints k-no-loss's counts" 0 "after the two kills clickhouse-1 holds events.bus: 1000 seqs of 1-1000"
check_row "a two-replica run prints the quorum control" 0 "the reader at quorum 2 logged ClickHouse's error 285 (code: 285)"
check_row "a two-replica run prints the CI cases" 0 "one row of events.ci_jobs read with FINAL"
for row in "TestTwoReplicaRig telemetry_containers_two_replicas_test" "TestNoLoss telemetry_containers_no_loss_test" \
  "TestNoLossControls telemetry_containers_no_loss_controls_test" "TestNoLossCICases telemetry_containers_two_replicas_test"; do
  read -r run target <<<"$row"
  check_fact "--replicas 2 runs $run of its two-replica part by name" grep -qxF -- "test //packages/envoy/internal/dispatch/telemetry:$target --test_env=TELEMETRY_RIG_EVENTS= --test_env=GO_TEST_WRAP_TESTV=0 --test_arg=-test.v --test_arg=-test.run=^$run\$ --test_output=all --nocache_test_results" "$WORK/bazel-args"
done
check_fact "--replicas 2 runs four tests and none of one server" test "$(wc -l <"$WORK/bazel-args")" -eq 4
check_fact "--replicas 2 hands bazel test no case" test "$(sort -u "$WORK/bazel-events")" = ""

record
record TestTwoReplicaRig "$rig_passed" 0
record TestNoLoss '=== RUN   TestNoLoss
    no_loss_test.go:510: k-no-loss: with clickhouse-1 stopped, clickhouse-2 did not hold each of the 100 messages whole within 1m0s of the first publish: read at 2026-12-22T01:40:00.001Z: events.bus: 97 seqs of 1-100 in 97 copies, lacking [12 40 77]; legion_state_events FINAL: 97 rows, seqs of 1-100 not one row [12 40 77]; seqs outside 1-100 []; the last read failed: context deadline exceeded
--- FAIL: TestNoLoss (400.00s)
FAIL
FAIL	github.com/sjawhar/envoy/internal/dispatch/telemetry	400.100s' 1
record TestNoLossControls "$controls_passed" 0
record TestNoLossCICases "$ci_passed" 0
run_rig --replicas 2
check_row "a two-replica run whose k-no-loss failed" 1 "passed=3 failed=1"
check_row "a two-replica run prints k-no-loss's failed check" 1 "did not hold each of the 100 messages whole within 1m0s of the first publish"

record
record TestTwoReplicaRig "$rig_passed" 0
record TestNoLoss "$no_loss_passed" 0
record TestNoLossCICases "$ci_passed" 0
run_rig --replicas 2
check_row "a two-replica run that reported no run of a test" 1 "UNKNOWN: bazel test reported no run of TestNoLossControls (exit 0)"

record
run_rig --replicas 2 --events case
check_row "--replicas 2 with a case" 2 "--replicas 2 takes no case"
run_rig --replicas 3
check_row "--replicas other than 1 or 2" 2 "--replicas is 1 or 2, not 3"
run_rig --replicas
check_row "--replicas with no count" 2 "usage: telemetry-rig.sh --events <dir> | --replicas 2"
run_rig_with TELEMETRY_CLICKHOUSE_URL=http://127.0.0.1:8123 -- --replicas 2
check_row "--replicas 2 beside a running ClickHouse" 2 "so it takes no TELEMETRY_CLICKHOUSE_URL"
check_fact "a refused two-replica command line runs no bazel test" test ! -e "$WORK/bazel-args"

if [ "$failures" -ne 0 ]; then
  echo "$failures rows failed" >&2
  exit 1
fi
