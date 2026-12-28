#!/usr/bin/env bash
set -euo pipefail
run_dir="${W19_INPUT_DIR:?}"
runner="${W19_REMOTE_TEST:?}"
kube="${W19_KUBECONFIG:?}"
manager="${W19_MANAGER_CONTEXT:?}"
sha=69a8cb7b3c03a537796fcfb741e464e957f4c9803f5388842c838ad0c92fe8f6
generation=1798481136736024
pin="${W19_BUILD_PREFIX:?}/$sha.tar#$generation@$sha"
actual=$(sha256sum "$run_dir/project-current.tar")
[[ ${actual%% *} == "$sha" ]]
[[ $(env KUBECONFIG="$kube" kubectl config current-context) == "$manager" ]]
body='set -euo pipefail; file=$(mktemp); tar -xOf /work/in/w19 check.sh > "$file"; bash "$file"'
args=(
  --ref bcba0cb075ff26b6df2b0906d8777c59999e84fa
  --input "w19=$pin" --browser --class "${W19_BUILD_CLASS:?}" --project "${W19_BUILD_PROJECT:?}"
  --owner "${W19_BUILD_OWNER:?}" --namespace "${W19_BUILD_NAMESPACE:?}" --kind w19-project-current
  --mem 9Gi --cpus 7 --work-disk 16Gi --deadline 1800 --expect-secs 780
  --artifacts /work/compact-results --title 'INFRA-9221 Project lazy table on current navigation' --tail 32 --sh "$body"
)
run() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="${W19_PRIVATE_TMPDIR:?}" LEGION_REMOTE_TEST_MIRROR="$run_dir/runner.git" \
    bash "$runner" "${args[@]}" "$@"
}
run --dry-run --out "$run_dir/project-preflight.log"
jq -e '.metadata.labels as $labels | ($labels | to_entries | any(.key | test("session"))) and ($labels | to_entries | any(.key | test("owner")))' "$run_dir/project-preflight.job.json"
admitted=$(env KUBECONFIG="$kube" kubectl --context "$manager" -n "${W19_BUILD_NAMESPACE:?}" create --dry-run=server -f "$run_dir/project-preflight.job.json" -o 'jsonpath={.spec.managedBy}')
printf 'managedBy=%s\n' "$admitted"
[[ $admitted == kueue.x-k8s.io/multikueue ]]
run --out "$run_dir/project.log"
