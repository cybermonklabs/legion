#!/usr/bin/env bash
set -euo pipefail
base_dir="${REWRITE_RUN_DIR:?set REWRITE_RUN_DIR}"
launcher="${LEGION_REMOTE_TEST_RUNNER:?set LEGION_REMOTE_TEST_RUNNER}"
kube_dir="${REWRITE_KUBE_DIR:?set REWRITE_KUBE_DIR}"
session="${OMP_SESSION_ID:?set OMP_SESSION_ID}"
case "${1:-}" in
  dry) stage=(--dry-run); outfile="$base_dir/rewrite-d57-admission-pref-boundary.log" ;;
  submit) stage=(); outfile="$base_dir/rewrite-d57-build-pref-boundary.log" ;;
  *) exit 64 ;;
esac
env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$kube_dir" KUBECONFIG="$kube_dir/config" OMP_SESSION_ID="$session" \
  CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true LEGION_REMOTE_TEST_SRC_BUNDLE=off KUBECTL_ROUTE=off \
  bash "$launcher" --ref b626939c4e479c5441df10ef4b2fa103f77c555e \
  --owner "${REWRITE_BUILD_OWNER:?}" --project "${REWRITE_BUILD_PROJECT:?}" --title 'W5 sample geometry at the motion preference event' \
  --input "shared55.patch.gz=${REWRITE_PRIOR_INPUT_PREFIX:?}/shared55.patch.gz#1798475379001936@8f12e9b08eca56dbfb93ed5e1211610f5fb64ddce2b1115156c8f522f254dea3" \
  --input "caller55.patch=${REWRITE_PRIOR_INPUT_PREFIX:?}/caller55.patch#1798476041354760@4e9a9de03288ffab96ca9301660400c2a3234ef48a212c9e202afa8508a2c6e5" \
  --input "rewrite-d57-browser.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-browser.patch#1798480872248884@07e465d476ac3c278f42de1f25484b54d6a9838dbea99fe947e5796a10385899" \
  --input "rewrite-d57-reduced-v2.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-reduced-v2.patch#1798483223027563@6b78cfb5dcfbb19b852c8b2f3703598944c38b4e52772b574265e471c86c7822" \
  --input "rewrite-d57-reduced-margin.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-reduced-margin.patch#1798483674849312@b019ea1509e24aedb85af1e73f843b65147e8579c182fdef45c700b659f43a48" \
  --input "rewrite-d57-moving-pref.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-moving-pref.patch#1798484255865687@805f67ddd58bea598165496c1b5241f60294529ea94225b24ab84ba88f7be114" \
  --input "rewrite-d57-pref-boundary.patch=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-pref-boundary.patch#1798484685353906@4ee2e8e48debd97be63a4c6cdaff2d372577b2dae943e03d9c9773e08a52161c" \
  --input "rewrite-d57-browser.sh=${REWRITE_INPUT_PREFIX:?}/rewrite-d57-pref-boundary.sh#1798484685368625@1ae1a3edda2f3768e5bc0e7d7875dd72271102ca6e775865725315c9e91fdcde" \
  --class "${REWRITE_BUILD_CLASS:?}" --cpus 6 --mem 20Gi --request-limits --browser --shm 2Gi --one-shot \
  --artifacts /work/out/rewrite-d57 --tail 20 --out "$outfile" "${stage[@]}" \
  --sh 'bash "$RT_INPUTS/rewrite-d57-browser.sh"'
