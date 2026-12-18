#!/usr/bin/env bash
# Run named Go tests in a build Job with its own PostgreSQL and NATS.
# Needs git, jq, python3, kubectl, gcloud, a manager kubeconfig and the build bucket in LEGION_BUILD_JOB_SETTINGS.
# A step's test list is comma-separated, or @<file> for a file of test names, one per line: the kernel refuses
# any one argument or environment string over 128 KiB (MAX_ARG_STRLEN), which a whole package's names exceed,
# so no list of test names travels as one argument here or into the Job.
# The verdict is pass (exit 0) when every named test passed, skipped (exit 0, each skip named with its
# message) when some skipped and none failed, fail (exit 1) on a failure, a missing name or a nonzero
# go test exit, and unknown (exit 3) when no named test ran to a result. --no-skips fails a skip.
set -euo pipefail
ref='' out='' patch='' image=''
timeout=60m deadline=7200 cpu=8 memory=32Gi race=false nats=true dry=false no_skips=false
wait_slack=${LEGION_DAEMON_GO_JOB_WAIT_SLACK:-3600}
session=${OMP_SESSION_ID:-} title=''
steps=() envs=()
refuse() { echo "daemon-go-job: $*" >&2; exit 2; }
while [ "$#" -gt 0 ]; do
  case "$1" in
    --race) race=true; shift ;;
    --no-nats) nats=false; shift ;;
    --dry-run) dry=true; shift ;;
    --no-skips) no_skips=true; shift ;;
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
[[ $wait_slack =~ ^(0|[1-9][0-9]*)$ ]] || refuse 'LEGION_DAEMON_GO_JOB_WAIT_SLACK must be nonnegative decimal seconds without leading zeroes'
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
# daemon_go_tools_tar <tar>: the Job's tools.tar: the runner, the port reporter it sources, and the
# nats-server fetch it runs beside itself. The Job checks out REF, which may predate
# .github/scripts/fetch-ci-tool.sh, so the runner never takes the fetch from REF. The three fetch
# files keep their layout from the root, so ci-tools.sh's default manifest, ../ci-tools.yaml from
# its own directory, resolves. lib/daemon-go-job.test.ts stages its runner with this function.
daemon_go_tools_tar() {
  tar -cf "$1" -C "$here/lib" daemon-go-job-run.sh report-port.sh \
    -C "$root" .github/scripts/fetch-ci-tool.sh .github/scripts/ci-tools.sh .github/ci-tools.yaml
}
ref=$(git -C "$root" rev-parse --verify "$ref^{commit}" 2>/dev/null) || refuse 'ref is not a commit'
step_lines=''
for step in "${steps[@]}"; do
  [[ $step != *$'\n'* && $step != *$'\r'* && $step == *:*:* && ${step//[^:]/} == '::' ]] || refuse "invalid step: $step"
  IFS=: read -r dir pkgs tests <<< "$step"
  [[ $dir =~ ^[A-Za-z0-9_./-]+$ && $dir != /* && /$dir/ != *'/../'* && -n $pkgs && -n $tests ]] || refuse "invalid step: $step"
  git -C "$root" cat-file -e "$ref:$dir/go.mod" 2>/dev/null || refuse "no go.mod at $dir in $ref"
  [[ $pkgs != ,* && $pkgs != *, && $pkgs != *,,* ]] || refuse "empty package or test in $step"
  IFS=, read -r -a package_list <<< "$pkgs"
  for name in "${package_list[@]}"; do [[ $name =~ ^[A-Za-z0-9_./-]+$ && $name != -* ]] || refuse "invalid package: $name"; done
  if [[ $tests == @* ]]; then
    [ -f "${tests#@}" ] && [ -r "${tests#@}" ] || refuse "cannot read the test list ${tests#@}"
    mapfile -t test_list < "${tests#@}"
    [ "${#test_list[@]}" -gt 0 ] || refuse "empty package or test in $step"
  else
    [[ $tests != ,* && $tests != *, && $tests != *,,* ]] || refuse "empty package or test in $step"
    IFS=, read -r -a test_list <<< "$tests"
  fi
  for name in "${test_list[@]}"; do [[ $name =~ ^Test[A-Za-z0-9_]*$ ]] || refuse "invalid test: $name"; done
  step_lines+=$(printf '%s\n' "${test_list[@]}" | jq -cRn --arg dir "$dir" --arg pkgs "$pkgs" '{dir:$dir, packages:($pkgs|split(",")), tests:[inputs]}')$'\n'
done
step_json=$(jq -cs . <<< "$step_lines")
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
job='' downloaded=false finished=false create_started=false
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  local status=$?
  trap - EXIT
  trap '' INT TERM HUP
  if [ "$create_started" = true ] && [ -z "$job" ]; then
    # create_started is set before the fork, and the create's subshell is this shell's only
    # background child, so a bare wait finds it even when a signal ends the script just after the fork.
    wait 2>/dev/null || true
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
jq -c --arg run "$run" --arg job '' --arg ref "$ref" --arg patch_sha256 "$patch_sha" --arg image "$image" --arg timeout "$timeout" --argjson env "$env_json" --argjson race "$race" --argjson nats "$nats" '{run:$run,job:$job,ref:$ref,patch_sha256:$patch_sha256,image:$image,env:$env,steps:.,timeout:$timeout,race:$race,nats:$nats}' <<< "$step_json" > "$work/config.json"
config_sha=$(sha256sum "$work/config.json" | cut -d ' ' -f1)
bundle_gen=none bundle_sha=none patch_gen=none tools_gen=none tools_sha=none config_gen=none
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
  daemon_go_tools_tar "$work/tools.tar"
  tools_sha=$(sha256sum "$work/tools.tar" | cut -d ' ' -f1)
  gcloud storage cp --if-generation-match=0 "$work/tools.tar" "$input/tools.tar"
  tools_gen=$(gcloud storage objects describe "$input/tools.tar" --format='value(generation)')
  gcloud storage cp --if-generation-match=0 "$work/config.json" "$input/config.json"
  config_gen=$(gcloud storage objects describe "$input/config.json" --format='value(generation)')
fi
# JSON strings are valid YAML scalars and keep input values out of the pod's shell program.
CALLER_ENV_JSON="$env_json"
export NAMESPACE="$namespace" OWNER="$owner" PROJECT="$project" LABEL_DOMAIN="$label_domain" RUN_LABEL="$run" SESSION="$session" SESSION_TITLE="$title" DEADLINE="$deadline" NODE_SELECTOR="$node_selector" IMAGE="$image" INPUT="$input" OUTPUT="$output" REF="$ref" BUNDLE_GENERATION="$bundle_gen" BUNDLE_SHA256="$bundle_sha" PATCH_GENERATION="$patch_gen" PATCH_SHA256="$patch_sha" TOOLS_GENERATION="$tools_gen" TOOLS_SHA256="$tools_sha" CONFIG_GENERATION="$config_gen" CONFIG_SHA256="$config_sha" CPU="$cpu" MEMORY="$memory" CALLER_ENV_JSON
python3 -c 'import json,os,re,sys; s=open(sys.argv[1]).read(); raw={"LABEL_DOMAIN","DEADLINE","NODE_SELECTOR"}; s=re.sub(r"\$\{([A-Z0-9_]+)\}", lambda m: os.environ[m[1]] if m[1] in raw else json.dumps(os.environ[m[1]], ensure_ascii=False), s); env=json.loads(os.environ["CALLER_ENV_JSON"]); entries="\n".join("            - name: "+json.dumps(k)+"\n              value: "+json.dumps(v, ensure_ascii=False) for k,v in env.items()); print(s.replace("            # Caller-provided environment\n", entries+"\n", 1),end="")' "$here/daemon-go-job.yaml" > "$work/job.yaml"
cp "$work/job.yaml" "$out/job.yaml"
cp "$work/config.json" "$out/config.json"
managed=$(kubectl --kubeconfig "$kube" -n "$namespace" create --dry-run=server -f "$work/job.yaml" -o 'jsonpath={.spec.managedBy}') || exit 3
[ "$managed" = kueue.x-k8s.io/multikueue ] || { echo "manager did not admit MultiKueue: $managed" >&2; exit 3; }
[ "$dry" = false ] || { echo "rendered $out/job.yaml"; exit 0; }
create_started=true
(trap '' INT TERM HUP; kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s create -f "$work/job.yaml" -o 'jsonpath={.metadata.name}' > "$work/job-name") &
wait "$!" || exit 3
job=$(cat "$work/job-name")
[ -n "$job" ] || exit 3
echo "Job $job: $output"
complete=false
read_failures=0
wait_end=$((SECONDS + deadline + wait_slack))
admission=''
while [ "$SECONDS" -lt "$wait_end" ]; do
  if ! state=$(kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json); then
    read_failures=$((read_failures + 1))
    if [ "$read_failures" -ge 3 ]; then echo 'cannot read Job state' >&2; exit 3; fi
    sleep 15
    continue
  fi
  read_failures=0
  if gcloud storage cp "$output/verdict.tsv" "$out/verdict.tsv" 2>/dev/null; then downloaded=true; fi
  current_admission=$(jq -r '"suspended=\(.spec.suspend // false) start=\(.status.startTime // "not-started")"' <<<"$state")
  if [ "$current_admission" != "$admission" ]; then
    echo "Job admission: $current_admission"
    admission=$current_admission
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Failed" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    jq -r '.status.conditions[]? | select(.type == "Failed" and .status == "True") | "Job failed: \(.reason // "unknown"): \(.message // "")"' <<<"$state" >&2
    if gcloud storage cp "$output/bootstrap.log" "$work/bootstrap.log" 2>/dev/null && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    exit 3
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Complete" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    if gcloud storage cp "$output/verdict.tsv" "$out/verdict.tsv" 2>/dev/null; then downloaded=true; complete=true; break; fi
    if gcloud storage cp "$output/bootstrap.log" "$work/bootstrap.log" 2>/dev/null && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    echo 'Job ended before verdict' >&2
    exit 3
  fi
  sleep 15
done
[[ $complete = true && $downloaded = true && -s "$out/verdict.tsv" ]] || { echo 'no completed verdict' >&2; exit 3; }
jq -r 'to_entries[] as $s | $s.value.tests[] | "\($s.key + 1)\t\(.)"' <<<"$step_json" > "$work/expected"
awk -F '\t' 'NF != 5 { exit 1 }' "$out/verdict.tsv" || { echo 'malformed verdict' >&2; exit 3; }
cut -f 1,2 "$out/verdict.tsv" > "$work/actual"
diff -u "$work/expected" "$work/actual" || { echo 'verdict does not match the requested tests' >&2; exit 3; }
gcloud storage cp "$output/run.json" "$out/run.json" || exit 3
for ((n=1; n<=${#steps[@]}; n++)); do
  gcloud storage cp "$output/step-$n.log" "$out/step-$n.log" || exit 3
  gcloud storage cp "$output/step-$n.stderr.log" "$out/step-$n.stderr.log" || exit 3
done
remote_archive_size=$(gcloud storage objects describe "$output/artifacts.tar" --format='value(size)') || exit 3
[[ $remote_archive_size =~ ^[0-9]+$ ]] && [ "$remote_archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB or has invalid size' >&2; exit 3; }
gcloud storage cp "$output/artifacts.tar" "$work/artifacts.tar" || exit 3
archive_size=$(stat -c %s "$work/artifacts.tar")
[[ $archive_size =~ ^[0-9]+$ ]] && [ "$archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB' >&2; exit 3; }
mkdir -p "$out/artifacts"
tar -xf "$work/artifacts.tar" -C "$out/artifacts" --strip-components=1 || exit 3
state=$(kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json) || exit 3
failed_pods=$(jq -er '(.status.failed // 0) | select(type == "number" and . >= 0 and floor == .)' <<<"$state") || exit 3
echo "Job failed pods: $failed_pods"
jq -e --argjson count "${#steps[@]}" '.step_exit_codes | type == "array" and length == $count and all(.[]; type == "number" and . >= 0 and floor == .)' "$out/run.json" >/dev/null || exit 3
jq --arg job "$job" --argjson failed "$failed_pods" '.job=$job | .job_failed_pods=$failed' "$out/run.json" > "$work/run.json"
mv "$work/run.json" "$out/run.json"
gcloud storage cp "$out/run.json" "$output/run.json" || exit 3
ran=false failed=false
if jq -e 'any(.step_exit_codes[]; . != 0)' "$out/run.json" >/dev/null; then failed=true; fi
skips=()
while IFS=$'\t' read -r number name job_verdict packages message || [ -n "$number" ]; do
  [ -n "$number" ] && [ -n "$name" ] && [ -n "$packages" ] || exit 3
  case "$job_verdict" in
    PASS) ran=true ;;
    FAIL) ran=true failed=true ;;
    SKIP) [ -n "$message" ] || exit 3; ran=true; skips+=("SKIPPED $name packages=$packages: $message") ;;
    MISSING) failed=true ;;
    *) exit 3 ;;
  esac
  printf 'RESULT %s %s packages=%s\n' "$name" "${job_verdict,,}" "$packages"
done < "$out/verdict.tsv"
[ "${#skips[@]}" -eq 0 ] || printf '%s\n' "${skips[@]}"
finished=true
if [ "$ran" = false ]; then
  echo 'VERDICT unknown: no requested test ran to a result'
  exit 3
elif [ "$failed" = true ]; then
  echo 'VERDICT fail'
  exit 1
elif [ "${#skips[@]}" -gt 0 ] && [ "$no_skips" = true ]; then
  echo "VERDICT fail: ${#skips[@]} skipped under --no-skips"
  exit 1
elif [ "${#skips[@]}" -gt 0 ]; then
  echo "VERDICT skipped: ${#skips[@]} skipped, none failed"
  exit 0
fi
echo 'VERDICT pass'
exit 0
