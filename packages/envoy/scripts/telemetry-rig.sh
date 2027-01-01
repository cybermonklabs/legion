#!/usr/bin/env bash
set -euo pipefail

runs=(
  "TestOneRecord //packages/envoy/internal/dispatch/telemetry:telemetry_containers_one_record_test"
  "TestOneRecordPart2 //packages/envoy/internal/dispatch/telemetry:telemetry_containers_github_rate_contract_test"
  "TestOneRecordPart3 //packages/envoy/internal/dispatch/telemetry:telemetry_containers_github_rate_contract_test"
  "TestOneRecordPart4 //packages/envoy/internal/dispatch/telemetry:telemetry_containers_one_record_github_rate_test"
  "TestOneRecordPart5 //packages/envoy/internal/dispatch/telemetry:telemetry_containers_github_rate_contract_test"
  "TestOneRecordThroughTheListenerPart1 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_1"
  "TestOneRecordThroughTheListenerPart2 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_2"
  "TestOneRecordThroughTheListenerPart3 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_3"
  "TestOneRecordThroughTheListenerPart4 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_4"
  "TestOneRecordThroughTheListenerPart5 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_5"
  "TestOneRecordThroughTheListenerPart6 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_6"
  "TestOneRecordThroughTheListenerPart7 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_7"
  "TestOneRecordThroughTheListenerPart8 //packages/envoy/internal/dispatch/telemetry/listenerroute:event_store_containers_test_part_8"
  "TestGithubUseViewsGiveTheHandCount //packages/envoy/internal/dispatch/telemetry:telemetry_containers_3_test"
)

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

counts="$(
  awk -v names="${tests[*]}" '
    BEGIN { split(names, list, " "); for (i in list) wanted[list[i]] = 1 }
    { sub(/^\026/, "") }
    /^--- (PASS|FAIL): / && ($3 in wanted) { seen[$3] = 1; if ($2 == "PASS:") pass++; else fail++ }
    END {
      for (name in wanted) if (!(name in seen)) missing = missing (missing == "" ? "" : " ") name
      printf "%d %d %s", pass, fail, missing
    }
  ' "$output"
)"
read -r passed failed missing <<<"$counts"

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
