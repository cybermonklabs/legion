#!/usr/bin/env bash
set -euo pipefail
base_dir="${REWRITE_RUN_DIR:?set REWRITE_RUN_DIR}"
launcher="${LEGION_REMOTE_TEST_RUNNER:?set LEGION_REMOTE_TEST_RUNNER}"
kube_dir="${REWRITE_KUBE_DIR:?set REWRITE_KUBE_DIR}"
session="${OMP_SESSION_ID:?set OMP_SESSION_ID}"
case "${1:-}" in
  dry) stage=(--dry-run); outfile="$base_dir/rewrite-d57-admission-public-receipts.log" ;;
  submit) stage=(); outfile="$base_dir/rewrite-d57-build-public-receipts.log" ;;
  *) exit 64 ;;
esac
env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$kube_dir" KUBECONFIG="$kube_dir/config" OMP_SESSION_ID="$session" \
  CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true LEGION_REMOTE_TEST_SRC_BUNDLE=off KUBECTL_ROUTE=off \
  bash "$launcher" --ref 9cfd531a9788ef5fe31202c9890291a51169d6d4 \
  --owner "${REWRITE_BUILD_OWNER:?}" --project "${REWRITE_BUILD_PROJECT:?}" --title 'W5 current-main receipt qualification' \
  --input "rewrite-d57-public-receipts.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-public-receipts.patch#1798482378235801@3d31574bc0b8bcf89938559ea15a889bc1d356ce6a755e9d2fa755f148b3d2ac" \
  --input "rewrite-d57-public-receipts.sh=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-public-receipts.sh#1798482378224986@8a884028b7a3abba8a50fcd73f6b2295e56114554ae4aeae209825d3164b2be8" \
  --class "${REWRITE_BUILD_CLASS:?}" --cpus 6 --mem 20Gi --request-limits --one-shot \
  --artifacts /work/out/rewrite-d57-public-receipts --tail 20 --out "$outfile" "${stage[@]}" \
  --sh 'bash "$RT_INPUTS/rewrite-d57-public-receipts.sh"'
