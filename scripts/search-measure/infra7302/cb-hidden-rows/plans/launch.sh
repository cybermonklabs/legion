#!/usr/bin/env bash
# Submits the Job of cb-hidden-rows' plan reading at the search head. MEASURE_REF is the commit of
# legion/INFRA-7302-measure that holds this directory and cb-degraded/s2: eb7fdeac's tree, which
# gives the runner its PostgreSQL sidecar, plus scripts/search-measure/infra7302/ alone. HEAD_REF
# is the search head. With --dry-run it renders the Job and submits nothing; a dry run may name
# eb7fdeac itself as MEASURE_REF.
set -uo pipefail
dry=()
case "${1:-}" in
--dry-run) dry=(--dry-run) ;;
"") ;;
*) printf 'usage: MEASURE_REF=<commit> HEAD_REF=<commit> %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:-/opt/legion-remote-test/legion-remote-test.sh}
repo=${LEGION_REPO:-/legion/repos/github.com/cybermonklabs/legion}
base=eb7fdeac8157439aba0825586d178b18c4ef5c58
root=scripts/search-measure/infra7302
files=(cb-hidden-rows/plans/launch.sh cb-hidden-rows/plans/job.sh cb-hidden-rows/plans/testdata/infra7302_hidden_rows_plans_test.go
	cb-hidden-rows/e-{issue,ask,message,document,comment}.patch
	cb-hidden-rows/plans/controls/e-inline-{issue,ask,message,other-project}.patch
	cb-hidden-rows/plans/controls/e-walk-reads-every-project.patch
	cb-degraded/s2/testdata/infra7302_trace_test.go cb-degraded/s2/controls/pass-drops-project.patch)
: "${MEASURE_REF:?Set the legion/INFRA-7302-measure commit that holds $root/cb-hidden-rows/plans}"
: "${HEAD_REF:?Set the pushed search head}"
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ ]] || { echo 'malformed refs' >&2; exit 64; }
# The runner this Job was dry-run with; a changed runner is read again before RUNNER_SHA256 names it.
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
	{ echo 'the deployment runner changed; review it first' >&2; exit 2; }
for ref in "$MEASURE_REF" "$HEAD_REF"; do
	git -C "$repo" cat-file -e "$ref^{commit}" 2>/dev/null || { echo "fetch $ref into $repo first" >&2; exit 2; }
done
outside=$(git -C "$repo" diff --name-only "$base" "$MEASURE_REF" | grep -v "^$root/")
[[ -z $outside ]] || { printf 'MEASURE_REF changes more than %s/:\n%s\n' "$root" "$outside" >&2; exit 2; }
if ((${#dry[@]} == 0)); then
	for file in "${files[@]}"; do
		[[ $(git -C "$repo" show "$MEASURE_REF:$root/$file" 2>/dev/null | sha256sum) == "$(sha256sum <"$here/../../$file")" ]] ||
			{ echo "MEASURE_REF's $root/$file is not this checkout's" >&2; exit 2; }
	done
fi
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot \
	--cpus 6 --mem 16Gi --postgres-cpus 2 --postgres-mem 8Gi --postgres-data-disk 32Gi --work-disk 48Gi \
	--deadline 18000 --expect-secs 6600 \
	--owner engineering --project infra \
	--artifacts /work/out \
	--title "INFRA-7302 cb-hidden-rows plans at ${HEAD_REF:0:12}" \
	--out "$here/plans-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "bash $root/cb-hidden-rows/plans/job.sh"
