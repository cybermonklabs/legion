#!/usr/bin/env bash
set -euo pipefail
base_dir="${REWRITE_RUN_DIR:?set REWRITE_RUN_DIR}"
launcher="${LEGION_REMOTE_TEST_RUNNER:?set LEGION_REMOTE_TEST_RUNNER}"
kube_dir="${REWRITE_KUBE_DIR:?set REWRITE_KUBE_DIR}"
session="${OMP_SESSION_ID:?set OMP_SESSION_ID}"
case "${1:-}" in
  dry) stage=(--dry-run); outfile="$base_dir/rewrite-d57-admission-public-block-v2.log" ;;
  submit) stage=(); outfile="$base_dir/rewrite-d57-build-public-block-v2.log" ;;
  *) exit 64 ;;
esac
env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$kube_dir" KUBECONFIG="$kube_dir/config" OMP_SESSION_ID="$session" \
  CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true LEGION_REMOTE_TEST_SRC_BUNDLE=off KUBECTL_ROUTE=off \
  bash "$launcher" --ref c13454d1b5d7a1743f334d6c2d63c0fc163c0d0f \
  --owner "${REWRITE_BUILD_OWNER:?}" --project "${REWRITE_BUILD_PROJECT:?}" --title 'W5 public decision Rewrite geometry and repeated presses' \
  --input "public-block.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-public-block-v2.patch#1798485254852445@6750c2c28fe7ac9f7e0b83b96f29a3a60b768c01e5c73dccdf21f7e27b275600" \
  --input "source.txt=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-public-block-v2-source.txt#1798485254801717@ec2863f9e21c263485032b55592a0a730e83809b45c11e0cecc1355025dddb3d" \
  --input "rewrite-d57-browser.sh=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-public-block-v2.sh#1798485254790432@f862cb88fbd09bc3f5e56fa7e6abeba995b3d23e482857da1633c925be74e175" \
  --class "${REWRITE_BUILD_CLASS:?}" --cpus 6 --mem 20Gi --request-limits --browser --shm 2Gi --one-shot \
  --artifacts /work/out/rewrite-d57-public-block-v2 --tail 20 --out "$outfile" "${stage[@]}" \
  --sh 'bash "$RT_INPUTS/rewrite-d57-browser.sh"'
