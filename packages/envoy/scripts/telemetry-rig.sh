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
# It also runs the case's controls (rigControls in the test): of each typed table the case
# reaches, the rows, the rows its view gives with no key, and the rows a table keyed on the
# envelope's event_id would keep. A table with no more rows unkeyed than keyed, or a case
# published through a route that builds a new envelope at each publish where no table it reaches
# would keep more rows keyed on the envelope's event_id, fails: the case could not have failed.
# A daemon message of three events, published twice, is three rows, and six keyed on event_id.
#
# It prints each check that failed, each table's counts, `passed=N failed=K`, and where go test's
# whole output is kept, and exits 0 only when the test ran and passed. A run in which go test
# reported no test at all, a build failure among them, prints UNKNOWN and exits 1 rather than
# reading an empty run as a pass.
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
output="${TELEMETRY_RIG_OUTPUT:-$(mktemp -t telemetry-rig-output.XXXXXX)}"

set +e
(cd "$envoy" && TELEMETRY_RIG_EVENTS="$events_dir" go test -v -count=1 -timeout 20m -run '^TestOneRecord$' ./internal/dispatch/telemetry/) >"$output" 2>&1
go_exit=$?
set -e

counts="$(
  awk '
    /^--- PASS: TestOneRecord/ { pass++ }
    /^--- FAIL: TestOneRecord/ { fail++ }
    END { printf "%d %d", pass, fail }
  ' "$output"
)"
read -r passed failed <<<"$counts"

# The test's own lines: each check that failed, with its answer and its want, and each table's
# count, which the test logs in a rig run. Go's own lines and the build's go away.
grep -E '^( |\t)+[a-z_]+\.go:[0-9]+:|^( |\t)+ ' "$output" || true

if [ "$((passed + failed))" -eq 0 ]; then
  echo "UNKNOWN: go test reported no run of TestOneRecord (exit $go_exit); see $output"
  exit 1
fi
echo "passed=$passed failed=$failed"
echo "output: $output"
if [ "$passed" -eq 0 ] || [ "$failed" -ne 0 ] || [ "$go_exit" -ne 0 ]; then
  exit 1
fi
