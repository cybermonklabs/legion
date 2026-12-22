#!/usr/bin/env bash
# packages/envoy/scripts/telemetry-rig.sh
#
# Runs c-one-record over Legion's event store with one more case of recorded owner events, and
# checks it: `telemetry-rig.sh --events <dir>`. Each test of `runs` below runs with
# TELEMETRY_RIG_EVENTS naming the case, which it delivers beside every case under
# packages/envoy/internal/dispatch/telemetry/testdata/one-record. Each test starts a NATS server
# with ENVOY_NOTIFICATIONS, ENVOY_CI_EVENTS and the reader's two durables and a ClickHouse server
# capped at 1 GiB, each in a container, applies the store's migrations through Dispatch's runner,
# and starts the reader, Redpanda Connect. A case is a directory: NN-<name>.json, one publish
# each, in file name order, and <name>.sql beside <name>.want, one check each
# (telemetrytest.Publish and telemetrytest.LoadCase say what each holds).
#
# Each case is delivered twice, in a subtest of its own (telemetrytest.Case.DeliverTwice):
#   - first, the stream delivers each message again that the reader took and did not
#     acknowledge: one publish at a time, each durable that reads it waits 1 s for an
#     acknowledgement while the reader's first insert takes 2.5 s. Redeliveries are not held.
#     Each message must reach events.bus at least twice, the stream must hold only what the
#     publish stored, each durable must deliver more than the messages it holds, and each owner
#     id the publish gives a typed table must carry exactly the insert times of its copies;
#   - then each publish is sent again through its route: the stream must store what the route
#     answers, and the case's rows read with FINAL must not change.
# After each way every check of every case must hold.
#
# The senders. TestOneRecord sends through the direct sender (telemetrytest.Direct): it builds each
# message with its route's own function (Dispatch's outbox envelope, the listener's message
# envelope, GitHub envelopes, the CI lane's workflow_job envelope or marker, or a stored body) and
# publishes it with no Nats-Msg-Id. TestOneRecordThroughTheListener (cmd/listener) sends each case
# whose every publish takes a listener route through the real listener on the store's NATS, with
# ENVOY_CI_LANE on: a daemon's message through POST /v1/messages/publish as the daemon's publisher
# sends it, and a GitHub delivery, a workflow_job one included, through the signed webhook, each
# read back from its stream. It logs a case of another route as having no listener route, and
# adds its own controls of the routes: the daemon's message under its dedupe key stored once and
# its second send of the same bytes a duplicate, GitHub's redelivery stored once, a workflow_job
# redelivery within the CI stream's 2-minute window stored once and after it twice, an
# idempotency_key stored once, and a topic no stream captures refused.
# A test that sends the cases through a real route, and reads TELEMETRY_RIG_EVENTS, is a row of
# `runs`, and so is a test that sends a fixture of its own, such as c-github-use's below.
#
# c-github-use's views half: TestGithubUseViewsGiveTheHandCount
# publishes the fixture of packages/envoy/internal/dispatch/telemetry/testdata/github-use, three
# programs' github_rate messages over 3 hours on the notification stream, and one on the retired CI
# subject, through the direct sender and the reader, and compares the views of GitHub API use,
# read as legion_reader, with the hand count written beside the fixture; each of the
# verification's six wrong copies of the views, and three more (a refused call counted as an
# error, a hold's first detail kept, a refused-call row for each row of a caller's calls), must
# fail that comparison. It reads no TELEMETRY_RIG_EVENTS: its fixture is its own.
#
# The controls, each a failure of the run. In each typed table a case reaches: its rows read with
# FINAL are one for each owner id; keyed on nothing, each owner id is at least two rows; and where
# the second way stored a new envelope, some table keeps more rows keyed on the envelope's
# event_id than on the owner's id. A case that reaches no table fails. Across the cases: the
# daemon's events keyed on the envelope's event_id count twice their owner ids through the direct
# sender, which gives each publish a new event_id, and once each through the listener, which
# stores the second send of the same bytes once; keyed on their content they count fewer;
# Dispatch's events keyed on their content count fewer than their owner ids; and every typed table
# whose lane the stream captures is reached by some case.
#
# The two-replica rig: `telemetry-rig.sh --replicas 2` runs, in place of the tests above, those of
# packages/envoy/internal/dispatch/telemetry/no_loss_test.go, each on a store of two ClickHouse
# servers and one Keeper of its own (telemetrytest.Options.Replicas), the deployment's shape: the
# events database is replicated across both servers, logins and roles are kept in the Keeper, and
# the reader, Redpanda Connect on the shipped configuration, reads the one durable of each stream
# and inserts through one name that resolves to both servers, as the deployment's copier does
# through a headless Service. The store's StopServer, KillServer and StartServer stop one server
# as its pod's deletion does, kill it with SIGKILL, and start it again on the disk it had, and
# KillReader kills the reader's process. The tests:
#   - TestTwoReplicaRig, the rig's own: one message gives one row read from each server; with one
#     stopped, or killed, a message is read whole from the other within 60 seconds of its publish,
#     every read bounded by that deadline, and the stopped one, started again, holds it;
#   - TestNoLoss, k-no-loss of INFRA-979's Verification: 1,000 messages through two kills, each
#     while a barrier of the test's own holds the reader's insert of one message on the server
#     that runs it (telemetrytest.InsertBarrier), logged by its server, query id and messages:
#     that server is killed and started again, then the reader is killed and started anew, and the
#     store inserts the held messages again after each; 100 with one server stopped, read from the
#     other within 60 seconds; and 50 with both stopped for 5 minutes, which the durable holds
#     unacknowledged. Each server holds exactly each batch's messages in events.bus and each event
#     as one row. Its controls: each kill's held messages are two copies or more of one envelope,
#     which a store that dropped the key would count twice, and one owner event republished in a
#     fresh envelope is two rows keyed on the envelope's event_id and one keyed on the owner's;
#   - TestNoLossControls, its controls of the reader and of the 60-second check: pointed at a
#     stopped replica alone, the reader stores nothing within the 60 seconds, so the check of one
#     replica down fails; at quorum 2 with one replica stopped it is refused with ClickHouse's
#     error 285, which the reader logs as "code: 285", and stores none; a last message published
#     after the bound fails the check; with a fallback to the drop output, warmed by an insert
#     while both servers run, and both servers then stopped, it acknowledges exactly the 50
#     messages it never stored, and the check fails on it;
#   - TestNoLossCICases, k-no-loss's CI cases: a GitHub redelivery after the CI stream's duplicate
#     window, a fan-out copy on a second subject and a second App's delivery of one job, each
#     under the Nats-Msg-Id and source_event_id the listener's publisher gives it, are exactly
#     those four messages in events.bus and one row of events.ci_jobs on each server.
# Each test's phases have times of their own, so a slow phase fails itself rather than spend the
# time of the phases after it.
# It takes no case, since its tests publish their own messages, and it runs its own servers, so it
# refuses TELEMETRY_CLICKHOUSE_URL, TELEMETRY_NATS_URL and TELEMETRY_READER_BIN.
#
# It prints each check that failed and each count the tests log, `passed=N failed=K` over the
# top-level tests it ran, and where bazel test's whole output is kept, and exits 0 only when every
# test ran and passed. A test bazel test reported no run of, a build failure among them, prints
# UNKNOWN and exits 1 rather than reading an empty run as a pass.
#
# Each test runs in the Bazel container target that holds it (`runs` and `replica_runs` below), so
# Bazel builds the test, the store image helper (internal/eventstoreimage) and the images the
# target names, loads the images under the tags the target gives the test, and the script builds
# nothing itself. The case reaches the test as --test_env=TELEMETRY_RIG_EVENTS, the test is
# selected with -test.run, and -test.v prints each check the test logs, as plain lines: the run
# sets GO_TEST_WRAP_TESTV to 0, where `--config=ci` sets 1 for rules_go's test2json framing of
# those lines, which the count below would not read. With TELEMETRY_CLICKHOUSE_URL,
# TELEMETRY_CLICKHOUSE_NATIVE and TELEMETRY_NATS_URL set, the tests of one server use the servers
# they name instead of starting their own, and with TELEMETRY_READER_BIN the reader binary it names
# instead of the reader's container: each one set reaches the tests as a --test_env of its own.
#
# It needs Bazel, `bazel` on PATH or the launcher BAZEL names (BAZEL=bazelisk), and Docker, which
# the container targets need. Run it from anywhere in the checkout:
#
#   packages/envoy/scripts/telemetry-rig.sh --events packages/envoy/internal/dispatch/telemetry/testdata/one-record/daemon-state
#   packages/envoy/scripts/telemetry-rig.sh --replicas 2
set -euo pipefail

