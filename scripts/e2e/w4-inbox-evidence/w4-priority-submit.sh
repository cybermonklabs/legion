#!/usr/bin/env bash
set -euo pipefail
out=${1:?output directory}
workspace="${W4_WORKSPACE:?}"
runner="${W4_RUNNER:?}"
private_dir="${W4_PRIVATE_DIR:?}"
manager="${W4_KUBE_CONTEXT:?}"
base=fef4b2d41155ab8e90fc4c3564760300a3237f17
prior="$workspace/${W4_SCRATCH_DIR:?}"
patch="$prior/priority/priority-test.patch"
digest=3a6168224a7ec97f02af18c6616a89f075f7a5745b27ffc7b3d7e10d3a519acb
object="infra-9221/w4-priority-$digest.patch"
uri="${W4_BUILD_INPUT_PREFIX:?}/$object"
mkdir -p "$out"
printf '%s  %s\n' "$digest" "$patch" | sha256sum -c -
if ! gcloud storage cp --if-generation-match=0 "$patch" "$uri"; then
  gcloud storage cp "$uri" "$out/priority-existing.patch"
  cmp "$patch" "$out/priority-existing.patch"
fi
gen=$(gcloud storage objects describe "$uri" --format='value(generation)')
[[ $gen =~ ^[0-9]+$ ]]
mapfile -t inherited < "$prior/remote/pins.tsv"
test "${#inherited[@]}" = 2
source_pin="${inherited[0]/$'\t'/=}"
nav_pin="${inherited[1]/$'\t'/=}"
warning_pin=$(awk '/^warning\.e2e\.ts=/{print; found=1} END {if (!found) exit 3}' "$prior/public-navigation-exact-head/pins.tsv")
priority_pin="priority-test.patch=$object#$gen@$digest"
printf '%s\n' "$source_pin" "$nav_pin" "$warning_pin" "$priority_pin" | tee "$out/pins.tsv"
args=(--ref "$base" --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}" --project infra-9221 --kind compact-inbox
  --class "${W4_COMPUTE_CLASS:?}" --browser --mem 9Gi --expect-secs 600 --deadline 1800
  --title 'W4 compact priority tooltip, account warning and provider access'
  --input "$source_pin" --input "$nav_pin" --input "$warning_pin" --input "$priority_pin"
  --artifacts /work/results --tail 12 --sh "$(cat "${W4_DRIVER_DIR:?}/w4-priority-worker.sh")")
request() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="$private_dir" LEGION_REMOTE_TEST_MIRROR="${W4_RUNNER_MIRROR:?}" \
    LEGION_REMOTE_TEST_SRC_BUNDLE=off bash "$runner" "${args[@]}" "$@"
}
request --dry-run --out "$out/dry.log"
manifest="$out/dry.job.json"
jq -e --arg owner "${W4_OWNER:?}" --arg session_label "${W4_SESSION_LABEL:?}" '.metadata.labels.owner == $owner and .spec.template.metadata.labels.owner == $owner and (.metadata.labels[$session_label] | type == "string" and length > 0) and .metadata.labels[$session_label] == .spec.template.metadata.labels[$session_label]' "$manifest"
managed_by=$(KUBECONFIG="$private_dir/config" kubectl --context "$manager" -n "${W4_NAMESPACE:?}" create --dry-run=server -f "$manifest" -o 'jsonpath={.spec.managedBy}')
printf '%s\n' "$managed_by" | tee "$out/managed-by.txt"
test "$managed_by" = kueue.x-k8s.io/multikueue
request --out "$out/run.log"
