#!/usr/bin/env bash
set -euo pipefail
base_dir="${REWRITE_RUN_DIR:?set REWRITE_RUN_DIR}"
launcher="${LEGION_REMOTE_TEST_RUNNER:?set LEGION_REMOTE_TEST_RUNNER}"
kube_dir="${REWRITE_KUBE_DIR:?set REWRITE_KUBE_DIR}"
session="${OMP_SESSION_ID:?set OMP_SESSION_ID}"
case "${1:-}" in
  dry) stage=(--dry-run); outfile="$base_dir/rewrite-d57-admission-receipt-browser.log" ;;
  submit) stage=(); outfile="$base_dir/rewrite-d57-build-receipt-browser.log" ;;
  *) exit 64 ;;
esac
env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$kube_dir" KUBECONFIG="$kube_dir/config" OMP_SESSION_ID="$session" \
  CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true LEGION_REMOTE_TEST_SRC_BUNDLE=off KUBECTL_ROUTE=off \
  bash "$launcher" --ref e1278f9cf6c1d768ee44d856d7074eb514cf9659 \
  --owner "${REWRITE_BUILD_OWNER:?}" --project "${REWRITE_BUILD_PROJECT:?}" --title 'W5 three browser receipt checks on the published head' \
  --input "candidate.patch=${REWRITE_PRIOR_INPUT_PREFIX:?}/main-browser-proof.patch#1798444558830964@d286a12611f81ea9ba9340d12fc6e226dcf527b8cf6f28ec56c23e89dacbc314" \
  --input "rewrite-d57-receipt-browser.sh=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-receipt-browser.sh#1798484533539969@e5bf8b0cdfde6868610b33f61e8e2b653046ec332c4ba2a8253b36ea66502334" \
  --class "${REWRITE_BUILD_CLASS:?}" --cpus 6 --mem 20Gi --request-limits --browser --shm 2Gi --one-shot \
  --artifacts /work/out/rewrite-d57-receipt-browser --tail 20 --out "$outfile" "${stage[@]}" \
  --sh 'bash "$RT_INPUTS/rewrite-d57-receipt-browser.sh"'
