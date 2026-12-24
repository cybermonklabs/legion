#!/usr/bin/env bash
# Submits cb-word-index's seed measurement Job (job.sh). With --dry-run it renders the Job and
# submits nothing.
#   MEASURE_REF  the pushed legion/INFRA-7302-measure commit: eb7fdeac's tree plus these harnesses
#   HEAD_REF     the pushed search head it measures
#   BASE_REF     the search pull request's merge base with main: git merge-base "$HEAD_REF" origin/main
set -uo pipefail
dry=()
case "${1:-}" in
--dry-run) dry=(--dry-run) ;;
"") ;;
*) printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:?set it to the deployment runner}
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the pushed search head}" "${BASE_REF:?Set the merge base of the head with main}"
for ref in "$MEASURE_REF" "$HEAD_REF" "$BASE_REF"; do
	[[ $ref =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit %q\n' "$ref" >&2; exit 64; }
done
[[ $(sha256sum "$runner" | cut -d' ' -f1) == bfc09524c2e90459f3728454dd89fb418de49cd51a8a27759397af07434e530c ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot --request-limits \
	--cpus 8 --mem 16Gi --work-disk 64Gi \
	--postgres-cpus 4 --postgres-mem 16Gi --postgres-data-disk 96Gi \
	--postgres-setting shared_buffers=4GB --postgres-setting effective_cache_size=12GB \
	--postgres-setting maintenance_work_mem=1GB --postgres-setting max_wal_size=8GB --postgres-setting jit=off \
	--store-key infra7302-expert-press-scale1-20261219 --artifacts /work/out \
	--deadline 28800 --expect-secs 18000 \
	--title "INFRA-7302 cb-word-index at ${HEAD_REF:0:12}" \
	--out "$here/remote-cb-word-index-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "BASE_REF=$BASE_REF bash scripts/search-measure/infra7302/cb-word-index/job.sh"
