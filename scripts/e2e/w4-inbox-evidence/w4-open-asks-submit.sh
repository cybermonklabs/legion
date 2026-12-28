#!/usr/bin/env bash
set -euo pipefail
out=${1:?output directory}
workspace="${W4_WORKSPACE:?}"
runner="${W4_RUNNER:?}"
private_dir="${W4_PRIVATE_DIR:?}"
manager="${W4_KUBE_CONTEXT:?}"
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
prior="$workspace/${W4_SCRATCH_DIR:?}/public-navigation-exact-head"
worker="${W4_DRIVER_DIR:?}/w4-open-asks-worker.sh"
mkdir "$out"
git merge-base --is-ancestor e696b8192ce5fd5a475a1ca12a6879690c33a14e "$base"
python3 "${W4_DRIVER_DIR:?}/w4-open-asks-overlay.py" "$out/project.stub.e2e.ts"
sha256sum "$worker" "$out/project.stub.e2e.ts" | tee "$out/driver.sha256"
read -r digest _ < <(sha256sum "$out/project.stub.e2e.ts")
object="infra-9221/w4-open-asks-$digest.e2e.ts"
uri="${W4_BUILD_INPUT_PREFIX:?}/$object"
if ! gcloud storage cp --if-generation-match=0 "$out/project.stub.e2e.ts" "$uri"; then
  gcloud storage cp "$uri" "$out/prior-project.stub.e2e.ts"
  cmp "$out/project.stub.e2e.ts" "$out/prior-project.stub.e2e.ts"
fi
gen=$(gcloud storage objects describe "$uri" --format='value(generation)')
[[ $gen =~ ^[0-9]+$ ]]
awk '/^navigation\.patch=/' "$prior/pins.tsv" > "$out/pins.tsv"
printf 'project.stub.e2e.ts=%s#%s@%s\n' "$object" "$gen" "$digest" >> "$out/pins.tsv"
mapfile -t pins < "$out/pins.tsv"
test "${#pins[@]}" = 2
args=(--ref "$base" --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}" --project infra-9221 --kind compact-inbox
  --class "${W4_COMPUTE_CLASS:?}" --browser --mem 9Gi --expect-secs 480 --deadline 1800
  --title 'W4 exact navigation with open asks recorded through Dashboard'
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
