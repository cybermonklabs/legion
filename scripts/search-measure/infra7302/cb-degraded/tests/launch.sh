#!/usr/bin/env bash
set -uo pipefail
dry=()
case "${1:-}" in
  --dry-run) dry=(--dry-run) ;;
  "") ;;
  *) printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
(($# <= 1)) || { printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64; }
runner=${LEGION_REMOTE_TEST:?Set the reviewed deployment runner}
: "${RUNNER_SHA256:?Set the SHA-256 of the reviewed runner; there is no default pin}"
: "${MEASURE_REF:?Set the pushed measurement commit holding this harness and cb-totals}"
head=cec62c7d00bba768f7f602e178f810bfc998d88e
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $RUNNER_SHA256 =~ ^[0-9a-f]{64}$ && ${HEAD_REF:-$head} == "$head" ]] ||
  { printf 'MEASURE_REF must be a full commit, RUNNER_SHA256 a full digest, and HEAD_REF the pinned search head\n' >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "$RUNNER_SHA256" ]] ||
  { printf 'the deployment runner changed; review it before launch\n' >&2; exit 2; }
# Bazel's separate sandbox namespace needs the native class; the API runner keeps its existing resource limits.
exec bash "$runner" "${dry[@]}" \
  --ref "$MEASURE_REF" --second-ref "$head" \
  --class build-nosandbox --one-shot \
  --owner engineering --project infra \
  --cpus 16 --mem 48Gi --work-disk 128Gi \
  --postgres-cpus 1 --postgres-mem 2Gi --postgres-data-disk 2Gi \
  --deadline 21600 --expect-secs 11700 \
  --artifacts /work/out/tests \
  --title "cb-degraded behavior tests at ${head:0:12}" \
  --out "${TMPDIR:-/tmp}/cb-degraded-tests-${head:0:12}${dry:+-dry-run}.log" \
  --script scripts/search-measure/infra7302/cb-degraded/tests/run.sh "$head" 36864
