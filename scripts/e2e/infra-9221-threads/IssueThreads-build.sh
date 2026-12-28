#!/usr/bin/env bash
set -euo pipefail
here=${BASH_SOURCE[0]%/*}
manifest=${W15_SOURCE_MANIFEST:?}
runner=${W15_BUILD_RUNNER:?}
suite=${1:?name of a check}
ref=7e3d551c2762eddc58fb9c02969a77d41f10ca1e
worker_class=build-nosandbox-spot
case $suite in
  browser) work_disk=48Gi; mem=16Gi; cpus=8; expected=900; deadline=2400; mode=(--browser) ;;
  visual) work_disk=64Gi; mem=28Gi; cpus=8; expected=1700; deadline=4000; mode=(--bazel-action-cache) ;;
  reply|reply-v2) work_disk=48Gi; mem=16Gi; cpus=8; expected=560; deadline=1800; mode=(--browser) ;;
  shared|actions|audit|audit-stubs) ref=0fa3b18050b1199c3abb74728908f4188643a37a; work_disk=48Gi; mem=16Gi; cpus=8; expected=1200; deadline=2400; mode=(--browser) ;;
  bound) ref=0fa3b18050b1199c3abb74728908f4188643a37a; worker_class=build; work_disk=64Gi; mem=20Gi; cpus=8; expected=1350; deadline=2700; mode=(--postgres-data-disk 16Gi) ;;
  qualify|audit-bazel) ref=0fa3b18050b1199c3abb74728908f4188643a37a; work_disk=64Gi; mem=28Gi; cpus=8; expected=1800; deadline=4000; mode=(--bazel-action-cache) ;;
  *) exit 64 ;;
esac
args=()
if [[ $suite != shared && $suite != bound && $suite != actions && $suite != qualify && $suite != audit* ]]; then
  for layer in threads-alone add-plan join fix; do
    args+=(--input "$(jq -er --arg layer "$layer" '.patches[$layer].input' "$manifest")")
  done
fi
if [[ $suite == visual ]]; then
  args+=(--input "$(jq -er '.patches["without-tabs"].input' "$manifest")")
fi
if [[ $suite == reply-v2 ]]; then
  while IFS= read -r input; do
    args+=(--input "$input")
  done < "${W15_INPUT_MANIFEST_DIR:?}/IssueThreads-reply-v2-inputs.txt"
  [[ ${#args[@]} == 12 ]]
fi
if [[ $suite == shared || $suite == bound || $suite == actions || $suite == qualify || $suite == audit* ]]; then
  while IFS= read -r input; do
    args+=(--input "$input")
  done < "${W15_INPUT_MANIFEST_DIR:?}/IssueThreads-$suite-inputs.txt"
  case $suite in
    actions) [[ ${#args[@]} == 6 ]] ;;
    qualify|audit-bazel|audit-stubs) [[ ${#args[@]} == 2 ]] ;;
    *) [[ ${#args[@]} == 8 ]] ;;
  esac
fi
log="$here/IssueThreads-$suite${W15_EVIDENCE_SUFFIX:-}.log"
[[ ! -s $log ]] || { printf 'Recover existing %s before submitting anything\n' "$log" >&2; exit 2; }
run=(env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG OMP_SESSION_ID="${PI_SESSION_ID:?}" bash "$runner"
  --ref "$ref" --owner "${W15_BUILD_OWNER:?}" --project "${W15_BUILD_PROJECT:?}" --namespace "${W15_BUILD_NAMESPACE:?}" --title "INFRA-9221 W15 $suite"
  --kind threads-reply-window --class "$worker_class" --cpus "$cpus" --mem "$mem" --work-disk "$work_disk" --deadline "$deadline" --expect-secs "$expected"
  --submit-once --artifacts /work/out/w15 --tail 12 --out "$log" "${mode[@]}" "${args[@]}"
  --sh "$(<"$here/IssueThreads-$suite-payload.sh")")
"${run[@]}" --out "${log%.log}-preflight.log" --dry-run
admitted=$(KUBECONFIG="${W15_BUILD_KUBECONFIG:?}" kubectl --context "${W15_BUILD_CONTEXT:?}" -n "${W15_BUILD_NAMESPACE:?}" create --dry-run=server -f "${log%.log}-preflight.job.json" -o json)
receipt=$(jq -e --arg session "$PI_SESSION_ID" --arg owner "$W15_BUILD_OWNER" 'select(.spec.managedBy=="kueue.x-k8s.io/multikueue" and .spec.suspend==true) | {manager:.spec.managedBy, labels:.metadata.labels, podLabels:.spec.template.metadata.labels, deadline:.spec.activeDeadlineSeconds} | select(.labels["theorem.dev/omp-session"]==$session and .labels.owner==$owner and .podLabels["theorem.dev/omp-session"]==$session and .podLabels.owner==$owner)' <<<"$admitted")
printf '%s\n' "$receipt" | tee "${log%.log}-admission.json"
exec "${run[@]}"
