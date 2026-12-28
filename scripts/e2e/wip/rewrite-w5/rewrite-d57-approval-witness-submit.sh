#!/usr/bin/env bash
set -euo pipefail
base_dir="${REWRITE_RUN_DIR:?set REWRITE_RUN_DIR}"
launcher="${LEGION_REMOTE_TEST_RUNNER:?set LEGION_REMOTE_TEST_RUNNER}"
kube_dir="${REWRITE_KUBE_DIR:?set REWRITE_KUBE_DIR}"
session="${OMP_SESSION_ID:?set OMP_SESSION_ID}"
case "${1:-}" in
  dry) stage=(--dry-run); outfile="$base_dir/rewrite-d57-admission-approval-witness.log" ;;
  submit) stage=(); outfile="$base_dir/rewrite-d57-build-approval-witness.log" ;;
  *) exit 64 ;;
esac
env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$kube_dir" KUBECONFIG="$kube_dir/config" OMP_SESSION_ID="$session" \
  CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true LEGION_REMOTE_TEST_SRC_BUNDLE=off KUBECTL_ROUTE=off \
  bash "$launcher" --ref b626939c4e479c5441df10ef4b2fa103f77c555e \
  --owner "${REWRITE_BUILD_OWNER:?}" --project "${REWRITE_BUILD_PROJECT:?}" --title 'W5 Rewrite approval menu in the opened Inbox row' \
  --input "shared55.patch.gz=${REWRITE_PRIOR_INPUT_PREFIX:?}/shared55.patch.gz#1798475379001936@8f12e9b08eca56dbfb93ed5e1211610f5fb64ddce2b1115156c8f522f254dea3" \
  --input "caller55.patch=${REWRITE_PRIOR_INPUT_PREFIX:?}/caller55.patch#1798476041354760@4e9a9de03288ffab96ca9301660400c2a3234ef48a212c9e202afa8508a2c6e5" \
  --input "rewrite-d57-browser.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-browser.patch#1798480872248884@07e465d476ac3c278f42de1f25484b54d6a9838dbea99fe947e5796a10385899" \
  --input "rewrite-d57-approval-witness.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-approval-witness.patch#1798482269016598@88e2ccd0243d8448700babcc3b399048ae4f0dd166ab6f49517adf7c492131f0" \
  --input "rewrite-d57-browser.sh=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-approval-witness.sh#1798482269028952@c5c675888edcb09cc58ae320abd3e5c1970f4f394fec7b1b1c07f1605e69116c" \
  --class "${REWRITE_BUILD_CLASS:?}" --cpus 6 --cpu-request 4 --mem 20Gi --browser --shm 2Gi --one-shot \
  --artifacts /work/out/rewrite-d57 --tail 20 --out "$outfile" "${stage[@]}" \
  --sh 'bash "$RT_INPUTS/rewrite-d57-browser.sh"'
