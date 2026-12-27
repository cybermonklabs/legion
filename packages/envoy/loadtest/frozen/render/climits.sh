#!/usr/bin/env bash
# render/climits.sh PART: one of the four Jobs of c-limits, c-boot-read and c-v1-same at the frozen
# head, written to $OUT. PART is lv, lb, lh or lc (the limits harness's L-V, L-B, L-H and L-C,
# parts.sh). Each Job restores the base's copy LIMITS_COPY ('<object> <generation> <sha256>', its
# producing run's COPY-STORED line) and runs its part's phases; make-part.sh of the limits harness at
# the commit LIMITS_SCRIPTS (legion/INFRA-7290.limits-copy) makes it from BASE, HEAD and
# LIMITS_MEASURE, with LIMITS_INPUTS staged (the copy's shapes, writes, links read and workload,
# skeletons.json and counted-relations.txt; for lv also the largest.tsv that the harness's L-LIST made
# of this copy). The params may set V1SAME_PARALLEL (c-v1-same's ordinary reads in flight, 128 where
# unset) and V1SAME_LARGEST_MAX (the most issues largest.tsv may hold, 80 where unset); the render
# prints both as the Job holds them.
set -euo pipefail
part=${1:?usage: render/climits.sh lv|lb|lh|lc}
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}" "${LIMITS_MEASURE:?LIMITS_MEASURE names the measuring commit}"
: "${LIMITS_COPY:?LIMITS_COPY names the base copy}" "${LIMITS_SCRIPTS:?LIMITS_SCRIPTS names the limits harness commit}"
: "${LIMITS_INPUTS:?LIMITS_INPUTS names the staged inputs file}"
case $part in
  lv) name=L-V ;; lb) name=L-B ;; lh) name=L-H ;; lc) name=L-C ;;
  *) echo "render/climits.sh: PART '$part' is none of lv, lb, lh, lc" >&2; exit 2 ;;
esac
frozen=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=../runtime/limits-cache.sh
. "$frozen/runtime/limits-cache.sh"
frozen_limits_scripts_prepare "$frozen" "$LIMITS_SCRIPTS" "${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}"
scripts=$frozen_limits_scripts_dir
SESSION=${DISPATCH_SESSION_ID:-01a28e10-4f26-7726-ba42-995ba6615cc5} SCRIPTS_COMMIT=$LIMITS_SCRIPTS \
  DEPLOYED_RELEASE=${DEPLOYED_RELEASE:-27e1d7d46385609815ad105be1fdf5466c481393} \
  bash "$scripts/packages/envoy/loadtest/limits-job/make-part.sh" "$name" "$LIMITS_COPY" "$BASE" "$HEAD" "$LIMITS_MEASURE" \
  "$LIMITS_INPUTS" "${LABEL:-frozen}-limits-$part" > "$OUT"
frozen_limits_job_settings "$OUT"
