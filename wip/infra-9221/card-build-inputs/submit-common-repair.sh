#!/usr/bin/env bash
set -euo pipefail
private=${CARD_RECEIPTS_DIR:?}
receipt=$(realpath -e "${1:?admitted comparison directory required}")
[[ $receipt == "$private"/common-repair.* && -d $receipt ]]
manager=${CARD_BUILD_CONTEXT:?}
config=${CARD_BUILD_KUBECONFIG:?}
k=(env KUBECONFIG="$config" KUBECTL_ROUTE=off CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true kubectl --context "$manager" -n builds)
g=(env CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true gcloud storage)
sha256sum -c "$receipt/admitted.sha256"
[[ $(<"$receipt/server-admission.txt") == kueue.x-k8s.io/multikueue ]]
read -r commit tree driver <"$receipt/candidate.txt"
[[ $commit =~ ^[0-9a-f]{40}$ && $tree =~ ^[0-9a-f]{40}$ && $driver =~ ^[0-9a-f]{64}$ ]]
jq -e --arg driver "$driver" '.metadata.annotations["theorem.dev/comparison-driver-sha256"] == $driver' "$receipt/candidate.job.json"
printf '%s  %s\n' "$driver" "$receipt/worker.sh" | sha256sum -c -
run=$(jq -er '.metadata.labels["legion-remote-test/run"] | select(test("^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}$"))' "$receipt/candidate.job.json")
output="gs://${CARD_BUILD_BUCKET:?}/out/legion/$run"
claim="$private/common-repair-submitted-$commit-$driver"
if [[ -e $claim ]]; then
  cat "$claim"
  echo 'Recover the existing submission for this commit.' >&2
  exit 65
fi
"${k[@]}" get jobs -l "legion-remote-test/run=$run" -o json >"$receipt/recovery-jobs.json"
jq -e '.items | length == 0' "$receipt/recovery-jobs.json"
if known=$("${g[@]}" objects describe "$output/one-shot-claim" --format='value(generation)' 2>&1); then
  printf 'Existing claim for %s at generation %s\n' "$run" "$known" >&2
  exit 65
fi
[[ $known == *'not found: 404'* ]]
( set -C; printf '%s\n' "$receipt" >"$claim" )
"${k[@]}" create -f "$receipt/candidate.job.json" -o json >"$receipt/created.job.json"
job=$(jq -er '.metadata.name' "$receipt/created.job.json")
uid=$(jq -er '.metadata.uid' "$receipt/created.job.json")
jq -e --arg run "$run" '{job:.metadata.name,uid:.metadata.uid,run:.metadata.labels["legion-remote-test/run"],owner:.metadata.labels.owner,session:.metadata.labels["theorem.dev/omp-session"],managedBy:.spec.managedBy} | select(.run==$run)' "$receipt/created.job.json"

exec {fd}< <(exec "${k[@]}" get job "$job" --watch --output-watch-events -o json)
watcher=$!
trap 'kill "$watcher" 2>/dev/null || true' EXIT
jq -ne --arg uid "$uid" 'first(inputs | .object | select(.metadata.uid==$uid and any(.status.conditions[]?; (.status=="True") and (.type=="Complete" or .type=="Failed"))))' <&"$fd" >"$receipt/terminal.job.json"
exec {fd}<&-
kill "$watcher" 2>/dev/null || true
wait "$watcher" 2>/dev/null || true
trap - EXIT
jq -e '{job:.metadata.name,conditions:.status.conditions}' "$receipt/terminal.job.json"

"${g[@]}" objects describe "$output/artifacts.tar.gz" --format=json >"$receipt/artifact.describe.json"
generation=$(jq -er '.generation | tostring | select(test("^[1-9][0-9]+$"))' "$receipt/artifact.describe.json")
"${g[@]}" cp --no-clobber "$output/artifacts.tar.gz#$generation" "$receipt/artifacts.tar.gz"
sha256sum "$receipt/artifacts.tar.gz"
tar -xOzf "$receipt/artifacts.tar.gz" task67-common-repair/source.txt task67-common-repair/status.txt
printf 'https://storage.cloud.google.com/${CARD_BUILD_BUCKET:?}/out/legion/%s/artifacts.tar.gz?generation=%s\n' "$run" "$generation"
jq -e 'any(.status.conditions[]?; .type=="Complete" and .status=="True")' "$receipt/terminal.job.json"
