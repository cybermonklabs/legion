#!/usr/bin/env bash
set -euo pipefail
out=${1:?output directory}
arm=${2:?control or containing}
workspace="${W4_WORKSPACE:?}"
runner="${W4_RUNNER:?}"
private_dir="${W4_PRIVATE_DIR:?}"
manager="${W4_KUBE_CONTEXT:?}"
case "$arm" in
  control) base=c939f91db21c5ef5b8922164996100499c546e5e; tag=legion-envoy-v56.3.2 ;;
  containing) base=dee008ece7cfa5993fade6a10f0ce81d8ce90989; tag=legion-envoy-v56.3.3 ;;
  *) exit 2 ;;
esac
mkdir "$out"
test "$(git ls-remote --tags https://github.com/cybermonklabs/legion.git "refs/tags/$tag")" = "$base"$'\t'"refs/tags/$tag"
for merge in 20feafc9a45892eec63802150630cc80876a1fe0 2a06fe22f7dacfe3188600e8a20df18cc72847f6; do
  code=0
  git merge-base --is-ancestor "$merge" "$base" || code=$?
  if [[ "$arm" == control ]]; then test "$code" = 1; else test "$code" = 0; fi
done
worker="${W4_DRIVER_DIR:?}/w4-release-thread-worker.sh"
probe="${W4_DRIVER_DIR:?}/w4-release-thread.e2e.ts"
sha256sum "$worker" "$probe" | tee "$out/driver.sha256"
read -r digest _ < <(sha256sum "$probe")
object="infra-9221/w4-release-thread-$digest.e2e.ts"
uri="${W4_BUILD_INPUT_PREFIX:?}/$object"
if ! gcloud storage cp --if-generation-match=0 "$probe" "$uri"; then
  gcloud storage cp "$uri" "$out/prior-release-thread.e2e.ts"
  cmp "$probe" "$out/prior-release-thread.e2e.ts"
fi
gen=$(gcloud storage objects describe "$uri" --format='value(generation)')
[[ $gen =~ ^[0-9]+$ ]]
pin="release-thread.e2e.ts=$object#$gen@$digest"
printf '%s\n' "$pin" | tee "$out/pins.tsv"
args=(--ref "$base" --namespace "${W4_NAMESPACE:?}" --owner "${W4_OWNER:?}" --project infra-9221 --kind compact-inbox
  --class "${W4_COMPUTE_CLASS:?}" --browser --mem 9Gi --expect-secs 480 --deadline 1800
  --title "W4 one issue-message read on $tag $arm" --input "$pin"
  --artifacts /work/results --tail 12 --sh "W4_EXPECTED_RELEASE=$base"$'\n'"$(cat "$worker")")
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
