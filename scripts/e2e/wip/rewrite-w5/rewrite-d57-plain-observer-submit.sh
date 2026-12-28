#!/usr/bin/env bash
set -euo pipefail
base_dir="${REWRITE_RUN_DIR:?set REWRITE_RUN_DIR}"
launcher="${LEGION_REMOTE_TEST_RUNNER:?set LEGION_REMOTE_TEST_RUNNER}"
kube_dir="${REWRITE_KUBE_DIR:?set REWRITE_KUBE_DIR}"
session="${OMP_SESSION_ID:?set OMP_SESSION_ID}"
case "${1:-}" in
  dry) stage=(--dry-run); outfile="$base_dir/rewrite-d57-admission-plain-observer.log" ;;
  submit) stage=(); outfile="$base_dir/rewrite-d57-build-plain-observer.log" ;;
  *) exit 64 ;;
esac
env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$kube_dir" KUBECONFIG="$kube_dir/config" OMP_SESSION_ID="$session" \
  CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true LEGION_REMOTE_TEST_SRC_BUNDLE=off KUBECTL_ROUTE=off \
  bash "$launcher" --ref 9cfd531a9788ef5fe31202c9890291a51169d6d4 \
  --owner "${REWRITE_BUILD_OWNER:?}" --project "${REWRITE_BUILD_PROJECT:?}" --title 'W5 public plain-card badge observation before and after Rewrite' \
  --input "rewrite-d57-plain-observer.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-plain-observer.patch#1798483063214227@57cb958a77d4de53134a35ad1205c56dcf61739f80f333e25f727e6a735c7452" \
  --input "rewrite-d57-public-plain.sh=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-plain-observer.sh#1798483063196985@f3d9149716e2965034b8b24433612aa008019e8fe146409e206962bf774c739a" \
  --class "${REWRITE_BUILD_CLASS:?}" --cpus 6 --mem 20Gi --request-limits --browser --shm 2Gi --one-shot \
  --artifacts /work/out/rewrite-d57-public-plain --tail 20 --out "$outfile" "${stage[@]}" \
  --sh 'bash "$RT_INPUTS/rewrite-d57-public-plain.sh"'
