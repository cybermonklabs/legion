#!/usr/bin/env bash
set -euo pipefail
run_dir="${W19_INPUT_DIR:?}"
runner="${W19_REMOTE_TEST:?}"
kube="${W19_KUBECONFIG:?}"
manager="${W19_MANAGER_CONTEXT:?}"
ref=$(<"$run_dir/heading-visible-proof.commit")
tree=$(<"$run_dir/heading-visible.tree")
log="$run_dir/heading-gazelle.log"
[[ ! -e $log && $(git -C "$run_dir/runner.git" rev-parse "$ref^{tree}") == "$tree" ]]
[[ $(env KUBECONFIG="$kube" kubectl config current-context) == "$manager" ]]
args=(
  --ref "$ref" --project "${W19_BUILD_PROJECT:?}" --owner "${W19_BUILD_OWNER:?}" --namespace "${W19_BUILD_NAMESPACE:?}" --kind w19-inbox-gazelle
  --mem 12Gi --cpus 7 --work-disk 32Gi --deadline 1800 --expect-secs 650
  --title 'INFRA-9221 Inbox heading Go build metadata' --tail 35 --bazel //:gazelle_test
)
run() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="${W19_PRIVATE_TMPDIR:?}" LEGION_REMOTE_TEST_MIRROR="$run_dir/runner.git" \
    bash "$runner" "${args[@]}" "$@"
}
preflight="$run_dir/heading-gazelle-preflight"
run --dry-run --out "$preflight.log"
jq -e '.metadata.labels as $labels | ($labels | to_entries | any(.key | test("session"))) and ($labels | to_entries | any(.key | test("owner")))' "$preflight.job.json"
admitted=$(env KUBECONFIG="$kube" kubectl --context "$manager" -n "${W19_BUILD_NAMESPACE:?}" create --dry-run=server -f "$preflight.job.json" -o 'jsonpath={.spec.managedBy}')
printf 'managedBy=%s\n' "$admitted"
[[ $admitted == kueue.x-k8s.io/multikueue ]]
run --out "$log"
