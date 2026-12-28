#!/usr/bin/env bash
set -euo pipefail
out=$(dirname "$0")
private="${W4_PRIVATE_DIR:?}"
manager="${W4_KUBE_CONTEXT:?}"
base=7723b7bb9940fb53160baed42a8158879c122b7c
tree=${1:?sealed tree}
source=${2:?sealed patch}
sha=${3:?sealed SHA-256}
runner="${W4_RUNNER:?}"
worker="$out/worker.sh"
warning_pin="${W4_WARNING_PIN:?}"
project_pin="${W4_PROJECT_PIN:?}"
[[ $tree =~ ^[0-9a-f]{40}$ && $sha =~ ^[0-9a-f]{64}$ ]]
[[ "$(realpath "$private")" == "${W4_PRIVATE_DIR:?}" ]]
printf '%s  %s\n' "$sha" "$source" | sha256sum -c
bash -n "$worker"
sha256sum "$worker" "$runner" "$source" "$out/count-surfaces.e2e.ts" > "$out/driver.sha256"

pin_file() {
  local mode=$1 path=$2 object=$3 expected_sha=$4
  local uri="${W4_BUILD_INPUT_PREFIX:?}/$object" generation
  if ! gcloud storage cp --if-generation-match=0 "$path" "$uri" >&2; then
    gcloud storage cp "$uri" "$out/prior-$mode"
    cmp "$path" "$out/prior-$mode"
  fi
  generation=$(gcloud storage objects describe "$uri" --format='value(generation)')
  [[ $generation =~ ^[0-9]+$ ]]
  printf '%s=%s#%s@%s\n' "$mode" "$object" "$generation" "$expected_sha"
}
read -r count_sha _ < <(sha256sum "$out/count-surfaces.e2e.ts")
pin_file source.patch "$source" "infra-9221/w4-independent-$tree-$sha.patch" "$sha" > "$out/inputs.tsv"
printf '%s\n%s\n' "$warning_pin" "$project_pin" >> "$out/inputs.tsv"
pin_file count-surfaces.e2e.ts "$out/count-surfaces.e2e.ts" "infra-9221/w4-independent-count-$count_sha.e2e.ts" "$count_sha" >> "$out/inputs.tsv"
mapfile -t pins < "$out/inputs.tsv"
args=(--ref "$base" --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}" --project infra-9221 --kind compact-inbox
  --class "${W4_COMPUTE_CLASS:?}" --browser --mem 10Gi --expect-secs 900 --deadline 2100
  --title "W4 independent seeded browser acceptance $tree" --artifacts /work/results --tail 30
  --sh "W4_BASE=$base"$'\n'"W4_TREE=$tree"$'\n'"W4_SOURCE_SHA=$sha"$'\n'"$(cat "$worker")")
for pin in "${pins[@]}"; do args+=(--input "$pin"); done
printf '%q ' bash "$runner" "${args[@]}" > "$out/command.sh.txt"
printf '\n' >> "$out/command.sh.txt"
request() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    KUBECONFIG="$private/config" TMPDIR="$private" LEGION_REMOTE_TEST_MIRROR="$out/public-runner-mirror.git" \
    LEGION_REMOTE_TEST_SRC_BUNDLE=off bash "$runner" "${args[@]}" "$@"
}
request --dry-run --out "$out/dry.log"
manifest="$out/dry.job.json"
jq -e --arg owner "${W4_OWNER:?}" --arg session_label "${W4_SESSION_LABEL:?}" '.metadata.labels.owner == $owner and .spec.template.metadata.labels.owner == $owner and (.metadata.labels[$session_label] | type == "string" and length > 0) and .metadata.labels[$session_label] == .spec.template.metadata.labels[$session_label]' "$manifest"
managed_by=$(env KUBECONFIG="$private/config" kubectl --context "$manager" -n "${W4_NAMESPACE:?}" create --dry-run=server -f "$manifest" -o 'jsonpath={.spec.managedBy}')
printf '%s\n' "$managed_by" | tee "$out/managed-by.txt"
test "$managed_by" = kueue.x-k8s.io/multikueue
mkdir "$out/submission.claim"
request --out "$out/run.log"
