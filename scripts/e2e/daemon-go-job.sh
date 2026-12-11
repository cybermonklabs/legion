#!/usr/bin/env bash
# Run named Go tests in a build Job with its own PostgreSQL and NATS.
# Needs git, jq, python3, kubectl, gcloud, a manager kubeconfig and the build bucket in LEGION_BUILD_JOB_SETTINGS.
set -euo pipefail
ref='' out='' patch='' image=''
timeout=60m deadline=7200 cpu=8 memory=32Gi race=false nats=true dry=false
session=${OMP_SESSION_ID:-} title=''
steps=() envs=()
refuse() { echo "daemon-go-job: $*" >&2; exit 2; }
while [ "$#" -gt 0 ]; do
  case "$1" in
    --race) race=true; shift ;;
    --no-nats) nats=false; shift ;;
    --dry-run) dry=true; shift ;;
    --ref|--step|--patch|--image|--timeout|--deadline|--cpu|--memory|--env|--session|--session-title|--out)
      [ "$#" -ge 2 ] || refuse "$1 needs a value"
      case "$1" in
        --ref) ref=$2 ;; --step) steps+=("$2") ;; --patch) patch=$2 ;; --image) image=$2 ;;
        --timeout) timeout=$2 ;; --deadline) deadline=$2 ;; --cpu) cpu=$2 ;; --memory) memory=$2 ;;
        --env) envs+=("$2") ;; --session) session=$2 ;; --session-title) title=$2 ;; --out) out=$2 ;;
      esac
      shift 2 ;;
    *) refuse "unknown flag: $1" ;;
  esac
done
here=$(cd "$(dirname "$0")" && pwd)
image=${image:-$(awk '/^# default-image: / {print $3; exit}' "$here/daemon-go-job.yaml")}
[ -n "$ref" ] && [ -n "$out" ] && [ "${#steps[@]}" -gt 0 ] || refuse '--ref, --out and at least one --step are required'
[[ $image =~ ^[^[:space:]@]+@sha256:[0-9a-f]{64}$ ]] || refuse '--image must be a digest'
[[ $deadline =~ ^[1-9][0-9]*$ ]] || refuse '--deadline must be seconds'
[[ $timeout = 0 || $timeout =~ ^([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|µs|μs|ms|s|m|h)(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|µs|μs|ms|s|m|h))*$ ]] || refuse '--timeout must be a Go duration'
[[ $cpu =~ ^[0-9]+([.][0-9]+)?m?$ ]] || refuse '--cpu is not a quantity'
[[ $memory =~ ^[0-9]+([.][0-9]+)?(Ki|Mi|Gi|Ti|k|M|G|T)?$ ]] || refuse '--memory is not a quantity'
for pair in "${envs[@]}"; do
  [[ $pair =~ ^LEGION_[A-Z0-9_]+= ]] || refuse "invalid --env: $pair"
  case "${pair%%=*}" in
    LEGION_TESTPG_DIR|LEGION_TEST_PG_DSN|LEGION_GO_JOB_ARTIFACTS|LEGION_TEST_NATS_URL|LEGION_TEST_NATS_MONITOR_URL)
      refuse 'runner-owned names: LEGION_TESTPG_DIR LEGION_TEST_PG_DSN LEGION_GO_JOB_ARTIFACTS LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL' ;;
  esac
