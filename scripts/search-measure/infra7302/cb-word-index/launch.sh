#!/usr/bin/env bash
# Submits cb-word-index's seed measurement Job (job.sh). With --dry-run it renders the Job and
# submits nothing. With --smoke it submits the same Job on a small database that the head's
# cmd/dispatch-seed builds in the pod (seed/common.sh, seed_small), in a small envelope and a deadline
# of minutes, which a full run waits on. With --probe it submits the probe of the drift between the
# phases' windows instead (job.sh, INFRA7302_WI_PROBE=gin3): the head's gin (search) phase three
# times with the readings around each, in the same envelope with a deadline for three head phases.
#   MEASURE_REF  the pushed legion/INFRA-7302-measure commit: eb7fdeac's tree plus these harnesses
#   HEAD_REF     the pushed search head it measures
#   BASE_REF     the search pull request's merge base with main: git merge-base "$HEAD_REF" origin/main
set -uo pipefail
dry=() smoke="" probe=""
for arg in "$@"; do
	case $arg in
	--dry-run) dry=(--dry-run) ;;
	--smoke) smoke=1 ;;
	--probe) probe=1 ;;
	*) printf 'usage: %s [--smoke] [--probe] [--dry-run]\n' "$0" >&2; exit 64 ;;
	esac
done
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:?set it to the deployment runner}
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the pushed search head}" "${BASE_REF:?Set the merge base of the head with main}"
for ref in "$MEASURE_REF" "$HEAD_REF" "$BASE_REF"; do
	[[ $ref =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit %q\n' "$ref" >&2; exit 64; }
done
runner_sha256=$(sha256sum "$runner" | cut -d' ' -f1)
[[ $runner_sha256 == "${RUNNER_SHA256:-f137c29d3632946d20bc0fa25a41b6c7988156e3ae95960e42ca2b076fb2b78c}" ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
if [[ -n $smoke ]]; then
	name=cb-word-index-smoke
	envelope=(--cpus 4 --mem 16Gi --work-disk 32Gi --postgres-cpus 2 --postgres-mem 4Gi --postgres-data-disk 16Gi
		--postgres-setting shared_buffers=512MB --postgres-setting effective_cache_size=2GB
		--postgres-setting maintenance_work_mem=256MB --postgres-setting max_wal_size=2GB --postgres-setting jit=off
		--deadline 7200 --expect-secs 3600)
else
	name=cb-word-index
	envelope=(--cpus 8 --mem 16Gi --work-disk 64Gi --postgres-cpus 4 --postgres-mem 16Gi --postgres-data-disk 96Gi
		--postgres-setting shared_buffers=4GB --postgres-setting effective_cache_size=12GB
		--postgres-setting maintenance_work_mem=1GB --postgres-setting max_wal_size=8GB --postgres-setting jit=off
		--store-key infra7302-expert-press-scale1-20261219)
	if [[ -n $probe ]]; then
		envelope+=(--deadline 10800 --expect-secs 4200)
	else
		envelope+=(--deadline 28800 --expect-secs 18000)
	fi
fi
name+=${probe:+-probe}
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot --request-limits \
	--owner engineering --project infra \
	"${envelope[@]}" --artifacts /work/out \
	--title "INFRA-7302 $name at ${HEAD_REF:0:12}" \
	--out "$here/remote-$name-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "${smoke:+SEED_SMOKE=1 }${probe:+INFRA7302_WI_PROBE=gin3 INFRA7302_RUNNER_SHA256=$runner_sha256 }BASE_REF=$BASE_REF bash scripts/search-measure/infra7302/cb-word-index/job.sh"
