#!/usr/bin/env bash
# own-table.sh RUN FROM TO OUT: do the replay's answers have production's sizes? Three shares and a verdict for the minutes FROM to TO (UTC, 2027-01-06T12:20:00).
#
# RUN is the run's Job (then CONTEXT and NS name its cluster and namespace), or a folder with the servers' logs of one step (final-metrics-*.log, packed or not).
# A Job's logs are read through its pod's container "cluster", under WORK (/tmp/dispatch-loadtest-cluster) in steps/STEP (shape). The Job must still run; it is only read.
# OUT is a folder for route-answers.json and table.md. Both hold names of routes, sizes, times and counts, and nothing that a user wrote.
#
# MIX and ITEMS are the two files that the run itself was given: the load's file (loadgen mix-agents, or the day's mix) and the items file of the same hour (--mix-items).
# ITEMS must count each answer as it was sent (its no_gzip.as_sent is true), and the run's program must send each route's share without gzip. Otherwise the verdict is UNREAD.
# GROWS="GET /api/v1/agents=FACTOR" measures a route against FACTOR times production's size, where its answer grows with the run's own size. Several: one in each line.
#
#   MIX=mix.json ITEMS=items.json.gz CONTEXT=... NS=... own-table.sh my-run 2027-01-06T12:20:00 2027-01-06T12:30:00 out
#
# A ROUTE IS OFF if the median size of its answers is under half or over twice production's. The three shares are those of the routes that are off:
#   1. of the run's requests
#   2. of the run's database time: the sum of db_ms in the servers' request lines, waits included
#   3. of production's database time: the route's requests in the hour times the mean db_ms of its requests. A route with answers that are too small takes little time in the
#      run, so the second share can miss it.
# THE VERDICT: COUNTS, all three at most 10 %. DECIDE, one over 10 % and none over 20 %: the hour can begin, and a person decides afterwards whether it counts.
# WAIT, only the third over 20 %: a person decides before the hour begins. NO, the first or the second over 20 %: the hour does not begin. UNREAD: a share or a size is missing.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
[ $# = 4 ] && [ -s "${MIX:-}" ] && [ -s "${ITEMS:-}" ] || { echo "usage: MIX=FILE ITEMS=FILE [GROWS=ROUTE=FACTOR] own-table.sh RUN FROM TO OUT" >&2; exit 2; }
run=$1 from=$2 to=$3 out=$4 step=${STEP:-shape} work=${WORK:-/tmp/dispatch-loadtest-cluster}
mkdir -p "$out" || exit 2

# tar ends with 1 where a log grew while it was read; warm.py says itself whether the requests are there.
logs() {
  if [ -d "$run" ]; then
    (cd "$run" && find . -name 'final-metrics-*' -type f | tar -cf - -T - 2>/dev/null)
    return
  fi
  K() { timeout 240 kubectl --context "${CONTEXT:?the cluster of the Job}" -n "${NS:?the namespace of the Job}" "$@"; }
  local pod
  pod=$(K get pods -l "job-name=$run" -o json | jq -r '[.items[] | select(.status.phase == "Running" and any(.spec.containers[]; .name == "cluster")) | .metadata.name][0] // empty')
  [ -n "$pod" ] || { echo "own-table.sh: the Job $run has no running pod" >&2; return 1; }
  K exec "$pod" -c cluster </dev/null -- sh -c 'cd "$1" && find . -path "*/steps/$2/final-metrics-*.log" | tar -cf - -T - 2>/dev/null' sh "$work" "$step"
}

logs | python3 -I "$here/warm.py" "$out/route-answers.json" - -from "$from" -to "$to"
[ "${PIPESTATUS[1]}" = 0 ] || exit 1
python3 -I "$here/sizes.py" "$MIX" "$out/route-answers.json" "$ITEMS" "${GROWS:-}" >"$out/table.md" || exit 1
sed '/^$/,$d' "$out/table.md"