# The tests the rig runs, each with the Bazel container target that holds it, one sender each. A
# test that sends the cases through a real route, or a fixture of its own, is a row here, and
# telemetry-rig.test.sh records its output.
runs=(
  "TestOneRecord //packages/envoy/internal/dispatch/telemetry:telemetry_containers_one_record_test"
  "TestOneRecordThroughTheListener //packages/envoy/cmd/listener:event_store_containers_test"
  "TestGithubUseViewsGiveTheHandCount //packages/envoy/internal/dispatch/telemetry:telemetry_containers_3_test"
)

# The tests of the two-replica rig, which --replicas 2 runs in place of runs, each with the
# two-replica part that holds it (TWO_REPLICA_PARTS in internal/dispatch/telemetry's BUILD.bazel).
replica_runs=(
  "TestTwoReplicaRig //packages/envoy/internal/dispatch/telemetry:telemetry_containers_two_replicas_test"
  "TestNoLoss //packages/envoy/internal/dispatch/telemetry:telemetry_containers_no_loss_test"
  "TestNoLossControls //packages/envoy/internal/dispatch/telemetry:telemetry_containers_no_loss_controls_test"
  "TestNoLossCICases //packages/envoy/internal/dispatch/telemetry:telemetry_containers_two_replicas_test"
)

