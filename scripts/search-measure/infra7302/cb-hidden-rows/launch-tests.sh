#!/usr/bin/env bash
set -uo pipefail
dry=()
case "${1:-}" in
  --dry-run) dry=(--dry-run) ;;
  "") ;;
  *) printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
runner=${LEGION_REMOTE_TEST:?the pod names the remote runner in LEGION_REMOTE_TEST}
: "${MEASURE_REF:?Set the pushed commit of legion/INFRA-7302-measure that holds this directory}"
: "${HEAD_REF:?Set the search pull request head}"
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ ]] || { printf 'MEASURE_REF and HEAD_REF are 40-hex commits\n' >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-a5bf66eefa30a6d55ccea93bbc28fed5039d6d3abc23b3ac9174f60561c533f5}" ]] ||
  { printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
# A Bazel action that gets a network namespace of its own fails under gVisor, so the class is
# native; Bazel may plan for three quarters of the container's 48 GiB (run.sh's second argument).
exec bash "$runner" "${dry[@]}" \
  --ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
  --class build-nosandbox --one-shot \
  --owner engineering --project infra \
  --cpus 16 --mem 48Gi --work-disk 128Gi \
  --postgres-cpus 1 --postgres-mem 2Gi --postgres-data-disk 2Gi \
  --deadline 21600 --expect-secs 11700 \
  --artifacts /work/out/cb-hidden-rows \
  --title "cb-hidden-rows tests at ${HEAD_REF:0:12}" \
  --out "${TMPDIR:-/tmp}/cb-hidden-rows-tests-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
  --script scripts/search-measure/infra7302/cb-totals/run.sh "$HEAD_REF" 36864 \
  scripts/search-measure/infra7302/cb-hidden-rows/tests-names.txt scripts/search-measure/infra7302/cb-hidden-rows/tests-controls.tsv
