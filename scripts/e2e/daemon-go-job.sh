#!/usr/bin/env bash
# Run named Go tests in a build Job with its own PostgreSQL and NATS.
# Needs git, jq, python3, kubectl, gcloud, a manager kubeconfig and the build bucket in LEGION_BUILD_JOB_SETTINGS.
set -euo pipefail
ref='' out='' patch='' image=''
timeout=60m deadline=7200 cpu=8 memory=32Gi race=false nats=true dry=false
wait_slack=${LEGION_DAEMON_GO_JOB_WAIT_SLACK:-3600}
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
# The client's own stderr. A signal that lands inside a call made with 2>/dev/null runs its trap,
# and so cleanup, under that redirection; cleanup writes here instead, so what it says is seen.
exec 4>&2
mkdir -p "${TMPDIR:-$HOME/.cache}" "$out"
work=$(mktemp -d "${TMPDIR:-$HOME/.cache}/daemon-go-job.XXXXXXXX")
job='' downloaded=false finished=false create_started=false ended=false
# A client-side call can fail for a moment on a loaded host. Where gcloud is a snap, snapd can stop
# a call before gcloud runs when it cannot set up the call's systemd scope, with an error that holds
# "transient scope" ("transient scope not created in 10s", "transient scope could not be started",
# "cannot create transient scope"); kubectl runs gcloud as its credential plugin. retry makes a
# call at most 5 times, 15 s apart. It shows each try's stderr as it is written, prints only the
# stdout of the try that succeeded, and prints "giving up after 5 tries" and the call when the
# fifth try fails. Without a mode it tries again after any failure: for the server dry run, which
# stores nothing; for the generation read of each uploaded input, the list of the run's Jobs, and
# each read of the created Job or of its results, whose target exists; and for the write-back of
# run.json, which overwrites. With --snap it tries again only after snapd's
# failure, and stops at any other failure with that failure's own error: for each input upload,
# whose repeat after a success would fail its --if-generation-match=0 precondition; for the delete,
# which cancel_job follows with a new read; and for each copy of an object that may not exist yet.
# With --once it makes the call once: the create, which is never made again.
# retry [--snap|--once] gcloud|kubectl ARGS...: the program is named in the code, not run from "$@",
# so the scan of what e2e scripts run (lib/source-scan.ts) knows it is no `source`.
retry() {
  local mode=any program try result
  case "$1" in --snap | --once) mode=${1#--}; shift ;; esac
  program=$1
  shift
  for ((try = 1; ; try++)); do
    # With pipefail the pipeline fails when the call fails or when tee does.
    if result=$({
      if [ "$program" = gcloud ]; then gcloud "$@"; else kubectl "$@"; fi 2>&1 1>&3 3>&- | tee "$work/retry.err" >&2
    } 3>&1); then
      printf '%s' "$result"
      return 0
    fi
    if [ "$mode" = once ]; then return 1; fi
    if [ "$mode" = snap ] && ! grep -q 'transient scope' "$work/retry.err"; then return 1; fi
    if [ "$try" -ge 5 ]; then
      echo "daemon-go-job: giving up after $try tries: $program $*" >&2
      return 1
    fi
    echo "daemon-go-job: try $try of 5 failed: $program $*" >&2
    sleep 15
  done
}
# The names of the Jobs that carry this run's label, which no other run's Job carries, one a line.
# Fails when the Jobs cannot be listed.
run_jobs() {
  local found
  found=$(retry kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s get jobs -l "$label_domain/run=$run" -o json) || return 1
  jq -r --arg key "$label_domain/run" --arg run "$run" '.items[] | select(.metadata.labels[$key] == $run) | .metadata.name' <<<"$found"
}
# The client makes the create once and never again, so it never makes a second Job. A build Job's
# name is the API server's (generateName; the build-jobs admission policy refuses metadata.name),
# and a create whose answer is lost may still have made the Job, so after a failed create the client
# lists the Jobs of this run and uses the one Job there is. With none or more than one, or when they
# cannot be listed, it fails, and cleanup looks again: it deletes or keeps the one Job it then finds,
# and otherwise prints the command that deletes the run's Jobs.
adopt_job() {
  local jobs
  if ! jobs=$(run_jobs); then
    echo "daemon-go-job: the create failed, and the Jobs of run $run cannot be listed" >&2
    return 1
  fi
  case "$jobs" in
    '')
      echo "daemon-go-job: the create failed, and no Job of run $run was found; $out/job.yaml stays, so a new run needs a new --out" >&2
      return 1 ;;
    *$'\n'*)
      echo "daemon-go-job: the create failed, and run $run has more than one Job: ${jobs//$'\n'/ }" >&2
      return 1 ;;
  esac
  echo "daemon-go-job: the answer of the create was lost; the create made Job $jobs, which this run uses" >&2
  job=$jobs
}
# A finished Job holds the run's result, and ttlSecondsAfterFinished removes it, so cleanup deletes
# a Job only while it is unfinished. Finished includes the interim conditions SuccessCriteriaMet and
# FailureTarget, which Kubernetes sets before Complete or Failed while the pods terminate. The delete
# names the uid and resourceVersion of the read that showed the Job unfinished, so the API server
# refuses it (409 Conflict) once the Job has changed since, finishing included; the client then
# reads the Job again, at most 3 times in all. When the Job cannot be read, the wait's last read of
# it stands in, for one delete.
# shellcheck disable=SC2329 # invoked by cleanup
cancel_job() {
  local try current last=false why='no read of it succeeded'
  for ((try = 1; try <= 3; try++)); do
    if ! current=$(retry kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s get job "$job" --ignore-not-found -o json); then
      current=${state:-} last=true
    elif [ -z "$current" ]; then
      return 0
    fi
    if jq -e '[.status.conditions[]? | select((.type == "Complete" or .type == "Failed" or .type == "SuccessCriteriaMet" or .type == "FailureTarget") and .status == "True")] | length > 0' <<<"$current" >/dev/null 2>&1; then
      echo "daemon-go-job: kept finished Job $job" >&2
      return 0
    fi
    jq -e 'select((.metadata.uid | type) == "string" and (.metadata.resourceVersion | type) == "string") | {apiVersion: "v1", kind: "DeleteOptions", propagationPolicy: "Background", preconditions: {uid: .metadata.uid, resourceVersion: .metadata.resourceVersion}}' <<<"$current" > "$work/delete.json" 2>/dev/null || break
    if retry --snap kubectl --kubeconfig "$kube" --request-timeout=30s delete --raw "/apis/batch/v1/namespaces/$namespace/jobs/$job" -f "$work/delete.json" >/dev/null; then
      echo "daemon-go-job: deleted unfinished Job $job" >&2
      return 0
    fi
    why='each delete of it, while a read showed it unfinished, was refused or failed'
    [ "$last" = false ] || break
  done
  echo "daemon-go-job: Job $job stays: $why; if it still runs, delete it: kubectl --kubeconfig $kube -n $namespace delete job $job" >&2
}
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  local status=$? jobs by_label
  # Signals are ignored before the EXIT trap is cleared, so a second signal that lands here runs
  # cleanup again from the start instead of ending it.
  trap '' INT TERM HUP
  trap - EXIT
  exec 2>&4
  if [ "$create_started" = true ] && [ -z "$job" ]; then
    # create_started is set before the fork, and the create's subshell is this shell's only
    # background child, so a bare wait finds it even when a signal ends the script just after the fork.
    wait 2>/dev/null || true
    if [ -s "$work/job-name" ]; then
      job=$(cat "$work/job-name")
    else
      # A create whose answer was lost may have made a Job, which carries the run label; one that
      # lands after this lookup runs on, so each way that ends with no Job prints the delete.
      by_label="kubectl --kubeconfig $kube -n $namespace delete job -l $label_domain/run=$run"
      if ! jobs=$(run_jobs); then
        echo "daemon-go-job: cannot list the Jobs of run $run; if one runs, delete it: $by_label" >&2
      elif [ -z "$jobs" ]; then
        echo "daemon-go-job: no Job of run $run was found; if a lost create makes one later, delete it: $by_label" >&2
      elif [ "$jobs" != "${jobs%%$'\n'*}" ]; then
        echo "daemon-go-job: run $run has more than one Job (${jobs//$'\n'/ }), so cleanup touched none; delete each that still runs: kubectl --kubeconfig $kube -n $namespace delete job <name>" >&2
      else
        job=$jobs
      fi
    fi
  fi
  if [ -n "$job" ] && [ "$finished" != true ]; then
    for ((n=1; n<=${#steps[@]}; n++)); do
      retry --snap gcloud storage cp "$output/step-$n.log" "$out/step-$n.log" 2>/dev/null || true
    done
    if [ "$ended" = true ]; then
      echo "daemon-go-job: kept finished Job $job" >&2
    else
      cancel_job
    fi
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
    retry --snap gcloud storage cp --if-generation-match=0 "$work/legion.bundle" "$input/legion.bundle"
    bundle_gen=$(retry gcloud storage objects describe "$input/legion.bundle" --format='value(generation)')
  fi
  if [ -n "$patch" ]; then
    retry --snap gcloud storage cp --if-generation-match=0 "$patch" "$input/change.patch"
    patch_gen=$(retry gcloud storage objects describe "$input/change.patch" --format='value(generation)')
  fi
  tar -C "$here/lib" -cf "$work/tools.tar" daemon-go-job-run.sh report-port.sh
  tools_sha=$(sha256sum "$work/tools.tar" | cut -d ' ' -f1)
  retry --snap gcloud storage cp --if-generation-match=0 "$work/tools.tar" "$input/tools.tar"
  tools_gen=$(retry gcloud storage objects describe "$input/tools.tar" --format='value(generation)')
fi
config=$(jq -cn --arg run "$run" --arg job '' --arg ref "$ref" --arg patch_sha256 "$patch_sha" --arg image "$image" --arg timeout "$timeout" --argjson env "$env_json" --argjson steps "$step_json" --argjson race "$race" --argjson nats "$nats" '{run:$run,job:$job,ref:$ref,patch_sha256:$patch_sha256,image:$image,env:$env,steps:$steps,timeout:$timeout,race:$race,nats:$nats}' | base64 -w0)
# JSON strings are valid YAML scalars and keep input values out of the pod's shell program.
CALLER_ENV_JSON="$env_json"
export NAMESPACE="$namespace" OWNER="$owner" PROJECT="$project" LABEL_DOMAIN="$label_domain" RUN_LABEL="$run" SESSION="$session" SESSION_TITLE="$title" DEADLINE="$deadline" NODE_SELECTOR="$node_selector" IMAGE="$image" INPUT="$input" OUTPUT="$output" REF="$ref" BUNDLE_GENERATION="$bundle_gen" BUNDLE_SHA256="$bundle_sha" PATCH_GENERATION="$patch_gen" PATCH_SHA256="$patch_sha" TOOLS_GENERATION="$tools_gen" TOOLS_SHA256="$tools_sha" CONFIG="$config" CPU="$cpu" MEMORY="$memory" CALLER_ENV_JSON
python3 -c 'import json,os,re,sys; s=open(sys.argv[1]).read(); raw={"LABEL_DOMAIN","DEADLINE","NODE_SELECTOR"}; s=re.sub(r"\$\{([A-Z0-9_]+)\}", lambda m: os.environ[m[1]] if m[1] in raw else json.dumps(os.environ[m[1]], ensure_ascii=False), s); env=json.loads(os.environ["CALLER_ENV_JSON"]); entries="\n".join("            - name: "+json.dumps(k)+"\n              value: "+json.dumps(v, ensure_ascii=False) for k,v in env.items()); print(s.replace("            # Caller-provided environment\n", entries+"\n", 1),end="")' "$here/daemon-go-job.yaml" > "$work/job.yaml"
cp "$work/job.yaml" "$out/job.yaml"
managed=$(retry kubectl --kubeconfig "$kube" -n "$namespace" create --dry-run=server -f "$work/job.yaml" -o 'jsonpath={.spec.managedBy}') || exit 3
[ "$managed" = kueue.x-k8s.io/multikueue ] || { echo "manager did not admit MultiKueue: $managed" >&2; exit 3; }
[ "$dry" = false ] || { echo "rendered $out/job.yaml"; exit 0; }
create_started=true
# The create's subshell ignores INT, TERM and HUP, but kubectl keeps only the ignore of HUP: a TERM
# or an INT can still end it after the server made the Job. Cleanup waits for the subshell and finds
# such a Job by its run label. The list after a failed create runs in this shell, outside the ignore:
# a signal ends the client once the list returns, and cleanup then looks again.
(trap '' INT TERM HUP; retry --once kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s create -f "$work/job.yaml" -o 'jsonpath={.metadata.name}' > "$work/job-name") &
if wait "$!"; then
  job=$(cat "$work/job-name")
else
  adopt_job || exit 3
fi
[ -n "$job" ] || exit 3
echo "Job $job: $output"
complete=false
wait_end=$((SECONDS + deadline + wait_slack))
admission='' past_cutoff=false
while :; do
  # The wait stops only after a read that started at or after the cutoff, so it sees a Job that
  # completed before the cutoff.
  [ "$SECONDS" -lt "$wait_end" ] || past_cutoff=true
  # state keeps the last read that succeeded, which cleanup falls back on.
  latest=$(retry kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json) || { echo 'cannot read Job state' >&2; exit 3; }
  state=$latest
  # The pod uploads verdict.tsv last, so a copy made after a read that shows the Job complete is final.
  polled=false
  if retry --snap gcloud storage cp "$output/verdict.tsv" "$out/verdict.tsv" 2>/dev/null; then downloaded=true; polled=true; fi
  current_admission=$(jq -r '"suspended=\(.spec.suspend // false) start=\(.status.startTime // "not-started")"' <<<"$state")
  if [ "$current_admission" != "$admission" ]; then
    echo "Job admission: $current_admission"
    admission=$current_admission
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Failed" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    ended=true
    jq -r '.status.conditions[]? | select(.type == "Failed" and .status == "True") | "Job failed: \(.reason // "unknown"): \(.message // "")"' <<<"$state" >&2
    if retry --snap gcloud storage cp "$output/bootstrap.log" "$work/bootstrap.log" && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    exit 3
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Complete" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    ended=true
    if [ "$polled" = true ] || retry gcloud storage cp "$output/verdict.tsv" "$out/verdict.tsv"; then downloaded=true; complete=true; break; fi
    if retry --snap gcloud storage cp "$output/bootstrap.log" "$work/bootstrap.log" && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    echo 'cannot read verdict.tsv of the completed Job' >&2
    exit 3
  fi
  [ "$past_cutoff" = false ] || break
  sleep 15
done
[[ $complete = true && $downloaded = true && -s "$out/verdict.tsv" ]] || { echo 'no completed verdict' >&2; exit 3; }
jq -r 'to_entries[] as $s | $s.value.tests[] | "\($s.key + 1)\t\(.)"' <<<"$step_json" > "$work/expected"
awk -F '\t' 'NF != 4 { exit 1 }' "$out/verdict.tsv" || { echo 'malformed verdict' >&2; exit 3; }
cut -f 1,2 "$out/verdict.tsv" > "$work/actual"
diff -u "$work/expected" "$work/actual" || { echo 'verdict does not match the requested tests' >&2; exit 3; }
retry gcloud storage cp "$output/run.json" "$out/run.json" || exit 3
for ((n=1; n<=${#steps[@]}; n++)); do
  retry gcloud storage cp "$output/step-$n.log" "$out/step-$n.log" || exit 3
  retry gcloud storage cp "$output/step-$n.stderr.log" "$out/step-$n.stderr.log" || exit 3
done
remote_archive_size=$(retry gcloud storage objects describe "$output/artifacts.tar" --format='value(size)') || exit 3
[[ $remote_archive_size =~ ^[0-9]+$ ]] && [ "$remote_archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB or has invalid size' >&2; exit 3; }
retry gcloud storage cp "$output/artifacts.tar" "$work/artifacts.tar" || exit 3
archive_size=$(stat -c %s "$work/artifacts.tar")
[[ $archive_size =~ ^[0-9]+$ ]] && [ "$archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB' >&2; exit 3; }
mkdir -p "$out/artifacts"
tar -xf "$work/artifacts.tar" -C "$out/artifacts" --strip-components=1 || exit 3
state=$(retry kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json) || exit 3
failed_pods=$(jq -er '(.status.failed // 0) | select(type == "number" and . >= 0 and floor == .)' <<<"$state") || exit 3
echo "Job failed pods: $failed_pods"
jq -e --argjson count "${#steps[@]}" '.step_exit_codes | type == "array" and length == $count and all(.[]; type == "number" and . >= 0 and floor == .)' "$out/run.json" >/dev/null || exit 3
jq --arg job "$job" --argjson failed "$failed_pods" '.job=$job | .job_failed_pods=$failed' "$out/run.json" > "$work/run.json"
mv "$work/run.json" "$out/run.json"
retry gcloud storage cp "$out/run.json" "$output/run.json" || exit 3
result=0
if jq -e 'any(.step_exit_codes[]; . != 0)' "$out/run.json" >/dev/null; then result=1; fi
while IFS=$'\t' read -r number name job_verdict packages || [ -n "$number" ]; do
  [ -n "$number" ] && [ -n "$name" ] && [ -n "$packages" ] || exit 3
  case "$job_verdict" in PASS|FAIL|SKIP|MISSING) ;; *) exit 3 ;; esac
  printf 'RESULT %s %s packages=%s\n' "$name" "${job_verdict,,}" "$packages"
  [ "$job_verdict" = PASS ] || result=1
done < "$out/verdict.tsv"
if [ "$result" = 0 ]; then echo 'VERDICT pass'; else echo 'VERDICT fail'; fi
finished=true
exit "$result"
