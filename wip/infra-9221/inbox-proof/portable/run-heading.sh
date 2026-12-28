#!/usr/bin/env bash
set -euo pipefail
run_dir="${W19_INPUT_DIR:?}"
runner="${W19_REMOTE_TEST:?}"
kube="${W19_KUBECONFIG:?}"
manager="${W19_MANAGER_CONTEXT:?}"
sha=4be2c7338ae0731fa90486afb4d1c36742c57ce9673c1c8c2f4d7bd85f913a78
generation=1798480986082827
pin="${W19_BUILD_PREFIX:?}/$sha.tar#$generation@$sha"
actual=$(sha256sum "$run_dir/heading.tar")
[[ ${actual%% *} == "$sha" ]]
[[ $(env KUBECONFIG="$kube" kubectl config current-context) == "$manager" ]]
body='set -euo pipefail; file=$(mktemp); tar -xOf /work/in/w19 check-heading.sh > "$file"; bash "$file"'
args=(
  --ref bcba0cb075ff26b6df2b0906d8777c59999e84fa
  --input "w19=$pin" --browser --class "${W19_BUILD_CLASS:?}" --project "${W19_BUILD_PROJECT:?}"
  --owner "${W19_BUILD_OWNER:?}" --namespace "${W19_BUILD_NAMESPACE:?}" --kind w19-inbox-heading
  --mem 9Gi --cpus 7 --work-disk 16Gi --deadline 1800 --expect-secs 800
  --artifacts /work/heading-results --title 'INFRA-9221 Inbox compact heading' --tail 32 --sh "$body"
)
run() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="${W19_PRIVATE_TMPDIR:?}" LEGION_REMOTE_TEST_MIRROR="$run_dir/runner.git" \
    bash "$runner" "${args[@]}" "$@"
}
run --dry-run --out "$run_dir/heading-preflight.log"
jq -e '.metadata.labels as $labels | ($labels | to_entries | any(.key | test("session"))) and ($labels | to_entries | any(.key | test("owner")))' "$run_dir/heading-preflight.job.json"
admitted=$(env KUBECONFIG="$kube" kubectl --context "$manager" -n "${W19_BUILD_NAMESPACE:?}" create --dry-run=server -f "$run_dir/heading-preflight.job.json" -o 'jsonpath={.spec.managedBy}')
printf 'managedBy=%s\n' "$admitted"
[[ $admitted == kueue.x-k8s.io/multikueue ]]
run --out "$run_dir/heading.log"
