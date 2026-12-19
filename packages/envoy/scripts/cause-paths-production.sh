#!/usr/bin/env bash
# The production check of Dispatch's long transactions, after a roll put a release that holds the
# merge in production: it reads the serving release's /healthz, counts the access log's requests
# per second in the sampled interval (2026-12-06 11:49Z to 12:54Z), chooses the first hour after
# the roll that is as busy and in which every serving process writes the transaction log
# (`envoy-dispatch production-hour`), exports that hour's logs with 5 s on each side, enumerates
# every process that served or stopped in it from its rollout events and its lines
# (`envoy-dispatch serving-processes`), reads Query Insights' per-statement latencies for the hour
# from Cloud Monitoring, and runs the judge, `envoy-dispatch cause-paths`, which runs the reader,
# `envoy-dispatch long-transactions`, classifies each long transaction by the path table
# internal/dispatch/causepaths/paths.json, and prints the verdict and every record the check asks
# for. packages/envoy/scripts/README.md, "cause-paths-production.sh", says what each step reads.
#
#   CAUSE_PATHS_PROJECT=<project-id> CAUSE_PATHS_CLUSTER=<cluster> CAUSE_PATHS_NAMESPACE=<namespace> \
#   CAUSE_PATHS_CONTAINER=<container> CAUSE_PATHS_POD_PREFIX=<deployment>- \
#   CAUSE_PATHS_SQL_INSTANCE=<project-id>:<instance> CAUSE_PATHS_DISPATCH_URL=https://<dispatch>.internal.example \
#   CAUSE_PATHS_MERGE=<merge commit> CAUSE_PATHS_ROLL=<RFC 3339 time the roll completed> \
#     [CAUSE_PATHS_OUT=<directory>] [ENVOY_DISPATCH=<envoy-dispatch>] \
#     bash packages/envoy/scripts/cause-paths-production.sh
#
# Every production name is a required input; none is written in this file. It needs gcloud,
# signed in as an account that reads the project's logs and its monitoring, and curl, git, python3
# and GNU date; ENVOY_DISPATCH unset, it builds ./cmd/dispatch from this checkout with go. The
# checkout must hold the merge and the serving commit, which git reads. It writes nothing to
# production. Every file it reads and writes is kept in CAUSE_PATHS_OUT (a new directory under
# TMPDIR when unset), which it prints.
#
# It exits 0 when the judge passes the hour, 1 when the judge reads anything else, 3 when no hour
# after the roll qualifies yet (the production-load proof is pending: run it again later), and 2
# for a missing input or a step that could not run.
set -euo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)

# The sampled interval of the read that found the long transactions, which the hour must be as
# busy as.
baseline_from=2026-12-06T11:49:00Z
baseline_to=2026-12-06T12:54:00Z

die() {
  echo "cause-paths-production: $*" >&2
  exit 2
}

missing=()
for name in CAUSE_PATHS_PROJECT CAUSE_PATHS_CLUSTER CAUSE_PATHS_NAMESPACE CAUSE_PATHS_CONTAINER CAUSE_PATHS_POD_PREFIX \
  CAUSE_PATHS_SQL_INSTANCE CAUSE_PATHS_DISPATCH_URL CAUSE_PATHS_MERGE CAUSE_PATHS_ROLL; do
  [ -n "${!name:-}" ] || missing+=("$name")
done
[ "${#missing[@]}" -eq 0 ] || die "required inputs not set: ${missing[*]}"
for tool in gcloud curl git python3 date; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done
project=$CAUSE_PATHS_PROJECT
roll=$(date -u -d "$CAUSE_PATHS_ROLL" +%Y-%m-%dT%H:%M:%SZ) || die "CAUSE_PATHS_ROLL=$CAUSE_PATHS_ROLL is no time"
out=${CAUSE_PATHS_OUT:-}
if [ -z "$out" ]; then
  out=$(mktemp -d "${TMPDIR:-/tmp}/cause-paths-production.XXXXXXXX")
fi
mkdir -p "$out"
out=$(cd "$out" && pwd)
echo "cause-paths-production: evidence in $out"

