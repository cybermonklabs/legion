#!/usr/bin/env bash
set -euo pipefail
out=${1:?output directory}
workspace="${W4_WORKSPACE:?}"
runner="${W4_RUNNER:?}"
private_dir="${W4_PRIVATE_DIR:?}"
manager="${W4_KUBE_CONTEXT:?}"
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
tree=677af33705b561c138ab1381cba294485c309a25
mkdir -p "$out"
git merge-base --is-ancestor e696b8192ce5fd5a475a1ca12a6879690c33a14e "$base"
git diff --check "$base" "$tree"
git diff --binary --full-index --no-renames "$base" "$tree" > "$out/navigation.patch"
test -s "$out/navigation.patch"

stage() {
  local file=$1 name=$2 checksum object uri gen
  checksum=$(sha256sum "$file" | cut -d' ' -f1)
  object="infra-9221/w4-public-nav-$tree-$checksum.$name"
  uri="${W4_BUILD_INPUT_PREFIX:?}/$object"
  if ! gcloud storage cp --if-generation-match=0 "$file" "$uri" >&2; then
    gcloud storage cp "$uri" "$out/prior-$name" >&2
    cmp "$file" "$out/prior-$name"
  fi
  gen=$(gcloud storage objects describe "$uri" --format='value(generation)')
  [[ $gen =~ ^[0-9]+$ ]]
  printf '%s=%s#%s@%s\n' "$name" "$object" "$gen" "$checksum"
}
nav_pin=$(stage "$out/navigation.patch" navigation.patch)
warning_pin=$(stage "${W4_DRIVER_DIR:?}/w4-account-warning.e2e.ts" warning.e2e.ts)
printf '%s\n' "$nav_pin" "$warning_pin" | tee "$out/pins.tsv"
args=(--ref "$base" --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}" --project infra-9221 --kind compact-inbox
  --class "${W4_COMPUTE_CLASS:?}" --browser --mem 9Gi --expect-secs 480 --deadline 1800
  --title 'W4 Inbox journeys on merged navigation and warning' --input "$nav_pin" --input "$warning_pin"
  --artifacts /work/results --tail 12 --sh "$(cat "${W4_DRIVER_DIR:?}/w4-main-nav-worker.sh")")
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
