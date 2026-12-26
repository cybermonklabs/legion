#!/usr/bin/env bash
# Submits the Job of scratch run S2 (cb-degraded) at the search head. MEASURE_REF is the commit of
# legion/INFRA-7302-measure that holds this directory: eb7fdeac's tree, which gives the runner its
# PostgreSQL sidecar, plus scripts/search-measure/infra7302/ alone. HEAD_REF is the search head.
# INFRA7302_S2_SCALE is 1x (default) or smoke. With --dry-run it renders the Job and submits
# nothing; a dry run may name eb7fdeac itself as MEASURE_REF.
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
part=scripts/search-measure/infra7302/cb-degraded/s2
files=(job.sh testdata/infra7302_trace_test.go testdata/infra7302_s2_test.go s1-citation.md controls/pass-drops-project.patch)
scale=${INFRA7302_S2_SCALE:-1x}
: "${MEASURE_REF:?Set the legion/INFRA-7302-measure commit that holds $part}"
: "${HEAD_REF:?Set the pushed search head}"
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ ]] || { echo 'malformed refs' >&2; exit 64; }
case $scale in
1x) sizes=(--cpus 8 --mem 24Gi --postgres-cpus 4 --postgres-mem 16Gi --postgres-data-disk 96Gi --work-disk 64Gi --deadline 21600 --expect-secs 9000) ;;
smoke) sizes=(--cpus 8 --mem 24Gi --postgres-cpus 2 --postgres-mem 8Gi --postgres-data-disk 16Gi --work-disk 64Gi --deadline 7200 --expect-secs 3000) ;;
*) echo "INFRA7302_S2_SCALE=$scale names no scale" >&2; exit 64 ;;
esac
# The runner this Job was dry-run with; a changed runner is read again before RUNNER_SHA256 names it.
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
	{ echo 'the deployment runner changed; review it first' >&2; exit 2; }
for ref in "$MEASURE_REF" "$HEAD_REF"; do
	git -C "$repo" cat-file -e "$ref^{commit}" 2>/dev/null || { echo "fetch $ref into $repo first" >&2; exit 2; }
done
outside=$(git -C "$repo" diff --name-only "$base" "$MEASURE_REF" | grep -v '^scripts/search-measure/infra7302/')
[[ -z $outside ]] || { printf 'MEASURE_REF changes more than scripts/search-measure/infra7302/:\n%s\n' "$outside" >&2; exit 2; }
if ((${#dry[@]} == 0)); then
	for file in "${files[@]}"; do
		[[ $(git -C "$repo" show "$MEASURE_REF:$part/$file" 2>/dev/null | sha256sum) == "$(sha256sum <"$here/$file")" ]] ||
			{ echo "MEASURE_REF's $part/$file is not this directory's" >&2; exit 2; }
	done
fi
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot "${sizes[@]}" \
	--owner engineering --project infra \
	--artifacts /work/out \
	--title "INFRA-7302 cb-degraded S2 ($scale) at ${HEAD_REF:0:12}" \
	--out "$here/s2-$scale-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "INFRA7302_S2_SCALE=$scale bash $part/job.sh"
