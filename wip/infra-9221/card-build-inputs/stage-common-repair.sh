#!/usr/bin/env bash
set -euo pipefail
root=${CARD_SOURCE_WORKTREE:?}
private=${CARD_RECEIPTS_DIR:?}
frozen=${CARD_RUNNER_DIR:?}
base=b626939c4e479c5441df10ef4b2fa103f77c555e
old=a6073e0c046dd61476de78362e0de831ac331987
manager=${CARD_BUILD_CONTEXT:?}
config=${CARD_BUILD_KUBECONFIG:?}
session=${CARD_BUILD_SESSION:?}
actual=${1:?candidate commit is required}
[[ $actual =~ ^[0-9a-f]{40}$ && $actual != "$old" ]]
cd "$root"
[[ $(git rev-parse HEAD) == "$actual" && $(git show -s --format=%P HEAD) == "$old" ]]
[[ -z $(git --no-optional-locks status --porcelain=v1) ]]
tree=$(git rev-parse HEAD^{tree})
[[ "$tree" != 1749215c0a9d7a81a1251ea0aae586abc8bf2406 ]]
run=$(mktemp -d "$private/common-repair.XXXXXX")
printf '%s\n' "$run"
git cat-file commit "$actual" >"$run/candidate.commit"
git diff --binary --full-index "$old" "$actual" >"$run/candidate.patch"
[[ $(git hash-object -t commit "$run/candidate.commit") == "$actual" && -s "$run/candidate.patch" ]]
mkdir "$run/index-check"
idx="$run/index-check/index"
env GIT_INDEX_FILE="$idx" git read-tree "$old"
if env GIT_INDEX_FILE="$idx" git apply --cached --reverse --check "$run/candidate.patch"; then
  echo 'The candidate patch unexpectedly reverses on its base.' >&2
  exit 31
fi
env GIT_INDEX_FILE="$idx" git apply --cached --check "$run/candidate.patch"
env GIT_INDEX_FILE="$idx" git apply --cached "$run/candidate.patch"
[[ $(env GIT_INDEX_FILE="$idx" git write-tree) == "$tree" ]]

g=(env CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true gcloud storage)
k=(env KUBECONFIG="$config" KUBECTL_ROUTE=off CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true kubectl --context "$manager" -n builds)
inputs=()
for file in candidate.commit candidate.patch; do
  sum=$(sha256sum "$run/$file")
  sum=${sum%% *}
  object="infra-9221/shared-card-$actual-$sum.$file"
  if received=$("${g[@]}" objects describe "gs://${CARD_BUILD_BUCKET:?}/in/$object" --format='value(generation)' 2>"$run/$file.describe-error"); then
    [[ $received =~ ^[1-9][0-9]+$ ]]
    "${g[@]}" cat "gs://${CARD_BUILD_BUCKET:?}/in/$object#$received" | sha256sum -c <(printf '%s  -\n' "$sum")
  else
    grep -Eq '404|not found' "$run/$file.describe-error"
    "${g[@]}" cp --if-generation-match=0 "$run/$file" "gs://${CARD_BUILD_BUCKET:?}/in/$object"
    received=$("${g[@]}" objects describe "gs://${CARD_BUILD_BUCKET:?}/in/$object" --format='value(generation)')
    [[ $received =~ ^[1-9][0-9]+$ ]]
  fi
  inputs+=(--input "$file=$object#$received@$sum")
  printf '%s %s %s\n' "$object" "$received" "$sum" >>"$run/input-pins.txt"
done
input=${CARD_ORIGINAL_INPUT:?}
cp "$private/run-common-repair.sh" "$run/worker.sh"
driver=$(sha256sum "$run/worker.sh")
driver=${driver%% *}
cmd=$(printf 'bash -c %q common-repair %q %q' "$(<"$run/worker.sh")" "$actual" "$tree")

env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  KUBECONFIG="$config" KUBECTL_ROUTE=off TMPDIR="$run" \
  CLOUDSDK_CONTAINER_USE_APPLICATION_DEFAULT_CREDENTIALS=true OMP_SESSION_ID="$session" \
  LEGION_REMOTE_TEST_MIRROR="$frozen/mirror.git" LEGION_REMOTE_TEST_SRC_BUNDLE=off \
  bash "$frozen/legion-remote-test.sh" --ref "$base" --input "$input" "${inputs[@]}" \
  --owner engineering --project infra --kind infra9221-shared-card-comparison \
  --title "INFRA-9221 original shared-card checks ${actual:0:12}" --class build-nosandbox \
  --browser --one-shot --cpus 7 --cpu-request 2 --mem 6Gi --mem-request 6Gi \
  --work-disk 16Gi --shm 1Gi --deadline 3600 --expect-secs 1353 \
  --artifacts /work/task67-common-repair --out "$run/rendered.log" --dry-run --sh "$cmd"

jq --arg session "$session" --arg driver "$driver" '
  if .metadata.labels.owner != "engineering" or .metadata.labels.project != "infra" or
     .metadata.labels["theorem.dev/omp-session"] != $session or
     .spec.template.metadata.labels["theorem.dev/omp-session"] != $session or
     .spec.backoffLimit != 0 then error("unexpected job labels or retry policy") else . end
  | .metadata.annotations["theorem.dev/comparison-driver-sha256"]=$driver
  | .spec.template.metadata.annotations["size.theorem.dev/source"]="measured"
  | .spec.template.metadata.annotations["size.theorem.dev/test"]=({
      artifact: "20261228T163719Z-b626939c4e47-170f/artifacts.tar.gz#1798477279593480",
      seconds: 1353, mean_cpu_cores: 0.85, busiest_minute_cores: 1.84,
      memory_peak_gib: 4.88, scratch_gib_reported: 6.9,
      chosen: "2 CPU requested, 7 CPU cap, 6 GiB memory, 16 GiB disk, 1 GiB shm"
    } | tojson)
' "$run/rendered.job.json" >"$run/candidate.job.json"

managed=$("${k[@]}" create --dry-run=server -f "$run/candidate.job.json" -o jsonpath='{.spec.managedBy}')
printf '%s\n' "$managed" | tee "$run/server-admission.txt"
[[ $managed == kueue.x-k8s.io/multikueue ]]
printf '%s %s %s\n' "$actual" "$tree" "$driver" >"$run/candidate.txt"
sha256sum "$run/candidate.job.json" >"$run/admitted.sha256"
printf 'Admission receipt: %s\n' "$run"
