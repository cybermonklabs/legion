#!/usr/bin/env bash
# render/v1same6916.sh: c-v1-same's #6916 sentence at the frozen head (the architect's option B,
# dispatch://INFRA-7290/comment/ba2b74af-dcdb-4d3f-ad26-88920499c201), written to $OUT: the limits
# harness's part L-6916 at LIMITS_SCRIPTS, which restores V1SAME6916_COPY (the copy built at #6916's
# parent 5ac82ddc, its producing run's COPY-STORED line) under every gate of the restore, then runs
# readback and both #6916 servers' captures (5ac82ddc, 2fce6370) with V1SAME6916_MEASURE's tools,
# over the route list of LIMITS_MEASURE, the frozen head's measuring commit, and compares them with
# v1same_pair.py. V1SAME6916_INPUTS are the copy's staged inputs, with the largest.tsv that the
# harness's L-LIST made of this copy. V1SAME_PARALLEL and V1SAME_LARGEST_MAX are climits.sh's, the same
# params for both, and printed as there.
set -euo pipefail
: "${OUT:?OUT names the Job file}" "${LIMITS_SCRIPTS:?LIMITS_SCRIPTS names the limits harness commit}"
: "${LIMITS_MEASURE:?LIMITS_MEASURE names the frozen head's measuring commit}" "${V1SAME6916_COPY:?V1SAME6916_COPY names the 5ac82ddc copy}"
: "${V1SAME6916_MEASURE:?V1SAME6916_MEASURE names the pair's measuring commit}" "${V1SAME6916_INPUTS:?V1SAME6916_INPUTS names the staged inputs file}"
frozen=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=../runtime/limits-cache.sh
. "$frozen/runtime/limits-cache.sh"
frozen_limits_scripts_prepare "$frozen" "$LIMITS_SCRIPTS" "${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}"
scripts=$frozen_limits_scripts_dir
SESSION=${DISPATCH_SESSION_ID:-01a28e10-4f26-7726-ba42-995ba6615cc5} SCRIPTS_COMMIT=$LIMITS_SCRIPTS V1SAME_ROUTES_COMMIT=$LIMITS_MEASURE \
  DEPLOYED_RELEASE=${DEPLOYED_RELEASE:-27e1d7d46385609815ad105be1fdf5466c481393} \
  bash "$scripts/packages/envoy/loadtest/limits-job/make-part.sh" L-6916 "$V1SAME6916_COPY" \
  5ac82ddccc719337300987e81f9c31d8ee2b0e5a 2fce637071ff7ed855cf2f52ba05411935db804c "$V1SAME6916_MEASURE" \
  "$V1SAME6916_INPUTS" "${LABEL:-frozen}-v1same6916" > "$OUT"
frozen_limits_job_settings "$OUT"
