#!/usr/bin/env bash
set -uo pipefail
usage='usage: launch.sh <prewarm|cold|refresh|writes|asof> [--dry-run]'
(( $# >= 1 && $# <= 2 )) && [[ $# == 1 || $2 == --dry-run ]] ||
  { printf '%s\n' "$usage" >&2; exit 64; }
group=$1
case $group in
  prewarm|cold|refresh|writes|asof) ;;
  *) printf '%s\n' "$usage" >&2; exit 64 ;;
esac
dry=()
[[ ${2:-} != --dry-run ]] || dry=(--dry-run)
name=cb-final-behaviors-$group
inputs=scripts/search-measure/infra7302/cb-final-behaviors/groups/$name
runner=${LEGION_REMOTE_TEST:?Set the deployment runner path}
: "${RUNNER_SHA256:?Set the explicitly reviewed deployment runner digest}"
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the exact search head}"
: "${EXPECT_SECS:?Set forecast seconds from the spend-log proposal}"
[[ $RUNNER_SHA256 =~ ^[0-9a-f]{64}$ && $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ && $EXPECT_SECS =~ ^[1-9][0-9]*$ ]] || { printf 'invalid runner digest, commit or forecast\n' >&2; exit 64; }
((EXPECT_SECS <= 21600)) || { printf 'forecast exceeds the 21600-second deadline\n' >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "$RUNNER_SHA256" ]] || { printf 'deployment runner differs from the reviewed digest\n' >&2; exit 2; }
exec bash "$runner" "${dry[@]}" \
  --ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
  --class build-nosandbox --one-shot \
  --owner engineering --project infra \
  --cpus 16 --mem 48Gi --work-disk 128Gi \
  --postgres-cpus 1 --postgres-mem 2Gi --postgres-data-disk 2Gi \
  --deadline 21600 --expect-secs "$EXPECT_SECS" \
  --artifacts "/work/out/$name" \
  --title "$name at ${HEAD_REF:0:12}" \
  --out "${TMPDIR:-/tmp}/$name-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
  --script scripts/search-measure/infra7302/cb-totals/run.sh "$HEAD_REF" 36864 \
  "$inputs/names.txt" \
  "$inputs/controls.tsv"