done
root=$(cd "$here/../.." && pwd)
ref=$(git -C "$root" rev-parse --verify "$ref^{commit}" 2>/dev/null) || refuse 'ref is not a commit'
step_json='[]'
for step in "${steps[@]}"; do
  [[ $step != *$'\n'* && $step != *$'\r'* && $step == *:*:* && ${step//[^:]/} == '::' ]] || refuse "invalid step: $step"
  IFS=: read -r dir pkgs tests <<< "$step"
  [[ $dir =~ ^[A-Za-z0-9_./-]+$ && $dir != /* && /$dir/ != *'/../'* && -n $pkgs && -n $tests ]] || refuse "invalid step: $step"
  git -C "$root" cat-file -e "$ref:$dir/go.mod" 2>/dev/null || refuse "no go.mod at $dir in $ref"
  [[ $pkgs != ,* && $pkgs != *, && $pkgs != *,,* && $tests != ,* && $tests != *, && $tests != *,,* ]] || refuse "empty package or test in $step"
  IFS=, read -r -a package_list <<< "$pkgs"
  for name in "${package_list[@]}"; do [[ $name =~ ^[A-Za-z0-9_./-]+$ && $name != -* ]] || refuse "invalid package: $name"; done
  IFS=, read -r -a test_list <<< "$tests"
  for name in "${test_list[@]}"; do [[ $name =~ ^Test[A-Za-z0-9_]*$ ]] || refuse "invalid test: $name"; done
  step_json=$(jq -cn --argjson list "$step_json" --arg dir "$dir" --arg pkgs "$pkgs" --arg tests "$tests" '$list + [{dir:$dir, packages:($pkgs|split(",")), tests:($tests|split(","))}]')
done
settings=${LEGION_BUILD_JOB_SETTINGS:-}
[ -f "$settings" ] || refuse 'LEGION_BUILD_JOB_SETTINGS must name a JSON file'
jq -e '(.bucket | type == "string" and length > 0) and (.labelDomain | type == "string" and length > 0) and (.managerKubeconfig | type == "string" and length > 0) and (.nodeSelector | type == "object" and length > 0) and (.owner | type == "string" and length > 0) and (.project | type == "string" and length > 0)' "$settings" >/dev/null || refuse 'settings need bucket, labelDomain, managerKubeconfig, nodeSelector, owner and project'
[ -n "$session" ] || refuse '--session or OMP_SESSION_ID is required'
if [ -e "$out" ] || [ -L "$out" ]; then
  [ -d "$out" ] || refuse "--out is not a directory: $out"
  existing=$(find -L "$out" -mindepth 1 -maxdepth 1 -print -quit) || refuse "cannot read --out: $out"
  [ -z "$existing" ] || refuse "--out is not empty: $out"
fi
if [ -z "$title" ] && command -v envoy >/dev/null; then
  title=$(timeout 5s envoy ps --json 2>/dev/null | jq -r --arg id "$session" '[.[] | select(.session_id == $id) | .title | select(type == "string" and length > 0)] | first // empty') || true
fi
title=${title:-Daemon Go test Job}
trap 'echo "daemon-go-job: could not obtain a verdict" >&2; exit 3' ERR
mkdir -p "${TMPDIR:-$HOME/.cache}" "$out"
work=$(mktemp -d "${TMPDIR:-$HOME/.cache}/daemon-go-job.XXXXXXXX")
job='' downloaded=false finished=false create_pid=''
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  local status=$?
  trap - EXIT
  trap '' INT TERM HUP
  if [ -n "$create_pid" ]; then
    wait "$create_pid" 2>/dev/null || true
    if [ -s "$work/job-name" ]; then
      job=$(cat "$work/job-name")
    else
      candidates=$(kubectl --kubeconfig "$kube" -n "$namespace" get jobs -l "$label_domain/run=$run" -o json 2>/dev/null |
        jq -r --arg run "$run" --arg domain "$label_domain" '[.items[] | select(.metadata.labels[$domain + "/run"] == $run) | .metadata.name] | if length == 1 then .[0] else empty end') || true
      job=${candidates:-}
    fi
  fi
  if [ -n "$job" ] && [ "$finished" != true ]; then
    for ((n=1; n<=${#steps[@]}; n++)); do
      gcloud storage cp "$output/step-$n.log" "$out/step-$n.log" 2>/dev/null || true
    done
    kubectl --kubeconfig "$kube" -n "$namespace" delete job "$job" --ignore-not-found --wait=false >&2 || true
  fi
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
if [ -n "$patch" ]; then
  [ -f "$patch" ] || refuse 'patch is not a file'
  patch=$(realpath "$patch")
  GIT_INDEX_FILE="$work/check.index" git -C "$root" read-tree "$ref"
  GIT_INDEX_FILE="$work/check.index" git -C "$root" apply --cached --check "$patch" || refuse 'patch does not apply to the ref'
fi
bucket=$(jq -r .bucket "$settings")
project=$(jq -r .project "$settings")
label_domain=$(jq -r .labelDomain "$settings")
owner=$(jq -r .owner "$settings")
namespace=$(jq -r '.namespace // "builds"' "$settings")
kube=$(jq -r .managerKubeconfig "$settings")
worker_kube=$(jq -r '.workerKubeconfig // empty' "$settings")
worker_kube=${worker_kube:-${KUBECONFIG:-$kube}}
node_selector=$(jq -c .nodeSelector "$settings")
suffix=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
run="daemon-go-$(date -u +%Y%m%dT%H%M%SZ)-${ref:0:12}-$suffix"
input="gs://$bucket/in/builds/$project/$run"
output="gs://$bucket/out/builds/$project/$run"
env_json='{}'
for pair in "${envs[@]}"; do env_json=$(jq -cn --argjson env "$env_json" --arg key "${pair%%=*}" --arg value "${pair#*=}" '$env + {($key):$value}'); done
patch_sha=none
[ -z "$patch" ] || patch_sha=$(sha256sum "$patch" | cut -d ' ' -f1)
echo "patch sha256=$patch_sha"
bundle_gen=none bundle_sha=none patch_gen=none tools_gen=none tools_sha=none
if [ "$dry" = false ]; then
  if ! git -C "$root" merge-base --is-ancestor "$ref" origin/main; then
    # A bundle needs a named ref; a raw commit id alone creates no bundle head.
    git init --bare -q "$work/bundle.git"
    common=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir)
    objects="$common/objects"
    if [ -f "$common/shallow" ]; then cp "$common/shallow" "$work/bundle.git/shallow"; fi
    export GIT_ALTERNATE_OBJECT_DIRECTORIES="$objects"
    git --git-dir="$work/bundle.git" config remote.origin.url https://github.com/cybermonklabs/legion
    git --git-dir="$work/bundle.git" config remote.origin.promisor true
    git --git-dir="$work/bundle.git" config remote.origin.partialclonefilter blob:none
    git --git-dir="$work/bundle.git" update-ref refs/heads/input "$ref"
    git --git-dir="$work/bundle.git" update-ref refs/heads/base "$(git -C "$root" rev-parse origin/main)"
    git --git-dir="$work/bundle.git" bundle create "$work/legion.bundle" refs/heads/input --not refs/heads/base
    unset GIT_ALTERNATE_OBJECT_DIRECTORIES
    bundle_sha=$(sha256sum "$work/legion.bundle" | cut -d ' ' -f1)
    gcloud storage cp --if-generation-match=0 "$work/legion.bundle" "$input/legion.bundle"
    bundle_gen=$(gcloud storage objects describe "$input/legion.bundle" --format='value(generation)')
  fi
  if [ -n "$patch" ]; then
    gcloud storage cp --if-generation-match=0 "$patch" "$input/change.patch"
    patch_gen=$(gcloud storage objects describe "$input/change.patch" --format='value(generation)')
  fi
  tar -C "$here/lib" -cf "$work/tools.tar" daemon-go-job-run.sh report-port.sh
  tools_sha=$(sha256sum "$work/tools.tar" | cut -d ' ' -f1)
  gcloud storage cp --if-generation-match=0 "$work/tools.tar" "$input/tools.tar"
  tools_gen=$(gcloud storage objects describe "$input/tools.tar" --format='value(generation)')
fi
config=$(jq -cn --arg run "$run" --arg job '' --arg ref "$ref" --arg patch_sha256 "$patch_sha" --arg image "$image" --arg timeout "$timeout" --argjson env "$env_json" --argjson steps "$step_json" --argjson race "$race" --argjson nats "$nats" '{run:$run,job:$job,ref:$ref,patch_sha256:$patch_sha256,image:$image,env:$env,steps:$steps,timeout:$timeout,race:$race,nats:$nats}' | base64 -w0)
# JSON strings are valid YAML scalars and keep input values out of the pod's shell program.
export NAMESPACE="$namespace" OWNER="$owner" PROJECT="$project" LABEL_DOMAIN="$label_domain" RUN_LABEL="$run" SESSION="$session" SESSION_TITLE="$title" DEADLINE="$deadline" NODE_SELECTOR="$node_selector" IMAGE="$image" INPUT="$input" OUTPUT="$output" REF="$ref" BUNDLE_GENERATION="$bundle_gen" BUNDLE_SHA256="$bundle_sha" PATCH_GENERATION="$patch_gen" PATCH_SHA256="$patch_sha" TOOLS_GENERATION="$tools_gen" TOOLS_SHA256="$tools_sha" CONFIG="$config" CPU="$cpu" MEMORY="$memory"
python3 -c 'import json,os,re,sys; s=open(sys.argv[1]).read(); raw={"LABEL_DOMAIN","DEADLINE","NODE_SELECTOR"}; print(re.sub(r"\$\{([A-Z0-9_]+)\}", lambda m: os.environ[m[1]] if m[1] in raw else json.dumps(os.environ[m[1]], ensure_ascii=False), s),end="")' "$here/daemon-go-job.yaml" > "$work/job.yaml"
cp "$work/job.yaml" "$out/job.yaml"
managed=$(kubectl --kubeconfig "$kube" -n "$namespace" create --dry-run=server -f "$work/job.yaml" -o 'jsonpath={.spec.managedBy}') || exit 3
[ "$managed" = kueue.x-k8s.io/multikueue ] || { echo "manager did not admit MultiKueue: $managed" >&2; exit 3; }
[ "$dry" = false ] || { echo "rendered $out/job.yaml"; exit 0; }
(trap '' INT TERM HUP; kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s create -f "$work/job.yaml" -o 'jsonpath={.metadata.name}' > "$work/job-name") &
create_pid=$!
wait "$create_pid" || exit 3
job=$(cat "$work/job-name")
create_pid=''
[ -n "$job" ] || exit 3
echo "Job $job: $output"
failed_details='[]'
worker_context=''
worker_cluster=''
observe_failed_pods() {
  local snapshot=$1 workload cluster contexts context pods pod name uid node since until pod_events node_events record previous
  workload=$(jq -r '.spec.template.metadata.annotations["kueue.x-k8s.io/workload"] // .metadata.annotations["kueue.x-k8s.io/prebuilt-workload-name"] // .metadata.labels["kueue.x-k8s.io/prebuilt-workload-name"] // empty' <<<"$snapshot") || return 0
  if [ -z "$workload" ]; then
    uid=$(jq -r '.metadata.uid // empty' <<<"$snapshot") || return 0
    [ -n "$uid" ] || return 0
    workload=$(kubectl --kubeconfig "$kube" -n "$namespace" get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" -o json 2>/dev/null |
      jq -r 'if (.items | length) == 1 then .items[0].metadata.name else empty end') || return 0
  fi
  if [ -n "$workload" ]; then
    cluster=$(kubectl --kubeconfig "$kube" -n "$namespace" get workload "$workload" -o json 2>/dev/null | jq -r '.status.clusterName // empty') || cluster=''
    if [ -n "$cluster" ] && [ "$cluster" != "$worker_cluster" ]; then
      contexts=$(KUBECONFIG="$worker_kube" kubectl config get-contexts -o name 2>/dev/null) || contexts=''
      context=$(jq -Rn --arg cluster "$cluster" '[inputs | select(. == $cluster or endswith("_" + $cluster))] | if length == 1 then .[0] else empty end' <<<"$contexts") || context=''
      worker_context=$context
      if [ -n "$context" ]; then worker_cluster=$cluster; else worker_cluster=''; fi
    fi
  fi
  [ -n "$worker_context" ] || return 0
  pods=$(KUBECONFIG="$worker_kube" kubectl --context "$worker_context" -n "$namespace" get pods -l "job-name=$job" -o json 2>/dev/null) || return 0
  jq -e '.items | type == "array"' <<<"$pods" >/dev/null || return 0
  while IFS= read -r pod; do
    name=$(jq -r '.metadata.name // empty' <<<"$pod")
    uid=$(jq -r '.metadata.uid // .metadata.name // empty' <<<"$pod")
    node=$(jq -r '.spec.nodeName // empty' <<<"$pod")
    [ -n "$name" ] && [ -n "$uid" ] || continue
    since=$(jq -r '.metadata.creationTimestamp // empty' <<<"$pod")
    until=$(jq -r '[.status.containerStatuses[]?.state.terminated.finishedAt // empty] | max // empty' <<<"$pod")
    pod_events='null'
    if record=$(KUBECONFIG="$worker_kube" kubectl --context "$worker_context" -n "$namespace" get events --field-selector "involvedObject.name=$name" -o json 2>/dev/null); then
      pod_events=$(jq -c --arg name "$name" --arg uid "$uid" '[.items[]? | select(.involvedObject.name == $name and (.involvedObject.uid // $uid) == $uid) | {reason, message, time:(.lastTimestamp // .eventTime // .metadata.creationTimestamp // null)}]' <<<"$record") || pod_events='null'
    fi
    node_events='null'
    if [ -n "$node" ] && record=$(KUBECONFIG="$worker_kube" kubectl --context "$worker_context" get events -A --field-selector "involvedObject.kind=Node,involvedObject.name=$node" -o json 2>/dev/null); then
      node_events=$(jq -c --arg node "$node" --arg since "$since" --arg until "$until" '[.items[]? | select(.involvedObject.kind == "Node" and .involvedObject.name == $node and .reason == "Shutdown") | (.lastTimestamp // .eventTime // .metadata.creationTimestamp // "") as $time | select(($since == "" or ($time != "" and $time[0:19] >= $since[0:19])) and ($until == "" or ($time != "" and $time[0:19] <= $until[0:19]))) | {reason, message, time:(if $time == "" then null else $time end)}]' <<<"$record") || node_events='null'
    fi
    record=$(jq -cn --argjson pod "$pod" --argjson events "$pod_events" --argjson node_events "$node_events" '{uid:($pod.metadata.uid // $pod.metadata.name), name:$pod.metadata.name, node:($pod.spec.nodeName // null), reason:($pod.status.reason // null), message:($pod.status.message // null), terminated:[$pod.status.containerStatuses[]? | select(.state.terminated != null) | {container:.name, reason:(.state.terminated.reason // null), exitCode:(.state.terminated.exitCode // null), signal:(.state.terminated.signal // null)}], conditions:($pod.status.conditions // []), events:$events, node_shutdown_events:$node_events}') || return 0
    previous=$(jq -c --arg uid "$uid" '.[] | select(.uid == $uid)' <<<"$failed_details")
    if [ -n "$previous" ]; then
      record=$(jq -cn --argjson old "$previous" --argjson new "$record" '$new | .events = (.events // $old.events) | .node_shutdown_events = (.node_shutdown_events // $old.node_shutdown_events)') || return 0
    fi
    failed_details=$(jq -cn --argjson old "$failed_details" --argjson new "$record" 'reduce ($old[], $new) as $pod ({}; .[$pod.uid] = $pod) | [.[]] | sort_by(.name)') || return 0
  done < <(jq -c '.items[] | select(.status.phase == "Failed")' <<<"$pods")
}
record_pod_evidence() {
  local snapshot=$1 base=$2 upload_required=$3
  failed_pods=$(jq -er '(.status.failed // 0) | select(type == "number" and . >= 0 and floor == .)' <<<"$snapshot") || return 3
  jq --arg job "$job" --argjson failed "$failed_pods" --argjson details "$failed_details" '.job=$job | .job_failed_pods=$failed | .job_failed_pod_details=$details' "$base" > "$work/run.json" || return 3
  mv "$work/run.json" "$out/run.json"
  if ! gcloud storage cp "$out/run.json" "$output/run.json"; then
    [ "$upload_required" = false ] || return 3
    echo 'could not upload failed pod evidence' >&2
  fi
  echo "Job failed pods: $failed_pods"
  while IFS= read -r failure; do printf 'FAILED POD %s\n' "$failure"; done < <(jq -c '.[]' <<<"$failed_details")
}
validate_pod_evidence() {
  if [ "$(jq 'length' <<<"$failed_details")" -ne "$failed_pods" ]; then
    echo "failed pod evidence incomplete: recorded $(jq 'length' <<<"$failed_details") of $failed_pods" >&2
    return 1
  fi
  if ! jq -e 'all(.[]; any(.terminated[]; (.reason | type) == "string" and (.exitCode | type) == "number") or ((.node_shutdown_events // []) | length > 0))' <<<"$failed_details" >/dev/null; then
    echo 'failed pod termination and node-shutdown evidence unavailable' >&2
    return 1
  fi
}
record_failed_job() {
  local snapshot=$1
  printf '{}\n' > "$work/run-base.json"
  if record_pod_evidence "$snapshot" "$work/run-base.json" false; then
    validate_pod_evidence || true
  else
    echo 'could not record failed pod evidence' >&2
  fi
}
complete=false
last_state=''
read_failures=0
wait_end=$((SECONDS + deadline + 3600))
admission=''
while [ "$SECONDS" -lt "$wait_end" ]; do
  if ! state=$(kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json); then
    read_failures=$((read_failures + 1))
    if [ "$read_failures" -ge 3 ]; then
      [ -z "$last_state" ] || record_failed_job "$last_state"
      echo 'cannot read Job state' >&2
      exit 3
    fi
    sleep 15
    continue
  fi
  read_failures=0
  last_state=$state
  observe_failed_pods "$state"
  if gcloud storage cp "$output/verdict.tsv" "$out/verdict.tsv" 2>/dev/null; then downloaded=true; fi
  current_admission=$(jq -r '"suspended=\(.spec.suspend // false) start=\(.status.startTime // "not-started")"' <<<"$state")
  if [ "$current_admission" != "$admission" ]; then
    echo "Job admission: $current_admission"
    admission=$current_admission
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Failed" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    record_failed_job "$state"
    if gcloud storage cp "$output/bootstrap.log" "$work/bootstrap.log" 2>/dev/null && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    echo 'Job failed before completion' >&2
    exit 3
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Complete" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    if gcloud storage cp "$output/verdict.tsv" "$out/verdict.tsv" 2>/dev/null; then downloaded=true; complete=true; break; fi
    record_failed_job "$state"
    if gcloud storage cp "$output/bootstrap.log" "$work/bootstrap.log" 2>/dev/null && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    echo 'Job ended before verdict' >&2
    exit 3
  fi
  sleep 15
done
if [[ $complete != true || $downloaded != true || ! -s "$out/verdict.tsv" ]]; then
  [ -z "$last_state" ] || record_failed_job "$last_state"
  echo 'no completed verdict' >&2
  exit 3
fi
jq -r 'to_entries[] as $s | $s.value.tests[] | "\($s.key + 1)\t\(.)"' <<<"$step_json" > "$work/expected"
awk -F '\t' 'NF != 4 { exit 1 }' "$out/verdict.tsv" || { echo 'malformed verdict' >&2; exit 3; }
cut -f 1,2 "$out/verdict.tsv" > "$work/actual"
diff -u "$work/expected" "$work/actual" || { echo 'verdict does not match the requested tests' >&2; exit 3; }
gcloud storage cp "$output/run.json" "$out/run.json" || exit 3
for ((n=1; n<=${#steps[@]}; n++)); do
  gcloud storage cp "$output/step-$n.log" "$out/step-$n.log" || exit 3
  gcloud storage cp "$output/step-$n.stderr.log" "$out/step-$n.stderr.log" || exit 3
done
gcloud storage cp "$output/artifacts.tar" "$work/artifacts.tar" || exit 3
archive_size=$(stat -c %s "$work/artifacts.tar")
[[ $archive_size =~ ^[0-9]+$ ]] && [ "$archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB' >&2; exit 3; }
mkdir -p "$out/artifacts"
tar -xf "$work/artifacts.tar" -C "$out/artifacts" --strip-components=1 || exit 3
state=$(kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json) || exit 3
observe_failed_pods "$state"
jq -e --argjson count "${#steps[@]}" '.step_exit_codes | type == "array" and length == $count and all(.[]; type == "number" and . >= 0 and floor == .)' "$out/run.json" >/dev/null || exit 3
record_pod_evidence "$state" "$out/run.json" true || exit 3
validate_pod_evidence || exit 3
result=0
if jq -e 'any(.step_exit_codes[]; . != 0)' "$out/run.json" >/dev/null; then result=1; fi
while IFS=$'\t' read -r number name verdict packages || [ -n "$number" ]; do
  [ -n "$number" ] && [ -n "$name" ] && [ -n "$packages" ] || exit 3
  case "$verdict" in PASS|FAIL|SKIP|MISSING) ;; *) exit 3 ;; esac
  printf 'RESULT %s %s packages=%s\n' "$name" "${verdict,,}" "$packages"
  [ "$verdict" = PASS ] || result=1
done < "$out/verdict.tsv"
if [ "$result" = 0 ]; then echo 'VERDICT pass'; else echo 'VERDICT fail'; fi
finished=true
exit "$result"
