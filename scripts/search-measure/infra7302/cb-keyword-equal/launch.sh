#!/usr/bin/env bash
# Submits cb-keyword-equal's Job (job.sh). With --dry-run it renders the Job and submits nothing. With
# --smoke it runs the same steps on a small database that the head's cmd/dispatch-seed builds in the
# Job's own PostgreSQL, over the made-up shapes of smoke-sample.jsonl, and judges them as a full run.
#   MEASURE_REF    the pushed measurement commit that holds this directory
#   HEAD_REF       the pushed search head
#   BASE_REF       the commit of main that the head merged: git merge-base "$HEAD_REF" origin/main
#   RUNNER_SHA256  the SHA-256 of the deployment runner that was reviewed
#   KEYWORD_SAMPLE, KEYWORD_SAMPLE_SHA256
#                  without --smoke: the sample file that shapes.py wrote, and its SHA-256. It goes
#                  to the Job in its command (replace.py pack), so nothing has to be stored first.
#   ADDED_ISSUES   on or off, the deployment's DISPATCH_SEARCH_ADDED_ISSUES; off where it is not set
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
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the pushed search head}" "${BASE_REF:?Set the commit of main that the head merged}"
: "${RUNNER_SHA256:?Set the SHA-256 of the reviewed runner}"
for ref in "$MEASURE_REF" "$HEAD_REF" "$BASE_REF"; do
	[[ $ref =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit %q\n' "$ref" >&2; exit 64; }
done
added=${ADDED_ISSUES:-off}
[[ $added == on || $added == off ]] || { printf 'ADDED_ISSUES is on or off, not %q\n' "$added" >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "$RUNNER_SHA256" ]] || { printf 'the deployment runner changed; review it first\n' >&2; exit 2; }

# With autovacuum off nothing changes the planner's statistics between two passes.
settings=(--postgres-setting jit=off --postgres-setting autovacuum=off)
if [[ -n $smoke ]]; then
	name=cb-keyword-equal-smoke given="SEED_SMOKE=1 "
	envelope=(--cpus 8 --mem 16Gi --work-disk 48Gi --postgres-cpus 2 --postgres-mem 4Gi --postgres-data-disk 16Gi
		--postgres-setting shared_buffers=512MB --postgres-setting effective_cache_size=2GB
		--postgres-setting maintenance_work_mem=256MB --postgres-setting max_wal_size=2GB
		--deadline 7200 --expect-secs 3600)
else
	: "${KEYWORD_SAMPLE:?Set the sample file}" "${KEYWORD_SAMPLE_SHA256:?Set the SHA-256 of the sample file}"
	packed=$(python3 -B "$here/replace.py" pack "$KEYWORD_SAMPLE" "$KEYWORD_SAMPLE_SHA256") || exit 2
	name=cb-keyword-equal given="KEYWORD_EQUAL_SAMPLE_SHA256=$KEYWORD_SAMPLE_SHA256 KEYWORD_EQUAL_SAMPLE=$packed "
	envelope=(--cpus 8 --mem 16Gi --work-disk 64Gi --postgres-cpus 4 --postgres-mem 16Gi --postgres-data-disk 96Gi
		--postgres-setting shared_buffers=4GB --postgres-setting effective_cache_size=12GB
		--postgres-setting maintenance_work_mem=1GB --postgres-setting max_wal_size=8GB
		--store-key infra7302-expert-press-scale1-20261219
		--deadline 28800 --expect-secs 14400)
fi
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot --request-limits \
	--owner engineering --project infra \
	"${envelope[@]}" "${settings[@]}" --artifacts /work/out \
	--title "INFRA-7302 $name at ${HEAD_REF:0:12}" \
	--out "$here/remote-$name-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "${given}KEYWORD_EQUAL_ADDED_ISSUES=$added BASE_REF=$BASE_REF bash scripts/search-measure/infra7302/cb-keyword-equal/job.sh"
