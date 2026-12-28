#!/usr/bin/env bash
set -euo pipefail
run_dir="${W19_INPUT_DIR:?}"
runner="${W19_REMOTE_TEST:?}"
kube="${W19_KUBECONFIG:?}"
manager="${W19_MANAGER_CONTEXT:?}"
log="$run_dir/heading-proof-gazelle.log"
archive="$run_dir/heading-proof-gazelle.tar"
[[ ! -e $archive && ! -e $log ]]
[[ $(env KUBECONFIG="$kube" kubectl config current-context) == "$manager" ]]
tar -C "$run_dir" -cf "$archive" heading-proof.patch heading-proof.tree check-heading-proof-gazelle.sh
actual=$(sha256sum "$archive")
sha=${actual%% *}
object="${W19_BUILD_PREFIX:?}/$sha.tar"
gcloud storage cp --if-generation-match=0 "$archive" "gs://${W19_BUILD_BUCKET:?}/in/$object"
generation=$(gcloud storage objects describe "gs://${W19_BUILD_BUCKET:?}/in/$object" --format='value(generation)')
[[ $generation =~ ^[0-9]+$ ]]
printf 'W19_HEADING_METADATA_INPUT %s#%s@%s\n' "$object" "$generation" "$sha" | tee "$run_dir/heading-proof-gazelle-input.receipt"
body='set -euo pipefail; file=$(mktemp); tar -xOf /work/in/w19 check-heading-proof-gazelle.sh > "$file"; bash "$file" /work/heading-proof-gazelle-results'
args=(
  --ref fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
  --input "w19=$object#$generation@$sha" --class "${W19_BUILD_CLASS:?}" --project "${W19_BUILD_PROJECT:?}"
  --owner "${W19_BUILD_OWNER:?}" --namespace "${W19_BUILD_NAMESPACE:?}" --kind w19-inbox-gazelle
  --mem 12Gi --cpus 7 --work-disk 32Gi --deadline 1800 --expect-secs 1050
  --artifacts /work/heading-proof-gazelle-results --title 'INFRA-9221 Inbox heading Bazel metadata' --tail 32 --sh "$body"
)
run() {
  env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="${W19_PRIVATE_TMPDIR:?}" LEGION_REMOTE_TEST_MIRROR="$run_dir/runner.git" \
    bash "$runner" "${args[@]}" "$@"
}
preflight="$run_dir/heading-proof-gazelle-preflight"
run --dry-run --out "$preflight.log"
jq -e '.metadata.labels as $labels | ($labels | to_entries | any(.key | test("session"))) and ($labels | to_entries | any(.key | test("owner")))' "$preflight.job.json"
admitted=$(env KUBECONFIG="$kube" kubectl --context "$manager" -n "${W19_BUILD_NAMESPACE:?}" create --dry-run=server -f "$preflight.job.json" -o 'jsonpath={.spec.managedBy}')
printf 'managedBy=%s\n' "$admitted"
[[ $admitted == kueue.x-k8s.io/multikueue ]]
run --out "$log"
