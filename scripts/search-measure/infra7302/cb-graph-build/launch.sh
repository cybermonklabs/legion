#!/usr/bin/env bash
# Submits cb-graph-build part (4)'s seed measurement Job (job.sh). With --dry-run it renders the Job
# and submits nothing.
#   MEASURE_REF  the pushed legion/INFRA-7302-measure commit: eb7fdeac's tree plus these harnesses
#   HEAD_REF     the pushed search head it measures
# The budget lets two builds of one worker each run at once (4 CPUs, each build 1 + 1). Its memory
# keeps the builds' parallel segments together under the PostgreSQL sidecar's /dev/shm, a 1Gi
# memory-backed volume the runner does not size: a parallel HNSW build takes a shared memory segment
# of its maintenance_work_mem, and the builds together hold at most the budget.
set -uo pipefail
dry=()
case "${1:-}" in
--dry-run) dry=(--dry-run) ;;
"") ;;
*) printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:?set it to the deployment runner}
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the pushed search head}"
memory=${GRAPH_MEMORY:-900MB} cpus=${GRAPH_CPUS:-4} workers=${GRAPH_WORKERS:-1}
for ref in "$MEASURE_REF" "$HEAD_REF"; do
	[[ $ref =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit %q\n' "$ref" >&2; exit 64; }
done
[[ $memory =~ ^[0-9]+(MB|GB)$ && $cpus =~ ^[0-9]+$ && $workers =~ ^[0-9]+$ ]] || { printf 'malformed budget\n' >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == bfc09524c2e90459f3728454dd89fb418de49cd51a8a27759397af07434e530c ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot --request-limits \
	--cpus 4 --mem 8Gi --work-disk 64Gi \
	--postgres-cpus 6 --postgres-mem 16Gi --postgres-data-disk 160Gi \
	--postgres-setting shared_buffers=4GB --postgres-setting effective_cache_size=12GB \
	--postgres-setting max_wal_size=8GB --postgres-setting jit=off \
	--store-key infra7302-expert-press-scale1-20261219 --artifacts /work/out \
	--deadline 43200 --expect-secs 28800 \
	--title "INFRA-7302 cb-graph-build (4) at ${HEAD_REF:0:12}" \
	--out "$here/remote-cb-graph-build-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "DISPATCH_MEANING_GRAPH_BUILD_MEMORY=$memory DISPATCH_MEANING_GRAPH_BUILD_CPUS=$cpus DISPATCH_MEANING_GRAPH_BUILD_WORKERS=$workers bash scripts/search-measure/infra7302/cb-graph-build/job.sh"