dispatch=${ENVOY_DISPATCH:-}
if [ -z "$dispatch" ]; then
  dispatch=$out/envoy-dispatch
  go -C "$root/packages/envoy" build -o "$dispatch" ./cmd/dispatch || die "./cmd/dispatch did not build"
fi
[ -x "$dispatch" ] || die "ENVOY_DISPATCH=$dispatch is not an executable file"

# The serving release's container logs, and the pods' Kubernetes events.
container_filter="resource.type=\"k8s_container\" AND resource.labels.cluster_name=\"$CAUSE_PATHS_CLUSTER\" AND resource.labels.namespace_name=\"$CAUSE_PATHS_NAMESPACE\" AND resource.labels.container_name=\"$CAUSE_PATHS_CONTAINER\""
events_filter="logName=\"projects/$project/logs/events\" AND resource.labels.cluster_name=\"$CAUSE_PATHS_CLUSTER\" AND (jsonPayload.involvedObject.namespace=\"$CAUSE_PATHS_NAMESPACE\" OR jsonPayload.regarding.namespace=\"$CAUSE_PATHS_NAMESPACE\")"
# The access log's lines and the transaction observer's lifecycle records.
request_filter='(textPayload:"msg=\"dispatch: request\"" OR jsonPayload.message="dispatch: request")'
load_filter="($request_filter OR textPayload:\"msg=\\\"dispatch: transaction observer\" OR jsonPayload.message:\"dispatch: transaction observer\")"

# read_logs writes the entries of filter from $2 (inclusive) to $3 (exclusive) to $1, oldest first.
read_logs() {
  gcloud logging read "$4 AND timestamp>=\"$2\" AND timestamp<\"$3\"" --project "$project" --order=asc --format=json >"$1" ||
    die "gcloud logging read for $1 failed"
}

stamp() { date -u -d "$1" +%Y-%m-%dT%H:%M:%SZ; }

# 1. The serving commit.
curl -fsS --max-time 30 "${CAUSE_PATHS_DISPATCH_URL%/}/healthz" >"$out/healthz.json" || die "GET /healthz failed"

# 2. The sampled interval's access log.
read_logs "$out/baseline.json" "$baseline_from" "$baseline_to" "$container_filter AND $request_filter"

# 3. Each hour after the roll in turn, until one qualifies: its access log and lifecycle records
# with 5 s on each side, and the rollout events from an hour before the roll to its end.
first=$(date -u -d "$roll" +%Y-%m-%dT%H:00:00Z)
[ "$first" = "$roll" ] || first=$(stamp "$first + 1 hour")
read_logs "$out/events-before.json" "$(stamp "$roll - 1 hour")" "$first" "$events_filter"
event_args=(--events "$out/events-before.json")
hour_args=()
# Event reads meet at the last read's end; their 5 s margins must not overlap.
events_from=$first
deadline=$(date -u -d "$roll + 7 days" +%s)
hour=$first
chosen=''
while :; do
  end=$(stamp "$hour + 1 hour")
  if [ "$(date -u -d "$end + 5 seconds" +%s)" -gt "$(date -u +%s)" ]; then
    break
  fi
  read_logs "$out/hour-$hour.json" "$(stamp "$hour - 5 seconds")" "$(stamp "$end + 5 seconds")" "$container_filter AND $load_filter"
  events_to=$(stamp "$end + 5 seconds")
  read_logs "$out/events-$hour.json" "$events_from" "$events_to" "$events_filter"
  events_from=$events_to
  event_args+=(--events "$out/events-$hour.json")
  hour_args+=(--hour "$hour=$out/hour-$hour.json")
  status=0
  "$dispatch" production-hour --baseline-from "$baseline_from" --baseline-to "$baseline_to" --baseline "$out/baseline.json" \
    --roll "$hour" --pod-prefix "$CAUSE_PATHS_POD_PREFIX" --container "$CAUSE_PATHS_CONTAINER" "${event_args[@]}" \
    --hour "$hour=$out/hour-$hour.json" --format json >"$out/judged-$hour.json" || status=$?
  case "$status" in
    0)
      chosen=$hour
      break
      ;;
    3) ;;
    *) die "production-hour exited $status" ;;
  esac
  [ "$(date -u -d "$end" +%s)" -lt "$deadline" ] || break
  hour=$end
