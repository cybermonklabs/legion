#!/usr/bin/env bash
set -euo pipefail

output=${1:?output directory}
runner="${W4_RUNNER:?}"
workspace="${W4_WORKSPACE:?}"
manager="${W4_KUBE_CONTEXT:?}"
private_kc="${W4_KUBECONFIG:?}"
patch="$workspace/${W4_SCRATCH_DIR:?}/navigation.patch"
source_pin="${W4_SOURCE_PIN:?}"
nav_digest=571d028ccb8a7cb7f61e54acc4a2042b1f36628d3e731ad78ef026ebbe7b7f12
nav_object="infra-9221/w4-nav-69f18c3114267217aa2f18e621f6b4a6926381c1-$nav_digest.patch"
nav_uri="${W4_BUILD_INPUT_PREFIX:?}/$nav_object"
mkdir -p "$output"
printf '%s  %s\n' "$nav_digest" "$patch" | sha256sum -c -
if ! gcloud storage cp --if-generation-match=0 "$patch" "$nav_uri"; then
  gcloud storage cp "$nav_uri" "$output/navigation-existing.patch"
  cmp "$patch" "$output/navigation-existing.patch"
fi
generation=$(gcloud storage objects describe "$nav_uri" --format='value(generation)')
[[ $generation =~ ^[0-9]+$ ]]
nav_pin="$nav_object#$generation@$nav_digest"
printf 'source.patch\t%s\nnavigation.patch\t%s\n' "$source_pin" "$nav_pin" | tee "$output/pins.tsv"
args=(--ref fef4b2d41155ab8e90fc4c3564760300a3237f17 --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}"
  --project infra-9221 --kind compact-inbox --class "${W4_COMPUTE_CLASS:?}" --browser --mem 9Gi
  --expect-secs 480 --deadline 1800 --title 'W4 Inbox navigation capture and selected checks'
  --input "source.patch=$source_pin" --input "navigation.patch=$nav_pin" --artifacts /work/results
  --tail 12 --sh "$(cat "${W4_DRIVER_DIR:?}/w4-browser-worker.sh")")
request() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="${W4_PRIVATE_DIR:?}" LEGION_REMOTE_TEST_MIRROR="${W4_RUNNER_MIRROR:?}" \
    LEGION_REMOTE_TEST_SRC_BUNDLE=off bash "$runner" "${args[@]}" "$@"
}

request --dry-run --out "$output/dry.log"
manifest="$output/dry.job.json"
jq -e --arg owner "${W4_OWNER:?}" --arg session_label "${W4_SESSION_LABEL:?}" '.metadata.labels.owner == $owner and .spec.template.metadata.labels.owner == $owner and (.metadata.labels[$session_label] | type == "string" and length > 0) and .metadata.labels[$session_label] == .spec.template.metadata.labels[$session_label]' "$manifest"
managed_by=$(KUBECONFIG="$private_kc" kubectl --context "$manager" -n "${W4_NAMESPACE:?}" create --dry-run=server -f "$manifest" -o 'jsonpath={.spec.managedBy}')
printf '%s\n' "$managed_by" | tee "$output/managed-by.txt"
test "$managed_by" = kueue.x-k8s.io/multikueue
if [[ ${W4_NAV_SUBMIT:-} != submit ]]; then
  exit 0
fi
request --out "$output/run.log"
