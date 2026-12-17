#!/usr/bin/env bash
# packages/envoy/scripts/telemetry-rig.sh
#
# Runs Legion's event store over one case of recorded owner events and checks it:
# `telemetry-rig.sh --events <dir>`. It runs the event store's TestOneRecord
# (packages/envoy/internal/dispatch/telemetry) with TELEMETRY_RIG_EVENTS naming the case, which
# starts a NATS server with ENVOY_NOTIFICATIONS, ENVOY_CI_EVENTS and ClickHouse's two durables and
# a ClickHouse server capped at 1 GiB, each in a container, applies the store's migrations through
# Dispatch's runner, publishes each event of the case through its producer's route three times
# (twice through the route and once more as the stream's redelivery), and runs the case's checks.
# A case is a directory: NN-<name>.json, one publish each, in file name order, and <name>.sql
# beside <name>.want, one check each (telemetrytest.Publish and telemetrytest.LoadCase say what
# each holds). With TELEMETRY_CLICKHOUSE_URL and TELEMETRY_NATS_URL set, the test uses the servers
# they name instead of starting its own.
#
# It prints each check that failed, the row count of each typed table, `passed=N failed=K`, and
# where the go test event stream is kept, and exits 0 only when the test ran and passed. A run in
# which go test reported no test at all, a build failure among them, prints UNKNOWN and exits 1
# rather than reading an empty run as a pass.
#
# Run it from anywhere in the checkout, with Docker on the machine:
#
#   packages/envoy/scripts/telemetry-rig.sh --events packages/envoy/internal/dispatch/telemetry/testdata/one-record/daemon-state
set -euo pipefail

usage() {
  echo "usage: telemetry-rig.sh --events <dir>" >&2
  exit 2
}

events_dir=
while [ $# -gt 0 ]; do
  case "$1" in
    --events)
      [ $# -ge 2 ] || usage
      events_dir="$2"
      shift 2
      ;;
    *) usage ;;
  esac
done
[ -n "$events_dir" ] || usage
if [ ! -d "$events_dir" ]; then
  echo "telemetry-rig.sh: $events_dir is not a directory of recorded events" >&2
  exit 2
fi
# go test runs in the package's directory, so the case is named by its absolute path.
events_dir="$(cd "$events_dir" && pwd)"

envoy="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
stream="${TELEMETRY_RIG_STREAM:-$(mktemp -t telemetry-rig-events.XXXXXX)}"

set +e
(cd "$envoy" && TELEMETRY_RIG_EVENTS="$events_dir" go test -json -count=1 -timeout 20m -run '^TestOneRecord$' ./internal/dispatch/telemetry/) >"$stream" 2>&1
go_exit=$?
set -e

counts="$(
  awk '
    /"Action":"pass"/ && /"Test":"TestOneRecord"/ { pass++ }
    /"Action":"fail"/ && /"Test":"TestOneRecord"/ { fail++ }
    END { printf "%d %d", pass, fail }
  ' "$stream"
)"
read -r passed failed <<<"$counts"

# The test's own lines: each check that failed, with its answer and its want, and each table's
# count, which the test logs in a rig run.
grep -F '"Action":"output"' "$stream" | grep -F '"Test":"TestOneRecord"' |
  sed -E 's/.*"Output":"(.*)"\}$/\1/; s/\\n$//; s/\\t/\t/g; s/\\n/\n/g; s/\\"/"/g' |
  grep -vE '^(=== RUN|--- (PASS|FAIL)|PASS$|FAIL$)' || true

if [ "$((passed + failed))" -eq 0 ]; then
  echo "UNKNOWN: go test reported no run of TestOneRecord (exit $go_exit); see $stream"
  exit 1
fi
echo "passed=$passed failed=$failed"
echo "events: $stream"
if [ "$passed" -eq 0 ] || [ "$failed" -ne 0 ] || [ "$go_exit" -ne 0 ]; then
  exit 1
fi