done
# One final pass writes the complete load reading and gives its status, as before.
status=3
if [ "${#hour_args[@]}" -gt 0 ]; then
  status=0
  "$dispatch" production-hour --baseline-from "$baseline_from" --baseline-to "$baseline_to" --baseline "$out/baseline.json" \
    --roll "$roll" --pod-prefix "$CAUSE_PATHS_POD_PREFIX" --container "$CAUSE_PATHS_CONTAINER" "${event_args[@]}" "${hour_args[@]}" --format json >"$out/load.json" || status=$?
fi
case "$status" in
  0) ;;
  1)
    echo "cause-paths-production: PENDING: no hour within 7 days of the roll at $roll qualifies (load.json)" >&2
    exit 3
    ;;
  3)
    echo "cause-paths-production: PENDING: no hour after the roll at $roll qualifies yet; the next ends at $end. Run this again then." >&2
    exit 3
    ;;
  *) die "production-hour exited $status" ;;
esac
chosen_end=$(stamp "$chosen + 1 hour")
echo "cause-paths-production: the first qualifying hour is $chosen"

# 4. The hour's export: every line of the container, with 5 s on each side.
read_logs "$out/export.json" "$(stamp "$chosen - 5 seconds")" "$(stamp "$chosen_end + 5 seconds")" "$container_filter"

# 5. Every process that served or stopped in the hour.
status=0
"$dispatch" serving-processes --from "$chosen" --to "$chosen_end" --pod-prefix "$CAUSE_PATHS_POD_PREFIX" --container "$CAUSE_PATHS_CONTAINER" "${event_args[@]}" \
  --format json "$out/export.json" >"$out/processes.json" || status=$?
[ "$status" -le 1 ] || die "serving-processes exited $status"

# 6. Query Insights' per-statement latencies over the hour, one file per page of Cloud
# Monitoring's projects.timeSeries.list, aligned to one DELTA point per series for the hour: the
# metric is CUMULATIVE, so an unaligned point counts every call since its series began. The token
# goes to curl on a file descriptor, never in an argument.
token=$(gcloud auth print-access-token) || die "gcloud auth print-access-token failed"
insight_args=()
page_token=''
page=0
while :; do
  page=$((page + 1))
  file=$out/insights-$page.json
  page_args=()
  if [ -n "$page_token" ]; then
    # The page's cursor goes to curl from a file kept with the evidence, never as an argument.
    cursor_file=$out/insights-$page.cursor
    printf '%s' "$page_token" >"$cursor_file"
    page_args=(--data-urlencode "pageToken@$cursor_file")
  fi
  curl -fsS --max-time 120 -G "https://monitoring.googleapis.com/v3/projects/$project/timeSeries" \
    -H @<(printf 'Authorization: Bearer %s\n' "$token") \
    --data-urlencode "filter=metric.type=\"cloudsql.googleapis.com/database/postgresql/insights/perquery/latencies\" AND resource.labels.resource_id=\"$CAUSE_PATHS_SQL_INSTANCE\"" \
    --data-urlencode "interval.startTime=$chosen" --data-urlencode "interval.endTime=$chosen_end" \
    --data-urlencode "aggregation.alignmentPeriod=3600s" --data-urlencode "aggregation.perSeriesAligner=ALIGN_DELTA" \
    --data-urlencode "pageSize=1000" "${page_args[@]}" >"$file" ||
    die "the Query Insights read failed"
  insight_args+=(--insights "$file")
  page_token=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("nextPageToken", ""))' "$file")
  [ -n "$page_token" ] || break
done
unset token

# 7. The judge, in JSON and in text.
judge=("$dispatch" cause-paths --from "$chosen" --to "$chosen_end" --processes "$out/processes.json"
  --healthz "$out/healthz.json" --merge "$CAUSE_PATHS_MERGE" --repo "$root" --load "$out/load.json" "${insight_args[@]}")
status=0
"${judge[@]}" --format json --text "$out/report.txt" "$out/export.json" >"$out/report.json" || status=$?
[ "$status" -le 1 ] || die "cause-paths exited $status"
cat "$out/report.txt"
exit "$status"
