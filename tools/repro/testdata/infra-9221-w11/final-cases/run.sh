set -euo pipefail
proof="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
config="${W11_KUBECONFIG:?}"
manager="${W11_MANAGER_CONTEXT:?}"
runner="${W11_REMOTE_TEST_RUNNER:?}"
archive="$proof/w11-input.tar.gz"
read -r digest _ < <(sha256sum "$archive")
object="legion/infra-9221-w11-final-cases/$digest/input.tar.gz"
uri="gs://${W11_BUILD_BUCKET:?}/in/$object"
test "$(env KUBECONFIG="$config" kubectl config current-context)" = "$manager"
if [[ $1 == stage ]]; then
  gcloud storage cp --if-generation-match=0 --print-created-message "$archive" "$uri"
fi
generation=$(gcloud storage objects describe "$uri" --format='value(generation)')
[[ $generation =~ ^[1-9][0-9]*$ ]]
ref=710e9549fe167dffc22a7cd1a9e511a89e06555e
args=(--ref "$ref" --namespace builds --owner engineering --project infra --title 'INFRA-9221 W11 two web cases and reparent notice' --one-shot --class build-nosandbox --cpus 8 --cpu-request 6 --mem 16Gi --mem-request 6Gi --work-disk 16Gi --deadline 1800 --input "w11-input.tar.gz=$object#$generation@$digest" --artifacts /work/w11-final-cases)
launch='proof=$(mktemp -d "${RUNNER_TEMP:?}/w11-input.XXXXXX") && tar -xzf "$RT_INPUTS/w11-input.tar.gz" -C "$proof" && RT_INPUTS="$proof" bash "$proof/prove.sh"'
case $1 in
  stage)
    env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG KUBECONFIG="$config" "$runner" "${args[@]}" --out "$proof/preflight.log" --dry-run --sh "$launch"
    env KUBECONFIG="$config" kubectl --context "$manager" -n builds create --dry-run=server -f "$proof/preflight.job.json" -o json | jq -e --arg session "${W11_SESSION_ID:?}" --arg input "$object#$generation@$digest" '
      select(.spec.managedBy == "kueue.x-k8s.io/multikueue" and .spec.suspend == true and .metadata.labels.owner == "engineering" and .metadata.labels.project == "infra" and .metadata.labels["theorem.dev/omp-session"] == "01a280fc-a1a4-733f-b0ea-4c6dc87b626d" and any(.spec.template.spec.containers[].env[]; .name == "RT_INPUT_SPECS" and (.value | contains($input))))
      | {managedBy:.spec.managedBy, owner:.metadata.labels.owner, project:.metadata.labels.project, session:.metadata.labels["theorem.dev/omp-session"]}' | tee "$proof/manager-dry-run.json"
    printf '%s %s\n' "$digest" "$generation" > "$proof/approved-input.txt"
    ;;
  submit)
    read -r expected_digest expected_generation < "$proof/approved-input.txt"
    test "$expected_digest $expected_generation" = "$digest $generation"
    env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG KUBECONFIG="$config" "$runner" "${args[@]}" --out "$proof/final-cases.log" --sh "$launch"
    ;;
  *) exit 64 ;;
esac
