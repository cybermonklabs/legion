#!/usr/bin/env bash
# Submits one of cb-create-steps' two seed measurement Jobs (job.sh): walk-timing or backlog. With
# --dry-run it renders the Job and submits nothing.
#   MEASURE_REF    the pushed legion/INFRA-7302-measure commit: eb7fdeac's tree plus these harnesses
#   HEAD_REF       the pushed search head it measures
#   LARGEST_QUEUE  optional, backlog only: the most rows search_items_queue held, sampled each second,
#                  in cb-keyword-upkeep's run at multiple 10; the backlog's bar is then ten times it
#                  where that passes 45,000 rows
# The walk reads each write's lag from the head's commit stamps, so the walk-timing Job keeps
# track_commit_timestamp off; its stamps' cost arm reads every session's COMMIT from
# pg_stat_statements, which the server preloads beside pg_textsearch (naming the list replaces the
# image's own). The backlog Job reads each near-copy create's commit from track_commit_timestamp, its
# commit after the gate's step, not a lag, so it keeps that setting on.
set -uo pipefail
part=${1:-}
dry=()
case "${2:-}" in
--dry-run) dry=(--dry-run) ;;
"") ;;
*) part="" ;;
esac
case $part in
walk-timing)
	deadline=32400 expect=21600
	settings=(--postgres-setting shared_preload_libraries=pg_stat_statements,pg_textsearch)
	;;
backlog)
	deadline=43200 expect=28800
	settings=(--postgres-setting track_commit_timestamp=on)
	;;
*) printf 'usage: %s walk-timing|backlog [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:?set it to the deployment runner}
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the pushed search head}"
for ref in "$MEASURE_REF" "$HEAD_REF"; do
	[[ $ref =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit %q\n' "$ref" >&2; exit 64; }
done
largest=""
if [[ -n ${LARGEST_QUEUE:-} ]]; then
	[[ $part == backlog && $LARGEST_QUEUE =~ ^[1-9][0-9]*$ ]] || { printf 'LARGEST_QUEUE is for the backlog, a whole number of rows\n' >&2; exit 64; }
	largest="DISPATCH_BENCH_LARGEST_QUEUE=$LARGEST_QUEUE "
fi
[[ $(sha256sum "$runner" | cut -d' ' -f1) == bfc09524c2e90459f3728454dd89fb418de49cd51a8a27759397af07434e530c ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot --request-limits \
	--cpus 8 --mem 16Gi --work-disk 64Gi \
	--postgres-cpus 4 --postgres-mem 16Gi --postgres-data-disk 96Gi \
	--postgres-setting shared_buffers=4GB --postgres-setting effective_cache_size=12GB \
	--postgres-setting maintenance_work_mem=1GB --postgres-setting max_wal_size=8GB --postgres-setting jit=off \
	"${settings[@]}" \
	--store-key infra7302-expert-press-scale1-20261219 --artifacts /work/out \
	--deadline "$deadline" --expect-secs "$expect" \
	--title "INFRA-7302 cb-create-steps $part at ${HEAD_REF:0:12}" \
	--out "$here/remote-cb-create-steps-$part-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "${largest}bash scripts/search-measure/infra7302/cb-create-steps/job.sh $part"
