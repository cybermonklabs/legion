#!/usr/bin/env bash
# Submits one of cb-create-steps' two seed measurement Jobs (job.sh): walk-timing or backlog. With
# --dry-run it renders the Job and submits nothing. With --smoke it submits the same Job on a small
# database that the head's cmd/dispatch-seed builds in the pod (seed/common.sh, seed_small), in a
# small envelope and a deadline of minutes, which a full run waits on.
#   MEASURE_REF    the pushed legion/INFRA-7302-measure commit: eb7fdeac's tree plus these harnesses
#   HEAD_REF       the pushed search head it measures
#   LARGEST_QUEUE  optional, backlog only: the most rows search_items_queue held, sampled each second,
#                  in cb-keyword-upkeep's run at multiple 10; the backlog's bar is then ten times it
#                  where that passes 45,000 rows
# Every commit time both Jobs read is a commit stamp's line (migration 20261224201702): the walk's
# lag and the backlog's near-copy commits alike, so neither sets track_commit_timestamp. The
# walk-timing Job's stamps' cost arm reads every session's COMMIT from pg_stat_statements, which the
# server preloads beside pg_textsearch (naming the list replaces the image's own).
set -uo pipefail
part=${1:-}
shift
dry=() smoke=""
for arg in "$@"; do
	case $arg in
	--dry-run) dry=(--dry-run) ;;
	--smoke) smoke=1 ;;
	*) part="" ;;
	esac
done
case $part in
walk-timing)
	deadline=32400 expect=21600
	settings=(--postgres-setting shared_preload_libraries=pg_stat_statements,pg_textsearch)
	;;
backlog)
	deadline=43200 expect=28800
	settings=()
	;;
*) printf 'usage: %s walk-timing|backlog [--smoke] [--dry-run]\n' "$0" >&2; exit 64 ;;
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
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
if [[ -n $smoke ]]; then
	name=cb-create-steps-$part-smoke
	envelope=(--cpus 4 --mem 16Gi --work-disk 32Gi --postgres-cpus 2 --postgres-mem 4Gi --postgres-data-disk 16Gi
		--postgres-setting shared_buffers=512MB --postgres-setting effective_cache_size=2GB
		--postgres-setting maintenance_work_mem=256MB --postgres-setting max_wal_size=2GB --postgres-setting jit=off
		"${settings[@]}" --deadline 3600 --expect-secs 2100)
else
	name=cb-create-steps-$part
	envelope=(--cpus 8 --mem 16Gi --work-disk 64Gi --postgres-cpus 4 --postgres-mem 16Gi --postgres-data-disk 96Gi
		--postgres-setting shared_buffers=4GB --postgres-setting effective_cache_size=12GB
		--postgres-setting maintenance_work_mem=1GB --postgres-setting max_wal_size=8GB --postgres-setting jit=off
		"${settings[@]}" --store-key infra7302-expert-press-scale1-20261219
		--deadline "$deadline" --expect-secs "$expect")
fi
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot --request-limits \
	--owner engineering --project infra \
	"${envelope[@]}" --artifacts /work/out \
	--title "INFRA-7302 $name at ${HEAD_REF:0:12}" \
	--out "$here/remote-$name-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "${smoke:+SEED_SMOKE=1 }${largest}bash scripts/search-measure/infra7302/cb-create-steps/job.sh $part"
