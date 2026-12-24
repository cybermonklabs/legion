#!/usr/bin/env bash
# Submits the compile Job of INFRA-7302's measurement harnesses (vet.sh) against the search head.
# MEASURE_REF is the commit of legion/INFRA-7302-measure that holds scripts/search-measure/infra7302/
# (eb7fdeac's tree plus that directory alone); HEAD_REF is the search head. VET_SETS, where set,
# names the sets vet.sh vets. With --dry-run it renders the Job and submits nothing; a dry run may
# name eb7fdeac itself as MEASURE_REF.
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
: "${MEASURE_REF:?Set the legion/INFRA-7302-measure commit that holds $root}"
: "${HEAD_REF:?Set the pushed search head}"
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ ]] || { echo 'malformed refs' >&2; exit 64; }
words='^[a-z0-9/ -]*$'
[[ ${VET_SETS:-} =~ $words ]] || { echo 'VET_SETS holds a word no set has' >&2; exit 64; }
# The runner this Job was dry-run with; a changed runner is read again before RUNNER_SHA256 names it.
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-bfc09524c2e90459f3728454dd89fb418de49cd51a8a27759397af07434e530c}" ]] ||
	{ echo 'the deployment runner changed; review it first' >&2; exit 2; }
for ref in "$MEASURE_REF" "$HEAD_REF"; do
	git -C "$repo" cat-file -e "$ref^{commit}" 2>/dev/null || { echo "fetch $ref into $repo first" >&2; exit 2; }
done
outside=$(git -C "$repo" diff --name-only "$base" "$MEASURE_REF" | grep -v "^$root/")
[[ -z $outside ]] || { printf 'MEASURE_REF changes more than %s/:\n%s\n' "$root" "$outside" >&2; exit 2; }
if ((${#dry[@]} == 0)); then
	[[ $(git -C "$repo" show "$MEASURE_REF:$root/compile/vet.sh" 2>/dev/null | sha256sum) == "$(sha256sum <"$here/vet.sh")" ]] ||
		{ echo "MEASURE_REF's $root/compile/vet.sh is not this directory's" >&2; exit 2; }
fi
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot \
	--cpus 8 --mem 16Gi --postgres-cpus 1 --postgres-mem 3Gi --postgres-data-disk 4Gi --work-disk 48Gi \
	--deadline 5400 --expect-secs 2700 \
	--owner engineering --project infra \
	--artifacts /work/out \
	--title "INFRA-7302 measurement harnesses vetted at ${HEAD_REF:0:12}" \
	--out "$here/compile-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "VET_SETS='${VET_SETS:-}' bash $root/compile/vet.sh"
