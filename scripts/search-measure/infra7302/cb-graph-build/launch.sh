#!/usr/bin/env bash
# Submits cb-graph-build part (4)'s seed measurement Job (job.sh). With --dry-run it renders the Job
# and submits nothing. With --smoke it submits the same Job on a small database that the head's
# cmd/dispatch-seed builds in the pod (seed/common.sh, seed_small), in a small envelope and a deadline
# of minutes, which a full run waits on.
#   MEASURE_REF  the pushed legion/INFRA-7302-measure commit: eb7fdeac's tree plus these harnesses
#   HEAD_REF     the pushed search head it measures
# The budget lets two builds of one worker each run at once (4 CPUs, each build 1 + 1). Its memory
# keeps the builds' parallel segments together under the PostgreSQL sidecar's /dev/shm, a 1Gi
# memory-backed volume the runner does not size: a parallel HNSW build takes a shared memory segment
# of its maintenance_work_mem, and the builds together hold at most the budget. A smoke's graphs each
# need the least a build gets, 64MB, so its budget is two of them.
set -uo pipefail
dry=() smoke=""
for arg in "$@"; do
	case $arg in
	--dry-run) dry=(--dry-run) ;;
	--smoke) smoke=1 ;;
	*) printf 'usage: %s [--smoke] [--dry-run]\n' "$0" >&2; exit 64 ;;
	esac
done
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:?set it to the deployment runner}
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the pushed search head}"
memory=${GRAPH_MEMORY:-${smoke:+128MB}} cpus=${GRAPH_CPUS:-4} workers=${GRAPH_WORKERS:-1}
memory=${memory:-900MB}
for ref in "$MEASURE_REF" "$HEAD_REF"; do
	[[ $ref =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit %q\n' "$ref" >&2; exit 64; }
done
[[ $memory =~ ^[0-9]+(MB|GB)$ && $cpus =~ ^[0-9]+$ && $workers =~ ^[0-9]+$ ]] || { printf 'malformed budget\n' >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
if [[ -n $smoke ]]; then
	name=cb-graph-build-smoke
	envelope=(--cpus 4 --mem 8Gi --work-disk 32Gi --postgres-cpus 4 --postgres-mem 4Gi --postgres-data-disk 16Gi
		--postgres-setting shared_buffers=512MB --postgres-setting effective_cache_size=2GB
		--postgres-setting max_wal_size=2GB --postgres-setting jit=off
		--deadline 3600 --expect-secs 1500)
else
	name=cb-graph-build
	envelope=(--cpus 4 --mem 8Gi --work-disk 64Gi --postgres-cpus 6 --postgres-mem 16Gi --postgres-data-disk 160Gi
		--postgres-setting shared_buffers=4GB --postgres-setting effective_cache_size=12GB
		--postgres-setting max_wal_size=8GB --postgres-setting jit=off
		--store-key infra7302-expert-press-scale1-20261219
		--deadline 43200 --expect-secs 28800)
fi
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot --request-limits \
	"${envelope[@]}" --artifacts /work/out \
	--title "INFRA-7302 $name (4) at ${HEAD_REF:0:12}" \
	--out "$here/remote-$name-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "${smoke:+SEED_SMOKE=1 }DISPATCH_MEANING_GRAPH_BUILD_MEMORY=$memory DISPATCH_MEANING_GRAPH_BUILD_CPUS=$cpus DISPATCH_MEANING_GRAPH_BUILD_WORKERS=$workers bash scripts/search-measure/infra7302/cb-graph-build/job.sh"
