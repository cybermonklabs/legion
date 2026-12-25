#!/usr/bin/env bash
# Submits the cb-architecture-notes Job; with --dry-run it renders the Job and submits nothing.
#
#   MEASURE_REF=<pushed commit that holds this directory> HEAD_REF=<the search head> \
#     [MAIN_REF=<the main to merge into, else origin's main as the Job fetches it>] launch.sh [--dry-run]
#
# The Job runs run.sh at MEASURE_REF with the head checked out by --second-ref; run.sh merges the
# head into main itself. Its logs and summary.md are stored as the run's artifacts.tar.gz.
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
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ && (-z ${MAIN_REF:-} || $MAIN_REF =~ ^[0-9a-f]{40}$) ]] ||
  { printf 'MEASURE_REF, HEAD_REF and MAIN_REF are 40-hex commits\n' >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
  { printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
exec bash "$runner" "${dry[@]}" \
  --ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
  --class build-nosandbox --one-shot \
  --cpus 8 --mem 8Gi --work-disk 32Gi \
  --postgres-cpus 1 --postgres-mem 2Gi --postgres-data-disk 2Gi \
  --deadline 3600 --expect-secs 1800 \
  --artifacts /work/out/cb-architecture-notes \
  --title "cb-architecture-notes at ${HEAD_REF:0:12}" \
  --out "${TMPDIR:-/tmp}/cb-architecture-notes-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
  --script scripts/search-measure/infra7302/cb-architecture-notes/run.sh "$HEAD_REF" ${MAIN_REF:+"$MAIN_REF"}
