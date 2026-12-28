#!/usr/bin/env bash
set -euo pipefail
out=${1:?output directory}
phase=${2:?page or compact}
patch=${3:?source patch}
tree=${4:?resolved tree}
case "$phase" in page|compact) ;; *) exit 2 ;; esac
[[ $tree =~ ^[0-9a-f]{40}$ ]]
workspace="${W4_WORKSPACE:?}"
runner="${W4_RUNNER:?}"
private_dir="${W4_PRIVATE_DIR:?}"
manager="${W4_KUBE_CONTEXT:?}"
base=7723b7bb9940fb53160baed42a8158879c122b7c
worker="${W4_DRIVER_DIR:?}/w4-native-worker-7723b7bb9940.sh"
git merge-base --is-ancestor e696b8192ce5fd5a475a1ca12a6879690c33a14e "$base"
bash -n "$worker"
mkdir "$out"
sha256sum "$worker" "$patch" | tee "$out/driver.sha256"
read -r digest _ < <(sha256sum "$patch")
object="infra-9221/w4-native-$phase-$tree-$digest.patch"
uri="${W4_BUILD_INPUT_PREFIX:?}/$object"
if ! gcloud storage cp --if-generation-match=0 "$patch" "$uri"; then
  gcloud storage cp "$uri" "$out/prior-source.patch"
  cmp "$patch" "$out/prior-source.patch"
fi
gen=$(gcloud storage objects describe "$uri" --format='value(generation)')
[[ $gen =~ ^[0-9]+$ ]]
printf 'source.patch=%s#%s@%s\n' "$object" "$gen" "$digest" > "$out/pins.tsv"
if [[ $phase == compact ]]; then
  awk '/^warning\.e2e\.ts=/{print; found=1} END {if (!found) exit 3}' \
    "$workspace/${W4_SCRATCH_DIR:?}/warning-access/pins.tsv" >> "$out/pins.tsv"
fi
mapfile -t pins < "$out/pins.tsv"
args=(--ref "$base" --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}" --project infra-9221 --kind compact-inbox
  --class "${W4_COMPUTE_CLASS:?}" --browser --mem 10Gi --expect-secs 900 --deadline 2100
  --title "W4 exact native $phase $tree" --artifacts /work/results --tail 12
  --sh "W4_PHASE=$phase"$'\n'"W4_EXPECTED_TREE=$tree"$'\n'"$(cat "$worker")")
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
