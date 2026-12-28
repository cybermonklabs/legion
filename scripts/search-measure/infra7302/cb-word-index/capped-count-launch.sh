#!/usr/bin/env bash
# Submits cb-word-index's kept test, TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout, by
# name at the head, as cb-totals runs its tests: cb-totals/run.sh with capped-count-names.txt, which
# runs bazel test with --config=ci and the test named in -test.run on every shard target of the API
# package's race binary, and holds the test's own --- PASS line to the target its shard falls to.
# With --dry-run it renders the Job and submits nothing.
#
#   MEASURE_REF=<pushed commit that holds this directory and cb-totals/> HEAD_REF=<the search head> \
#     capped-count-launch.sh [--dry-run]
set -uo pipefail
dry=()
case "${1:-}" in
--dry-run) dry=(--dry-run) ;;
"") ;;
*) printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:?the pod names the remote runner in LEGION_REMOTE_TEST}
: "${MEASURE_REF:?Set the pushed commit of legion/INFRA-7302-measure that holds this directory}"
: "${HEAD_REF:?Set the pushed search head}"
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ ]] || { printf 'MEASURE_REF and HEAD_REF are 40-hex commits\n' >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
# A Bazel action that gets a network namespace of its own fails under gVisor, so the class is
# native; Bazel may plan for three quarters of the container's 48 GiB (run.sh's second argument).
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot \
	--cpus 16 --mem 48Gi --work-disk 128Gi \
	--postgres-cpus 1 --postgres-mem 2Gi --postgres-data-disk 2Gi \
	--deadline 3600 --expect-secs 900 \
	--artifacts /work/out/cb-word-index \
	--title "INFRA-7302 cb-word-index capped count test at ${HEAD_REF:0:12}" \
	--out "$here/remote-capped-count-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--script scripts/search-measure/infra7302/cb-totals/run.sh "$HEAD_REF" 36864 \
	scripts/search-measure/infra7302/cb-word-index/capped-count-names.txt
