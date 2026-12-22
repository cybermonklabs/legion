#!/usr/bin/env bash
# packages/envoy/scripts/session-titles-scale.sh
#
# Times what the first boot of the release that carries session_titles does before it listens, on a
# store larger than production's (R4 of that release's scale contract). That release is the one
# whose last migration is 20261117100016; the four migrations the timed span applies are
# 20261117100008, 20261117100010, 20261117100015 and 20261117100016. It applies them with
# store.MigrateThrough at 20261117100016, which runs the same internal runner as the boot's
# store.Migrate, stopped at that version, then runs store.FillSessionTitles; the span must end
# within 60 s. Before the span each run applies every shipped migration up to 20261117100016 but
# those four, and no migration of a later release, which may depend on them. The Bazel command
# takes one reading per session count, each from a database of its own that holds the larger of
# 1.5 million and 1.25 times production's newest event ID of titled session events. Each event has
# about 1.7 KB of JSON payload that does not compress (production's mean is about 2 KB).
# Run it beside a PostgreSQL server of its own: the command creates and drops databases there.
#
# DISPATCH_SESSION_TITLES_SCALE_URL (required) names that Postgres server, as a URL whose role may
# create databases; its database path is ignored.
# DISPATCH_SESSION_TITLES_SCALE_NEWEST_EVENT_ID (required) is production's newest event id on the
# day of the run, read through GET /api/v1/events/log.
# DISPATCH_SESSION_TITLES_SCALE_SESSIONS (default "110000 11000") lists the session counts of the
# runs, space-separated.
# DISPATCH_SESSION_TITLES_SCALE_LOAD, the negative control's alone, makes each run load that many
# events instead of the floor, which each run must then refuse.
# NODE_NAME (default "unknown") identifies the node in the reading.
# SESSION_TITLES_SCALE_SCRATCH (default /scratch) holds session-titles-scale.log.
#
# The command prints the server's settings and the readings. The script repeats the lines that
# start `session-titles-scale:` at the end. It exits with the command's status, or 1 if it
# succeeded but printed fewer summary lines than the number of runs.
set -euo pipefail

cd "$(dirname "$0")/../../.."

: "${DISPATCH_SESSION_TITLES_SCALE_URL:?names the Postgres server the runs create their databases on}"
: "${DISPATCH_SESSION_TITLES_SCALE_NEWEST_EVENT_ID:?is the newest event id of production, read through GET /api/v1/events/log}"

sessions="${DISPATCH_SESSION_TITLES_SCALE_SESSIONS:-110000 11000}"
args=(
  --measurement=session-titles-scale
  --database-url="$DISPATCH_SESSION_TITLES_SCALE_URL"
  --newest-event-id="$DISPATCH_SESSION_TITLES_SCALE_NEWEST_EVENT_ID"
  --sessions="$sessions"
  --node="${NODE_NAME:-unknown}"
)
if [[ -n "${DISPATCH_SESSION_TITLES_SCALE_LOAD:-}" ]]; then
  args+=(--load="$DISPATCH_SESSION_TITLES_SCALE_LOAD")
fi

scratch="${SESSION_TITLES_SCALE_SCRATCH:-/scratch}"
mkdir -p "$scratch"
log="$scratch/session-titles-scale.log"

# Read both exit statuses so a failed measurement or log write cannot look successful.
set +e
bazel run //packages/envoy/internal/dispatch/store/cmd/measurements:measurements -- "${args[@]}" 2>&1 | tee "$log"
statuses=("${PIPESTATUS[@]}")
status=${statuses[0]}
if [ "$status" -eq 0 ]; then
  status=${statuses[1]}
fi
set -e

runs=$(wc -w <<<"$sessions")
lines=$(grep -c '^session-titles-scale: ' "$log" || true)
grep '^session-titles-scale: ' "$log" || true
if [ "$lines" -lt "$runs" ]; then
  echo "session-titles-scale.sh: the command printed $lines session-titles-scale: lines for $runs runs, so a run has no result to judge; $log holds its output" >&2
  if [ "$status" -eq 0 ]; then
    status=1
  fi
fi
exit "$status"
