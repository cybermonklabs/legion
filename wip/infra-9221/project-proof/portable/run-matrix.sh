#!/usr/bin/env bash
set -euo pipefail
run_dir="${W19_INPUT_DIR:?}"
runner="${W19_REMOTE_TEST:?}"
kube="${W19_KUBECONFIG:?}"
manager="${W19_MANAGER_CONTEXT:?}"
sha=61d30d5e57eef7b8a8b9bc839a283ec871ebfe5d9c3e0b2d6053acecef89526c
generation=1798480665512130
pin="${W19_BUILD_PREFIX:?}/$sha.tar#$generation@$sha"
actual=$(sha256sum "$run_dir/matrix.tar")
[[ ${actual%% *} == "$sha" ]]
[[ $(env KUBECONFIG="$kube" kubectl config current-context) == "$manager" ]]
body='set -euo pipefail; file=$(mktemp); tar -xOf /work/in/w19 check.sh > "$file"; bash "$file"'
args=(
  --ref 7e3d551c2762eddc58fb9c02969a77d41f10ca1e
  --input "w19=$pin" --browser --class "${W19_BUILD_CLASS:?}" --project "${W19_BUILD_PROJECT:?}"
  --owner "${W19_BUILD_OWNER:?}" --namespace "${W19_BUILD_NAMESPACE:?}" --kind w19-project-device-matrix
  --mem 9Gi --cpus 7 --work-disk 16Gi --deadline 1200 --expect-secs 550
  --artifacts /work/compact-results --title 'INFRA-9221 Project device matrix' --tail 24 --sh "$body"
)
run() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="${W19_PRIVATE_TMPDIR:?}" LEGION_REMOTE_TEST_MIRROR="$run_dir/runner.git" \
    bash "$runner" "${args[@]}" "$@"
}
run --dry-run --out "$run_dir/preflight.log"
jq -e '.metadata.labels as $labels | ($labels | to_entries | any(.key | test("session"))) and ($labels | to_entries | any(.key | test("owner")))' "$run_dir/preflight.job.json"
admitted=$(env KUBECONFIG="$kube" kubectl --context "$manager" -n "${W19_BUILD_NAMESPACE:?}" create --dry-run=server -f "$run_dir/preflight.job.json" -o 'jsonpath={.spec.managedBy}')
printf 'managedBy=%s\n' "$admitted"
[[ $admitted == kueue.x-k8s.io/multikueue ]]
run --out "$run_dir/matrix.log"
