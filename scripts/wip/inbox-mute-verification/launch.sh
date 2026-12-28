#!/usr/bin/env bash
set -euo pipefail
here="${MUTE_SOURCE_DIRECTORY:?}"
source_runner="${MUTE_BUILD_LAUNCHER:?}"
private="${MUTE_KUBE_DIRECTORY:?}"
manager="${MUTE_KUBERNETES_CONTEXT:?}"
cmd=(env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG
    "KUBECONFIG=$private/config" "TMPDIR=$private" LEGION_REMOTE_TEST_SRC_BUNDLE=off
    "LEGION_REMOTE_TEST_MIRROR=$here/legion.git" bash "$source_runner"
    --ref 57b9e59688aeda5206f123bb222e81766b4794d9
    --second-ref aa62557f101de9f42246b66d96923bda4d843016
    --namespace builds --class build --owner engineering --project infra
    --title 'INFRA-9222 caller and read-role checks on private cd9d6333'
    --input "${MUTE_CHECK_INPUT:?}"
    --input "${MUTE_CANDIDATE_INPUT:?}"
    --cpus 8 --mem 18Gi --work-disk 16Gi --deadline 2700 --expect-secs 900
    --tail 30 --artifacts /work/marks-ended --sh 'bash /work/in/check.sh')
case ${1:?select dry, admit or run} in
  dry) "${cmd[@]}" --dry-run --out "$here/validation.dry" ;;
  admit)
    jq -e '.metadata.namespace == "builds" and .metadata.labels.owner == "engineering" and (.metadata.labels["theorem.dev/omp-session"] | length > 0)' "$here/validation.dry.job.json"
    env "KUBECONFIG=$private/config" kubectl --context "$manager" -n builds create --dry-run=server -f "$here/validation.dry.job.json" -o 'jsonpath={.spec.managedBy}' | tee "$here/validation.managed-by"
    [[ $(<"$here/validation.managed-by") == kueue.x-k8s.io/multikueue ]]
    ;;
  run)
    [[ $(<"$here/validation.managed-by") == kueue.x-k8s.io/multikueue ]]
    [[ ! -e "$here/validation.terminal" ]]
    "${cmd[@]}" --out "$here/validation.log" 2>&1 | tee "$here/validation.terminal"
    ;;
esac
