#!/usr/bin/env bash
set -euo pipefail
out=${1:?output directory}
workspace="${W4_WORKSPACE:?}"
runner="${W4_RUNNER:?}"
private_dir="${W4_PRIVATE_DIR:?}"
manager="${W4_KUBE_CONTEXT:?}"
base=fef4b2d41155ab8e90fc4c3564760300a3237f17
prior="$workspace/${W4_SCRATCH_DIR:?}/priority/remote"
warning="${W4_DRIVER_DIR:?}/w4-account-warning-main.e2e.ts"
worker="${W4_DRIVER_DIR:?}/w4-warning-access-worker.sh"
mkdir "$out"
sha256sum "$worker" "$warning" | tee "$out/driver.sha256"
read -r digest _ < <(sha256sum "$warning")
object="infra-9221/w4-reader-warning-$digest.e2e.ts"
uri="${W4_BUILD_INPUT_PREFIX:?}/$object"
if ! gcloud storage cp --if-generation-match=0 "$warning" "$uri"; then
  gcloud storage cp "$uri" "$out/warning-existing.e2e.ts"
  cmp "$warning" "$out/warning-existing.e2e.ts"
fi
gen=$(gcloud storage objects describe "$uri" --format='value(generation)')
[[ $gen =~ ^[0-9]+$ ]]
awk '!/^warning\.e2e\.ts=/' "$prior/pins.tsv" > "$out/pins.tsv"
printf 'warning.e2e.ts=%s#%s@%s\n' "$object" "$gen" "$digest" >> "$out/pins.tsv"
mapfile -t pins < "$out/pins.tsv"
test "${#pins[@]}" = 4
args=(--ref "$base" --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}" --project infra-9221 --kind compact-inbox
  --class "${W4_COMPUTE_CLASS:?}" --browser --mem 9Gi --expect-secs 600 --deadline 1800
  --title 'W4 reader warning and provider access with exact cases'
  --artifacts /work/results --tail 12 --sh "$(cat "$worker")")
for pin in "${pins[@]}"; do args+=(--input "$pin"); done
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