usage() {
  echo "usage: telemetry-rig.sh --events <dir> | --replicas 2" >&2
  exit 2
}

events_dir=
replicas=1
while [ $# -gt 0 ]; do
  case "$1" in
    --events)
      [ $# -ge 2 ] || usage
      events_dir="$2"
      shift 2
      ;;
    --replicas)
      [ $# -ge 2 ] || usage
      replicas="$2"
      shift 2
      ;;
    *) usage ;;
  esac
done
case "$replicas" in
  1)
    [ -n "$events_dir" ] || usage
    if [ ! -d "$events_dir" ]; then
      echo "telemetry-rig.sh: $events_dir is not a directory of recorded events" >&2
      exit 2
    fi
    # The test runs in Bazel's runfiles tree, so the case is named by its absolute path.
    events_dir="$(cd "$events_dir" && pwd)"
    ;;
  2)
    if [ -n "$events_dir" ]; then
      echo "telemetry-rig.sh: --replicas 2 takes no case: its tests publish their own messages" >&2
      exit 2
    fi
    for setting in TELEMETRY_CLICKHOUSE_URL TELEMETRY_NATS_URL TELEMETRY_READER_BIN; do
      if [ -n "${!setting:-}" ]; then
        echo "telemetry-rig.sh: --replicas 2 runs its own servers and its reader in a container on their network, so it takes no $setting" >&2
        exit 2
      fi
    done
    runs=("${replica_runs[@]}")
    ;;
  *)
    echo "telemetry-rig.sh: --replicas is 1 or 2, not $replicas" >&2
    exit 2
    ;;
esac

bazel=${BAZEL:-bazel}
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
output="${TELEMETRY_RIG_OUTPUT:-$(mktemp -t telemetry-rig-output.XXXXXX)}"
: >"$output"

# The servers or reader a person gives the tests in place of their containers (header).
given=()
for name in TELEMETRY_CLICKHOUSE_URL TELEMETRY_CLICKHOUSE_NATIVE TELEMETRY_NATS_URL TELEMETRY_READER_BIN; do
  [ -z "${!name:-}" ] || given+=("--test_env=$name")
done

bazel_exit=0
tests=()
for run in "${runs[@]}"; do
  read -r test target <<<"$run"
  tests+=("$test")
  set +e
  (cd "$root" && "$bazel" test "$target" "--test_env=TELEMETRY_RIG_EVENTS=$events_dir" ${given[@]+"${given[@]}"} \
    --test_env=GO_TEST_WRAP_TESTV=0 --test_arg=-test.v "--test_arg=-test.run=^${test}\$" --test_output=all \
    --nocache_test_results) >>"$output" 2>&1
  code=$?
  set -e
  [ "$code" -eq 0 ] || bazel_exit=$code
done

# Each test's top-level result line; a subtest's line is indented and not counted.
counts="$(
  awk -v names="${tests[*]}" '
    BEGIN { split(names, list, " "); for (i in list) wanted[list[i]] = 1 }
    /^--- (PASS|FAIL): / && ($3 in wanted) { seen[$3] = 1; if ($2 == "PASS:") pass++; else fail++ }
    END {
      for (name in wanted) if (!(name in seen)) missing = missing (missing == "" ? "" : " ") name
      printf "%d %d %s", pass, fail, missing
    }
  ' "$output"
)"
read -r passed failed missing <<<"$counts"

# The tests' own lines: each check that failed, with its answer and its want, and each count the
# tests log. Go's own lines and Bazel's go away.
grep -E '^( |\t)+[a-z_]+\.go:[0-9]+:|^( |\t)+ ' "$output" || true

if [ -n "$missing" ]; then
  echo "UNKNOWN: bazel test reported no run of $missing (exit $bazel_exit); see $output"
  exit 1
fi
echo "passed=$passed failed=$failed"
echo "output: $output"
if [ "$failed" -ne 0 ] || [ "$bazel_exit" -ne 0 ]; then
  exit 1
fi
