#!/usr/bin/env bash
set -euo pipefail
ref='' out='' patch='' image=''
timeout=60m deadline=7200 cpu=8 memory=32Gi disk=20Gi race=false nats=true dry=false
wait_slack=${LEGION_DAEMON_GO_JOB_WAIT_SLACK:-3600}
gcloud_timeout=${LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT:-120}
gcloud_transfer_timeout=1200
session=${OMP_SESSION_ID:-} title=''
steps=() envs=() builds=()
refuse() { echo "daemon-go-job: $*" >&2; exit 2; }
[ -n "${TMPDIR:-}" ] || refuse 'set TMPDIR to a writable directory for temporary files'
# shellcheck disable=SC2329 # run by retry
daemon_go_gcloud() {
  local limit=$1
  shift
  timeout -k 10 --verbose "$limit" gcloud "$@" || return
}
# shellcheck disable=SC2329 # run by retry
daemon_go_io() {
  local limit=$1
  shift
  [ -z "$io_account" ] || set -- "$@" "--impersonate-service-account=$io_account" --verbosity=error
  daemon_go_gcloud "$limit" "$@" || return
}
retry() {
  local mode=any try result call
  case "$1" in --snap | --once) mode=${1#--}; shift ;; esac
  call=$*
  case "$1" in daemon_go_gcloud | daemon_go_io) call="gcloud ${*:3}" ;; esac
  for ((try = 1; ; try++)); do
    if result=$({ "$@" 2>&1 1>&3 3>&- | tee "$work/retry.err" >&2; } 3>&1); then
      printf '%s' "$result"
      return 0
    fi
    if [ "$mode" = once ]; then return 1; fi
    if [ "$mode" = snap ] && ! grep -q 'transient scope' "$work/retry.err"; then return 1; fi
    if [ "$try" -ge 5 ]; then
      echo "daemon-go-job: giving up after $try tries: $call" >&2
      return 1
    fi
    echo "daemon-go-job: try $try of 5 failed: $call" >&2
    sleep 15
  done
}
while [ "$#" -gt 0 ]; do
  case "$1" in
    --race) race=true; shift ;;
    --no-nats) nats=false; shift ;;
    --dry-run) dry=true; shift ;;
    --ref|--step|--patch|--image|--timeout|--deadline|--cpu|--memory|--disk|--env|--build-dispatch|--session|--session-title|--out)
      [ "$#" -ge 2 ] || refuse "$1 needs a value"
      case "$1" in
        --ref) ref=$2 ;; --step) steps+=("$2") ;; --patch) patch=$2 ;; --image) image=$2 ;;
        --timeout) timeout=$2 ;; --deadline) deadline=$2 ;; --cpu) cpu=$2 ;; --memory) memory=$2 ;; --disk) disk=$2 ;;
        --env) envs+=("$2") ;; --build-dispatch) builds+=("$2") ;; --session) session=$2 ;; --session-title) title=$2 ;; --out) out=$2 ;;
      esac
      shift 2 ;;
    *) refuse "unknown flag: $1" ;;
  esac
done
here=$(cd "$(dirname "$0")" && pwd)
image=${image:-$(awk '/^# default-image: / {print $3; exit}' "$here/daemon-go-job.yaml")}
[ -n "$ref" ] && [ -n "$out" ] && [ "${#steps[@]}" -gt 0 ] || refuse '--ref, --out and at least one --step are required'
out_name=$(basename -- "$out")
case $out_name in
  . | .. | /) out=$(realpath -m -- "$out") ;;
  *) out=$(realpath -m -- "$(dirname -- "$out")") && out=${out%/}/$out_name ;;
esac || refuse "cannot resolve --out: $out"
if [ -e "$out" ] || [ -L "$out" ]; then
  [ -d "$out" ] || refuse "--out is not a directory: $out"
  existing=$(find -L "$out" -mindepth 1 -maxdepth 1 -print -quit) || refuse "cannot read --out: $out"
  [ -z "$existing" ] || refuse "--out is not empty: $out"
fi
[[ $image =~ ^[^[:space:]@]+@sha256:[0-9a-f]{64}$ ]] || refuse '--image must be a digest'
[[ $deadline =~ ^[1-9][0-9]*$ ]] || refuse '--deadline must be seconds'
[[ $wait_slack =~ ^(0|[1-9][0-9]*)$ ]] || refuse 'LEGION_DAEMON_GO_JOB_WAIT_SLACK must be nonnegative decimal seconds without leading zeroes'
[[ $gcloud_timeout =~ ^[1-9][0-9]{0,2}$ ]] && [ "$gcloud_timeout" -le 120 ] ||
  refuse 'LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT must be whole seconds from 1 to 120'
[[ $timeout = 0 || $timeout =~ ^([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|µs|μs|ms|s|m|h)(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|µs|μs|ms|s|m|h))*$ ]] || refuse '--timeout must be a Go duration'
[[ $cpu =~ ^[0-9]+([.][0-9]+)?m?$ ]] || refuse '--cpu is not a quantity'
[[ $memory =~ ^[0-9]+([.][0-9]+)?(Ki|Mi|Gi|Ti|k|M|G|T)?$ ]] || refuse '--memory is not a quantity'
[[ $disk =~ ^[1-9][0-9]{0,3}Gi$ ]] && [ "${disk%Gi}" -ge 3 ] || refuse '--disk must be whole GiB from 3Gi to 9999Gi'
scratch=$((${disk%Gi} - 2))Gi
mapfile -t template_names < <(sed -nE 's/^ *- (\{name: |name: )"?([A-Z_][A-Z0-9_]*).*/\2/p' "$here/daemon-go-job.yaml")
declare -A owned=() built=()
for owned_name in LEGION_TEST_PG_DSN LEGION_E2E_PG_DSN LEGION_E2E_CASE_RECEIPTS LEGION_GO_JOB_ARTIFACTS LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL \
  LEGION_TEST_NATS_IMAGE_HELPER LEGION_TEST_IMAGE_HELPER_ABSENT LEGION_PREPUSH_STRACE DISPATCH_TEST_DATABASE_URL \
  DISPATCH_TEST_DATABASE_URL_FROM DISPATCH_PG_STAT_DATABASE_URL BROKER_TEST_DATABASE_URL JOB_NATS_SERVER RUNFILES_DIR \
  CGO_ENABLED GOTOOLCHAIN PATH DATABASE_URL BUILD_IO_BUCKET LEGION_TEST_WAIT_LIST_CHILDREN "${template_names[@]}"; do
  owned[$owned_name]=1
done
build_json='[]'
for pair in "${builds[@]}"; do
  [[ $pair =~ ^([A-Z_][A-Z0-9_]*)=([0-9a-f]{40})$ ]] || refuse "invalid --build-dispatch: $pair; it takes NAME=<a whole 40-hex commit>"
  name=${pair%%=*} commit=${pair#*=}
  [[ -z ${owned[$name]:-} && $name != TESTNATS_SERVER_* ]] || refuse "runner-owned name: $name"
  [ -z "${built[$name]:-}" ] || refuse "--build-dispatch names $name twice"
  built[$name]=$commit
  build_json=$(jq -c --arg name "$name" --arg commit "$commit" '. + [{name:$name, commit:$commit}]' <<<"$build_json")
done
for pair in "${envs[@]}"; do
  [[ $pair =~ ^[A-Z_][A-Z0-9_]*= ]] || refuse "invalid --env: $pair"
  name=${pair%%=*}
  [[ -z ${owned[$name]:-} && $name != TESTNATS_SERVER_* ]] || refuse "runner-owned name: $name"
  [ -z "${built[$name]:-}" ] || refuse "--env $name: --build-dispatch sets $name"
done
root=$(cd "$here/../.." && pwd)
daemon_go_tools_tar() {
  tar -cf "$1" -C "$here/lib" daemon-go-events.jq daemon-go-job-checkout.sh daemon-go-job-run.sh daemon-go-job-shared.sh daemon-go-job-auth.go daemon-go-nats-image.py report-port.sh pinned-toolchain.sh \
    daemon-go-ci-only-report.jq \
    -C "$root" \
    bazel/go/go_name_lists.py bazel/go/go_build_tags.py bazel/bazel_patterns.py \
    .github/actions/setup-bazel/downloader.cfg \
    scripts/e2e/lib/daemon-go-job-fixtures.py scripts/e2e/lib/daemon_go_job_test_selection.py \
    scripts/e2e/lib/daemon-go-job-envoy.py packages/envoy/scripts/database-skips.sh
}
ref=$(git -C "$root" rev-parse --verify "$ref^{commit}" 2>/dev/null) || refuse 'ref is not a commit'
copy_checkout=true
if [ -z "$patch" ] && [ "$ref" = "$(git -C "$root" rev-parse HEAD)" ] &&
  [ -z "$(git -C "$root" status --porcelain --untracked-files=normal)" ]; then
  copy_checkout=false
fi
IFS= read -r -d '' TMPDIR < <(realpath -mz -- "$TMPDIR") ||
  refuse 'cannot resolve TMPDIR; set it to a directory the client can write'
[[ $TMPDIR != *$'\n'* ]] || refuse 'TMPDIR must not contain a newline'
daemon_go_remove() {
  chmod -R u+w -- "$1" 2>/dev/null || true
  find -P "$1" -mindepth 1 -maxdepth 1 ! -name client.lock -exec rm -rf -- {} + && rm -rf -- "$1"
}
daemon_go_sweep() {
  local dir=$1 dir_lock changed why
  [ -d "$dir" ] && [ ! -L "$dir" ] && [ -O "$dir" ] && [ -f "$dir/client.lock" ] && [ ! -L "$dir/client.lock" ] || return 0
  { exec {dir_lock}<"$dir/client.lock"; } 2>/dev/null || return 0
  if flock -n "$dir_lock" 2>/dev/null; then
    if ! changed=$(find -P "$dir" -mmin -60 -print -quit 2>/dev/null); then
      [ ! -d "$dir" ] || echo "daemon-go-job: warning: kept $dir, which a client that no longer runs left: cannot read all of it" >&2
    elif [ -n "$changed" ]; then
      :
    elif why=$(daemon_go_remove "$dir" 2>&1); then
      echo "daemon-go-job: removed $dir, which a client that no longer runs left" >&2
    else
      echo "daemon-go-job: warning: cannot remove $dir, which a client that no longer runs left: ${why%%$'\n'*}" >&2
    fi
  fi
  exec {dir_lock}<&-
}
for left in "$TMPDIR"/daemon-go-job.*; do daemon_go_sweep "$left"; done
{ mkdir -p -- "$TMPDIR" && work=$(mktemp -d -- "$TMPDIR/daemon-go-job.XXXXXXXX"); } ||
  refuse "cannot make a work directory in $TMPDIR; set TMPDIR to a directory the client can write"
trap 'daemon_go_remove "$work"' EXIT
{ { exec {work_lock}>"$work/client.lock.new"; } 2>/dev/null && flock -n "$work_lock" && mv -- "$work/client.lock.new" "$work/client.lock"; } ||
  echo "daemon-go-job: warning: cannot lock $work, so no later client removes it if this one is killed" >&2
GIT_INDEX_FILE="$work/tree.index" git -C "$root" read-tree "$ref"
if [ -n "$patch" ]; then
  [ -f "$patch" ] || refuse 'patch is not a file'
  cp -- "$patch" "$work/change.patch"
  patch="$work/change.patch"
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" apply --cached "$patch" || refuse 'patch does not apply to the ref'
fi
daemon_go_module_dir() {
  local dir=$1 file
  while :; do
    file=${dir:+$dir/}go.mod
    file=${file#./}
    if GIT_INDEX_FILE="$work/tree.index" git -C "$root" cat-file -e ":$file" 2>/dev/null; then
      printf '%s\n' "${dir:-.}"
      return 0
    fi
    case $dir in
      ''|.) return 1 ;;
      */*) dir=${dir%/*} ;;
      *) dir='' ;;
    esac
  done
}
daemon_go_workspace() {
  local tree=$1 dir=$2 file
  while :; do
    file=${dir:+$dir/}go.work
    file=${file#./}
    if [ -f "$tree/$file" ]; then
      printf '%s\n' "$tree/$file"
      return 0
    fi
    case $dir in
      ''|.) printf 'off\n'; return 0 ;;
      */*) dir=${dir%/*} ;;
      *) dir=. ;;
    esac
  done
}
# shellcheck disable=SC2016 # The backticks are Markdown's code marks, not command substitutions.
daemon_go_doc_field() {
  local field=$1 kind=$2 what=$3 doc=$4 script=$5 line name='[A-Za-z0-9_][A-Za-z0-9_.+-]*' list
  local -a fields
  mapfile -t fields < <(awk -v field="$field:" '
    /^[[:space:]]*```/ { fenced = !fenced; next }
    !fenced && index($0, field) == 1 { print substr($0, length(field) + 1) }')
  [ "${#fields[@]}" -gt 0 ] ||
    refuse "$doc, the doc of $script, has no line outside a code block that starts with '$field:' and names $what"
  [ "${#fields[@]}" -eq 1 ] || refuse "$doc, the doc of $script, has ${#fields[@]} lines that start with '$field:', not one"
  line=${fields[0]}
  list='^ `'"$name"'`(, `'"$name"'`)*[.]?$'
  [[ $line =~ $list ]] ||
    refuse "the line '$field:$line' of $doc, the doc of $script, is not a comma-separated list of backticked $kind names"
  grep -o '`[^`]*`' <<<"$line" | tr -d '`' | awk '!seen[$0]++'
}
step_json='[]'
for step in "${steps[@]}"; do
  if [[ $step == script:* ]]; then
    script=${step#script:}
    [[ $script =~ ^scripts/e2e/[A-Za-z0-9_][A-Za-z0-9_.-]*[.]sh$ ]] ||
      refuse "invalid step: $step; a script step names a scripts/e2e/<name>.sh"
    GIT_INDEX_FILE="$work/tree.index" git -C "$root" cat-file -e ":$script" 2>/dev/null || refuse "no $script in the tested tree"
    doc=scripts/e2e/docs/$(basename "$script" .sh).md
    doc_text=$(GIT_INDEX_FILE="$work/tree.index" git -C "$root" cat-file blob ":$doc" 2>/dev/null) ||
      refuse "no $doc in the tested tree, which names the tools $script needs and the cases it reports"
    tools=$(daemon_go_doc_field Tools command "the commands $script needs" "$doc" "$script" <<<"$doc_text") || exit 2
    cases=$(daemon_go_doc_field Cases case "every case $script reports" "$doc" "$script" <<<"$doc_text") || exit 2
    step_json=$(jq -c --arg script "$script" --arg tools "$tools" --arg cases "$cases" \
      '. + [{script:$script, tests:[$script], tools:($tools | split("\n")), cases:($cases | split("\n"))}]' <<<"$step_json")
    continue
  fi
  [[ $step != *$'\n'* && $step != *$'\r'* && $step == *:*:* && ${step//[^:]/} == '::' ]] || refuse "invalid step: $step"
  IFS=: read -r dir pkgs tests <<< "$step"
  [[ $dir =~ ^[A-Za-z0-9_./-]+$ && $dir != /* && /$dir/ != *'/../'* && -n $pkgs && -n $tests ]] || refuse "invalid step: $step"
  IFS=/ read -r -a components <<<"$dir"
  dir=''
  for component in "${components[@]}"; do
    case "$component" in
      ''|.) ;;
      *)
        dir="${dir:+$dir/}$component"
        if GIT_INDEX_FILE="$work/tree.index" git -C "$root" cat-file -e ":$dir" 2>/dev/null; then
          entry=$(GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files --stage -- ":(literal)$dir")
          [ "${entry%% *}" != 120000 ] ||
            refuse "the step directory ${step%%:*} passes through $dir, a symbolic link in the tested tree"
          refuse "the step directory ${step%%:*} passes through $dir, a file in the tested tree"
        fi
        ;;
    esac
  done
  dir=${dir:-.}
  daemon_go_module_dir "$dir" >/dev/null || refuse "no owning go.mod for $dir in the tested tree"
  [[ $pkgs != ,* && $pkgs != *, && $pkgs != *,,* && $tests != ,* && $tests != *, && $tests != *,,* ]] || refuse "empty package or test in $step"
  IFS=, read -r -a package_list <<< "$pkgs"
  for name in "${package_list[@]}"; do [[ $name =~ ^[A-Za-z0-9_./-]+$ && $name != -* ]] || refuse "invalid package: $name"; done
  if [ "$tests" = '*' ]; then
    [[ ${#package_list[@]} = 1 && ( $pkgs = . || ( $pkgs = ./* && /$pkgs/ != *'/../'* ) ) ]] ||
      refuse "whole-package step must name one local package: $step"
  else
    IFS=, read -r -a test_list <<< "$tests"
    for name in "${test_list[@]}"; do [[ $name =~ ^Test[A-Za-z0-9_]*$ ]] || refuse "invalid test: $name"; done
  fi
  for name in "${package_list[@]}"; do
    [[ $name != *...* ]] || refuse "invalid package in $step: $name is a pattern; name the packages"
  done
  step_json=$(printf '%s' "$tests" | jq -c -R --arg dir "$dir" --arg pkgs "$pkgs" --slurpfile list <(printf '%s' "$step_json") '
    {dir:$dir, packages:($pkgs|split(","))} as $step |
    $list[0] + [if . == "*" then $step + {whole_package:true, tests:[]} else $step + {tests:split(",")} end]')
done
[ "${#builds[@]}" -eq 0 ] || jq -e 'any(.[]; .script != null)' <<<"$step_json" >/dev/null ||
  refuse '--build-dispatch reaches only script steps, and no --step names a script'
settings_file=${LEGION_BUILD_JOB_SETTINGS:-}
[ -f "$settings_file" ] || refuse 'LEGION_BUILD_JOB_SETTINGS must name a JSON file'
settings=$(jq -cse 'select(length == 1) | .[0] | objects' "$settings_file") ||
  refuse 'settings file must contain one JSON object'
jq -e '(.bucket | type == "string" and length > 0) and (.labelDomain | type == "string" and length > 0) and (.managerKubeconfig | type == "string" and length > 0) and (.nodeSelector | type == "object" and length > 0) and (.owner | type == "string" and length > 0) and (.project | type == "string" and length > 0)' <<<"$settings" >/dev/null || refuse 'settings need bucket, labelDomain, managerKubeconfig, nodeSelector, owner and project'
jq -e '
  def bare_bucket: type == "string" and test("\\A[a-z0-9][a-z0-9._-]+[a-z0-9]\\z");
  .worker == null or ((.bucket | bare_bucket) and (.worker | type == "object"
    and (.cluster | type == "string" and test("\\A[a-z0-9](?:[-a-z0-9]*[a-z0-9])?(?:\\.[a-z0-9](?:[-a-z0-9]*[a-z0-9])?)*\\z"))
    and (.bucket | bare_bucket)
    and (.account == null or (.account | type == "string" and test("\\A[^[:space:][:cntrl:]]+\\z")))))
' <<<"$settings" >/dev/null ||
  refuse 'settings worker needs cluster and bucket: use a Kubernetes cluster name, bare bucket names in bucket and worker.bucket, and no whitespace in the optional account'
jq -e '.worker.account == null or .worker.bucket != .bucket' <<<"$settings" >/dev/null ||
  refuse 'settings worker.account is for a worker.bucket the client cannot write; leave it out when worker.bucket is bucket, which the client writes for the shared caches'
[ -n "$session" ] || refuse '--session or OMP_SESSION_ID is required'
if [ -z "$title" ] && command -v envoy >/dev/null && sessions=$(timeout 5s envoy ps --json 2>/dev/null); then
  title=$(jq -r --arg id "$session" '[.[] | select(.session_id == $id) | .title | select(type == "string" and length > 0)] | first // empty' <<<"$sessions" 2>/dev/null) || title=''
fi
title=${title:-Daemon Go test Job}
trap 'echo "daemon-go-job: could not obtain a verdict" >&2; exit 3' ERR
exec 4>&2
mkdir -p -- "$out" || refuse "cannot make --out directory: $out"
job='' finished=false create_started=false ended=false
run_jobs() {
  local found
  found=$(retry kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s get jobs -l "$label_domain/run=$run" -o json) || return 1
  jq -r --arg key "$label_domain/run" --arg run "$run" '.items[] | select(.metadata.labels[$key] == $run) | .metadata.name' <<<"$found"
}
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
  trap '' INT TERM HUP
  trap - EXIT
  exec 2>&4
  if [ "$create_started" = true ] && [ -z "$job" ]; then
    wait 2>/dev/null || true
    if [ -s "$work/job-name" ]; then
      job=$(cat "$work/job-name")
    else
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
    for ((n=1; n<=job_steps; n++)); do
      retry --snap daemon_go_io "$gcloud_timeout" storage cp "$output/step-$n.log" "$out/step-$n.log" 2>/dev/null || true
    done
    if [ "$ended" = true ]; then
      echo "daemon-go-job: kept finished Job $job" >&2
    else
      cancel_job
    fi
  fi
  daemon_go_remove "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
query_root=$root
if [ "$copy_checkout" = true ]; then
  query_root=$work/query
  mkdir "$query_root"
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index -a --prefix="$query_root/"
fi
pg_command=$("$root/.github/scripts/postgres-service-settings.sh" --command)
bazel=bazel
if ! command -v "$bazel" >/dev/null; then
  bazel=bazelisk
  command -v "$bazel" >/dev/null || refuse 'Bazel or Bazelisk is required to read the test and PostgreSQL targets'
fi
printf '%s\n' "$step_json" > "$work/requested.json"
python3 "$here/lib/daemon-go-job-bazel.py" query "$query_root" "$work/requested.json" \
  "$work/resolved.json" "$root" "$ref" "${patch:+true}" > "$work/bazel.query" ||
  refuse 'cannot resolve the requested Go packages'
(
  cd "$query_root"
  "$bazel" --batch "--output_base=$work/bazel" query --query_file="$work/bazel.query" \
    --output=streamed_jsonproto --noproto:locations --noproto:rule_inputs_and_outputs \
    --noproto:flatten_selects --proto:output_rule_attrs=env,args,service,services > "$work/rules.jsonl"
) || {
  jq -r '.[] | (.packages // {}) | to_entries[] | "Go package \(.value.spec): //\(.key):*"' "$work/resolved.json" >&2
  refuse 'cannot read evaluated Bazel test and PostgreSQL targets'
}
route=$(python3 "$here/lib/daemon-go-job-bazel.py" route "$query_root" "$work/resolved.json" "$work/rules.jsonl" "$pg_command" "$race") ||
  refuse 'cannot route the requested tests to their PostgreSQL servers'
step_json=$(jq -c .steps <<<"$route")
job_steps=$(jq length <<<"$step_json")
pg_settings=$(jq -c .postgres_settings <<<"$route")
pg_stat_settings=$(jq -c .postgres_pg_stat_settings <<<"$route")
bucket=$(jq -r .bucket <<<"$settings")
project=$(jq -r .project <<<"$settings")
label_domain=$(jq -r .labelDomain <<<"$settings")
owner=$(jq -r .owner <<<"$settings")
namespace=$(jq -r '.namespace // "builds"' <<<"$settings")
kube=$(jq -r .managerKubeconfig <<<"$settings")
node_selector=$(jq -c .nodeSelector <<<"$settings")
cluster=$(jq -r '.worker.cluster // ""' <<<"$settings")
io_bucket=$(jq -r '.worker.bucket // .bucket' <<<"$settings")
io_account=$(jq -r '.worker.account // ""' <<<"$settings")
suffix=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
run="daemon-go-$(date -u +%Y%m%dT%H%M%SZ)-${ref:0:12}-$suffix"
input="gs://$io_bucket/in/builds/$project/$run"
output="gs://$io_bucket/out/builds/$project/$run"
env_json='{}'
for pair in "${envs[@]}"; do env_json=$(jq -cn --argjson env "$env_json" --arg key "${pair%%=*}" --arg value "${pair#*=}" '$env + {($key):$value}'); done
prepush_strace=null nats_server=null jj_tool=null
daemon_go_shared() {
  local object=$1 file=$2 policy=$3 info gen sha attempt custom_time tries=1
  local -a time_flags=()
  shift 3
  [ "$policy" != refresh ] || tries=3
  for ((attempt=0; attempt<tries; attempt++)); do
    if [ "$policy" = refresh ]; then
      custom_time=$(date -u +%Y-%m-%dT%H:%M:%SZ) || return 1
      time_flags=("--custom-time=$custom_time")
    fi
    if ! info=$(retry --snap daemon_go_gcloud "$gcloud_timeout" storage objects describe "$object" --format='value(generation,custom_fields.sha256)' 2>/dev/null) || [ -z "$info" ]; then
      [ -f "$file" ] || "$@" "$file" >&2 || return 1
      sha=$(sha256sum <"$file") || return 1
      sha=${sha%% *}
      [[ $sha =~ ^[0-9a-f]{64}$ ]] || return 1
      retry --snap daemon_go_gcloud "$gcloud_transfer_timeout" storage cp --if-generation-match=0 --custom-metadata="sha256=$sha" "${time_flags[@]}" "$file" "$object" >&2 || true
      info=$(retry daemon_go_gcloud "$gcloud_timeout" storage objects describe "$object" --format='value(generation,custom_fields.sha256)') || continue
    fi
    [[ $info =~ ^[0-9]+[[:space:]]+[0-9a-f]{64}$ ]] || { echo "$object records no generation and sha256: $info" >&2; return 1; }
    gen=${info%%[[:space:]]*}
    if [ "$policy" != refresh ] || retry --snap daemon_go_gcloud "$gcloud_timeout" storage objects update "$object" "${time_flags[@]}" --if-generation-match="$gen" >&2; then
      printf '%s\n' "$info"
      return 0
    fi
    if daemon_go_recent_generation "$object" "$gen" "$custom_time"; then
      printf '%s\n' "$info"
      return 0
    fi
  done
  return 1
}

daemon_go_recent_generation() {
  local fields generation stamp stamp_seconds requested_seconds
  fields=$(retry daemon_go_gcloud "$gcloud_timeout" storage objects describe "$1" --format='value(generation,custom_time)') || return 1
  read -r generation stamp <<<"$fields"
  [ "$generation" = "$2" ] && [ -n "$stamp" ] || return 1
  stamp_seconds=$(date -u -d "$stamp" +%s) || return 1
  requested_seconds=$(date -u -d "$3" +%s) || return 1
  [ "$stamp_seconds" -ge "$requested_seconds" ]
}
# shellcheck disable=SC2329 # run by daemon_go_shared
daemon_go_fetch_jj() {
  # shellcheck disable=SC2016 # The nested shell expands $0 and $1.
  CI_TOOLS_MANIFEST="$1" bash -c '. "$0" && ci_tools_fetch jj "$1"' "$root/.github/scripts/ci-tools.sh" "$2"
}

# shellcheck disable=SC2329 # run by daemon_go_shared
daemon_go_snapshot() { { git -C "$root" rev-list --objects --no-walk "$1" && git -C "$root" rev-list --objects --filter=blob:none "$1"; } | git -C "$root" pack-objects --stdout -q > "$2"; }
# shellcheck disable=SC2329 # run by daemon_go_shared
daemon_go_modules() {
  local tree=$work/modules cache cache_dir proxy dir want work_file use_dir graph_root
  local -A staged_graphs=()
  mkdir -p "$tree" || return 1
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index --prefix="$tree/" -- "${module_files[@]}" || return 1
  cache=$(go env GOMODCACHE) || return 1
  cache_dir=$(realpath -ms -- "$cache/cache") || return 1
  proxy=$(go env GOPROXY) || return 1
  proxy="file://$cache/cache/download,$proxy"
  : > "$work/module-downloads.json" &&
    : > "$work/graph-downloads.list" || return 1
  for dir in "${module_dirs[@]}"; do
    work_file=$(daemon_go_workspace "$tree" "$dir") || return 1
    GOWORK="$work_file" GOMODCACHE="$cache" GOPROXY="$proxy" GOFLAGS='-mod=mod -modcacherw' \
      go -C "$tree/$dir" mod download -json >> "$work/module-downloads.json" || {
        jq -r '.Error // empty' "$work/module-downloads.json" >&2
        return 1
      }
  done
  for dir in "${module_dirs[@]}"; do
    work_file=$(daemon_go_workspace "$tree" "$dir") || return 1
    if [ -n "$work_file" ] && [ "$work_file" != off ]; then
      want=$(go work edit -json "$work_file") || return 1
      graph_root=$work_file
    else
      want=$(go mod edit -json "$tree/$dir/go.mod") || return 1
      graph_root="$tree/$dir/go.mod"
    fi
    if [[ -z ${staged_graphs["$graph_root"]+seen} ]]; then
      GOWORK="$work_file" GOMODCACHE="$cache" GOPROXY="$proxy" GOFLAGS='-mod=mod -modcacherw' \
        go -C "$tree/$dir" mod graph > "$work/module-graph" || return 1
      : > "$work/module-replacements.json" || return 1
      if [ "$graph_root" = "$work_file" ]; then
        jq -r '.Use[]?.DiskPath' <<<"$want" > "$work/module-uses" || return 1
        while IFS= read -r use_dir; do
          [[ $use_dir = /* ]] || use_dir=${work_file%/*}/$use_dir
          go mod edit -json "$use_dir/go.mod" >> "$work/module-replacements.json" || return 1
        done < "$work/module-uses"
      fi
      printf '%s\n' "$want" >> "$work/module-replacements.json" || return 1
      jq -cs 'reverse | map([.Replace[]? | [.Old.Path, (.Old.Version // ""), .New.Path, (.New.Version // "")]])' \
        "$work/module-replacements.json" | python3 -c '
import json, sys
from pathlib import Path

cache, graph = map(Path, sys.argv[1:])
replacements = [{(a, av): (b, bv) for a, av, b, bv in table} for table in json.load(sys.stdin)]

def effective(node):
    for table in replacements:
        target = table.get(node, table.get((node[0], "")))
        if target is not None:
            return target
    return node

def escape(value):
    return "".join("!" + char.lower() if "A" <= char <= "Z" else char for char in value)

nodes = {tuple(node.rsplit("@", 1)) for node in graph.read_text().split() if "@v" in node}
for path, version in {effective(node) for node in nodes}:
    if not version:
        continue
    name = f"download/{escape(path)}/@v/{escape(version)}.mod"
    if (cache / name).is_file():
        print(name)
' "$cache_dir" "$work/module-graph" >> "$work/graph-downloads.list" || return 1
      staged_graphs["$graph_root"]=true
    fi
    want=$(jq -r '"go" + .Go, (.Toolchain // "default" | select(. != "default")) | if test("^go[0-9]+[.][0-9]+$") then . + ".0" else . end' <<<"$want" | sort -V | tail -n 1) || return 1
    work_file=$(daemon_go_workspace "$tree" .) || return 1
    GOWORK="$work_file" GOMODCACHE="$cache" GOPROXY="$proxy" GOFLAGS=-modcacherw \
      go -C "$tree" mod download -json "golang.org/toolchain@v0.0.1-$want.linux-amd64" >> "$work/module-downloads.json" || {
        jq -r '.Error // empty' "$work/module-downloads.json" >&2
        return 1
      }
  done
  {
    jq -r --arg prefix "$cache_dir/" '
      (.Info, .GoMod, .Zip, (.Zip | select(. != null) + "hash"))
      | select(. != null)
      | if startswith($prefix + "download/") then ltrimstr($prefix)
        else error("Go returned a path outside its module download cache") end
    ' "$work/module-downloads.json" &&
    cat "$work/graph-downloads.list"
  } | LC_ALL=C sort -u > "$work/module-downloads.list" || return 1
  tar -C "$cache_dir" -cf "$1" --dereference --no-recursion --verbatim-files-from -T "$work/module-downloads.list"
}
# shellcheck disable=SC2329 # run by daemon_go_shared
daemon_go_nats_copy() {
  [ "${1##*/}" = nats-server ] || return 1
  (cd "$nats_tree" && bash -c '. "$1" && daemon_go_nats_build "$2"' _ "$here/lib/daemon-go-job-run.sh" "${1%/*}")
}
if [ "$dry" = false ]; then
  [ "$(git -C "$root" rev-parse --is-shallow-repository)" = false ] ||
    refuse "this checkout is shallow, and the Job needs its whole history: run 'git fetch --unshallow origin' first"
  python3 -c 'import yaml' 2>/dev/null ||
    refuse 'reading the jj row of .github/ci-tools.yaml needs python3 with PyYAML (python3-yaml); install it'
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" diff --quiet -- bazel/tools/prepush-strace ||
    refuse "the tree the Job tests (--ref with --patch) holds another bazel/tools/prepush-strace than this checkout, whose build the Job would use; run the client from a checkout that holds the tested tree's install-strace"
  strace_identity=$(bash "$root/bazel/tools/prepush-strace/install.sh" --identity) || refuse 'install-strace --identity failed'
  strace_inputs=$(sed -n 's/^inputs=//p' <<<"$strace_identity")
  [[ $strace_inputs =~ ^[0-9a-f]{64}$ ]] || refuse "install-strace --identity printed no inputs hash: $strace_identity"
  strace_store="gs://$bucket/out/builds/prepush-strace/$strace_inputs"
  strace_upload="dir=\$(mktemp -d)/prepush-strace && bash bazel/tools/prepush-strace/install.sh \"\$dir\" && gcloud storage cp --if-generation-match=0 \"\$dir/bin/strace\" \"\$dir/install-identity.json\" $strace_store/"
  strace_rebuild="Build it on a machine with make and a glibc no newer than the worker image's, and upload it: $strace_upload"
  strace_listing=$(retry daemon_go_gcloud "$gcloud_timeout" storage objects list "$strace_store/install-identity.json" --format=json) ||
    refuse "could not list $strace_store/install-identity.json (gcloud's error is above), so whether the bucket holds the prepush strace recorder of install-strace inputs $strace_inputs is unknown"
  jq -e 'any(.[]; .noncurrent_time == null)' <<<"$strace_listing" >/dev/null || case $? in
    1) refuse "the bucket holds no prepush strace recorder of install-strace inputs $strace_inputs. $strace_rebuild" ;;
    *) refuse "the listing of $strace_store/install-identity.json is no JSON list of objects: $strace_listing" ;;
  esac
  retry daemon_go_gcloud "$gcloud_timeout" storage cp "$strace_store/install-identity.json" "$work/prepush-strace.json" ||
    refuse "could not read $strace_store/install-identity.json, which the bucket lists (gcloud's error is above)"
  strace_sha=$(jq -er --arg inputs "$strace_inputs" 'select(.inputs_sha256 == $inputs) | .binary_sha256 | select(test("^[0-9a-f]{64}$"))' "$work/prepush-strace.json") ||
    refuse "$strace_store/install-identity.json does not record a build of install-strace inputs $strace_inputs. The objects there must be removed before a build of these inputs can be uploaded, from a machine with make and a glibc no newer than the worker image's: $strace_upload"
  strace_gen=$(retry daemon_go_gcloud "$gcloud_timeout" storage objects describe "$strace_store/strace" --format='value(generation)') && [[ $strace_gen =~ ^[0-9]+$ ]] ||
    refuse "could not read the generation of $strace_store/strace, beside an identity of install-strace inputs $strace_inputs (gcloud's error is above)"
  prepush_strace=$(jq -cn --arg object "$strace_store/strace" --arg generation "$strace_gen" --arg sha256 "$strace_sha" --arg inputs "$strace_inputs" \
    '{object:$object,generation:$generation,sha256:$sha256,inputs:$inputs}')
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index --prefix="$work/tested/" -- .github/ci-tools.yaml ||
    refuse 'the tree the Job tests holds no .github/ci-tools.yaml'
  ci_tools="$root/.github/scripts/ci-tools.sh"
  manifest="$work/tested/.github/ci-tools.yaml"
  jj_digest=$(CI_TOOLS_MANIFEST="$manifest" bash -c '. "$0" && ci_tools_digest jj' "$ci_tools") ||
    refuse 'the tested tree has no CI Jujutsu digest'
  [[ $jj_digest =~ ^[0-9a-f]{64}$ ]] || refuse 'the tested tree has no valid CI Jujutsu digest'
  jj_version=$(CI_TOOLS_MANIFEST="$manifest" bash -c '. "$0" && ci_tools_field jj version' "$ci_tools") ||
    refuse 'the tested tree has no CI Jujutsu version'
  [ -n "$jj_version" ] || refuse 'the tested tree has no CI Jujutsu version'
  jj_object="gs://$bucket/out/builds/$project/jj/$jj_digest/jj"
  jj_copy=$(daemon_go_shared "$jj_object" "$work/jj" fixed daemon_go_fetch_jj "$manifest") ||
    refuse "could not stage the tested tree's CI-pinned Jujutsu executable"
  read -r jj_gen jj_sha <<<"$jj_copy"
  [ "$jj_sha" = "$jj_digest" ] || refuse "$jj_object records sha256 $jj_sha, not $jj_digest, the jj binary the tested tree pins"
  jj_tool=$(jq -cn --arg object "$jj_object" --arg generation "$jj_gen" --arg sha256 "$jj_digest" --arg version "$jj_version" \
    '{object:$object,generation:$generation,sha256:$sha256,version:$version}')
  if [ "$nats" = true ]; then
    [ "$(uname -m)" = x86_64 ] || refuse "the build nodes are x86_64, and this $(uname -m) machine would build another nats-server"
    nats_tree=$work/nats-tree
    nats_dir=$(daemon_go_module_dir packages/envoy) ||
      refuse 'the tree the Job tests holds no owning go.mod for packages/envoy to build its nats-server from'
    nats_mod=${nats_dir%/}/go.mod
    nats_sum=${nats_dir%/}/go.sum
    nats_mod=${nats_mod#./} nats_sum=${nats_sum#./}
    GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index --prefix="$nats_tree/" -- "$nats_mod" "$nats_sum" ||
      refuse "the tree the Job tests holds no $nats_mod and $nats_sum to build its nats-server from"
    mkdir -p "$nats_tree/packages/envoy"
    mapfile -t nats_stamp < <(GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files -- packages/envoy/scripts/nats-server-stamp.sh bazel/go/nats_server_stamp.bzl)
    GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index --prefix="$nats_tree/" -- "${nats_stamp[@]}" ||
      refuse "could not write the tested tree's nats-server stamp"
    nats_recipe=$({ declare -f daemon_go_nats_copy; bash -c '. "$1" && declare -f daemon_go_nats_build' _ "$here/lib/daemon-go-job-run.sh"; }) ||
      refuse "lib/daemon-go-job-run.sh defines no daemon_go_nats_build"
    nats_go=$(GOWORK=off go -C "$nats_tree/$nats_dir" env GOVERSION) ||
      refuse "go could not name the Go release that builds nats-server from the tested tree's $nats_mod (go's error is above)"
    nats_key=$({ printf '%s\n%s\n' "$nats_recipe" "$nats_go"; cat "$nats_tree/$nats_mod" "$nats_tree/$nats_sum" "${nats_stamp[@]/#/$nats_tree/}"; } | sha256sum | cut -d ' ' -f1)
    nats_object="gs://$bucket/out/builds/$project/nats-server/$nats_key/nats-server"
    nats_copy=$(daemon_go_shared "$nats_object" "$work/nats-server" fixed daemon_go_nats_copy) ||
      refuse "no copy of nats-server at $nats_object"
    read -r nats_gen nats_sha <<<"$nats_copy"
    nats_server=$(jq -cn --arg object "$nats_object" --arg generation "$nats_gen" --arg sha256 "$nats_sha" '{object:$object,generation:$generation,sha256:$sha256}')
  fi
fi
patch_sha=none
[ -z "$patch" ] || patch_sha=$(sha256sum <"$patch" | cut -d ' ' -f1)
echo "patch sha256=$patch_sha"
jq -c --arg run "$run" --arg job '' --arg ref "$ref" --arg patch_sha256 "$patch_sha" --arg image "$image" --arg timeout "$timeout" --argjson env "$env_json" --argjson race "$race" --argjson nats "$nats" --argjson postgres "$pg_settings" --argjson pg_stat "$pg_stat_settings" --argjson prepush_strace "$prepush_strace" --argjson nats_server "$nats_server" --argjson jj "$jj_tool" --argjson build_dispatch "$build_json" '{run:$run,job:$job,ref:$ref,patch_sha256:$patch_sha256,image:$image,env:$env,steps:.,timeout:$timeout,race:$race,nats:$nats,postgres_settings:$postgres,postgres_pg_stat_settings:$pg_stat,prepush_strace:$prepush_strace,nats_server:$nats_server,jj:$jj,build_dispatch:$build_dispatch}' <<<"$step_json" > "$work/config.json"
cp "$work/config.json" "$out/config.json"
config_sha=$(sha256sum <"$work/config.json" | cut -d ' ' -f1)
main=none source_gen=none source_sha=none snapshot=none snapshot_gen=none snapshot_sha=none modules=none modules_gen=none modules_sha=none
patch_gen=none tools_gen=none tools_sha=none config_gen=none
daemon_go_pin_snapshot() {
  local copy
  copy=$(daemon_go_shared "$snapshot" "$work/snapshot.pack" refresh daemon_go_snapshot "$anchor") || {
    echo "daemon-go-job: no snapshot of $anchor at $snapshot" >&2
    return 1
  }
  read -r snapshot_gen snapshot_sha <<<"$copy"
}
daemon_go_pin_modules() {
  local copy
  copy=$(daemon_go_shared "$modules" "$work/gomodcache.tar" refresh daemon_go_modules) || {
    echo "daemon-go-job: no Go module cache at $modules" >&2
    return 1
  }
  read -r modules_gen modules_sha <<<"$copy"
}
if [ "$dry" = false ]; then
  main=$(git -C "$root" rev-parse --verify 'origin/main^{commit}') || refuse 'this checkout has no origin/main'
  base=$(git -C "$root" merge-base "$ref" "$main") || refuse 'ref shares no history with origin/main'
  window=$(( $(git -C "$root" log -1 --format=%ct "$base") / 21600 * 21600 ))
  anchor=$(git -C "$root" rev-list -1 --first-parent --before="@$window" "$base")
  anchor=${anchor:-$base}
  snapshot="gs://$bucket/out/builds/$project/legion-snapshot/$anchor.trees.pack"
  daemon_go_pin_snapshot || exit 2
  git -C "$root" rev-list --objects --no-walk "$anchor" | cut -d ' ' -f1 | LC_ALL=C sort > "$work/anchor.objects"
  { git -C "$root" rev-list --objects --filter=blob:none "$ref" "$main" --not "$anchor"
    git -C "$root" rev-list --objects --no-walk "$ref" | LC_ALL=C sort -k1,1 | LC_ALL=C join -v1 - "$work/anchor.objects"; } |
    git -C "$root" pack-objects --stdout -q > "$work/legion.pack"
  source_sha=$(sha256sum <"$work/legion.pack" | cut -d ' ' -f1)
  retry --snap daemon_go_io "$gcloud_transfer_timeout" storage cp --if-generation-match=0 "$work/legion.pack" "$input/legion.pack"
  source_gen=$(retry daemon_go_io "$gcloud_timeout" storage objects describe "$input/legion.pack" --format='value(generation)')
  mapfile -t module_files < <(GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files -- ':(glob)**/go.work' ':(glob)**/go.work.sum' ':(glob)**/go.mod' ':(glob)**/go.sum')
  jq -r '.[] | if .script then "packages/envoy" else .dir end' <<<"$step_json" > "$work/module-step-dirs"
  # Each Go step's module was checked above. A script step with no module keeps its directory in the cache key.
  while IFS= read -r dir; do
    daemon_go_module_dir "$dir" || printf '%s\n' "$dir"
  done < "$work/module-step-dirs" > "$work/module-owner-dirs"
  mapfile -t module_dirs < <(sort -u "$work/module-owner-dirs")
  modules_key=$({ GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files -s -- "${module_files[@]}"; printf 'dir %s\n' "${module_dirs[@]}"; echo 'cache with toolchain'; } | sha256sum | cut -d ' ' -f1)
  modules="gs://$bucket/out/builds/$project/gomodcache/$modules_key.tar"
  daemon_go_pin_modules || exit 2
  if [ -n "$patch" ]; then
    retry --snap daemon_go_io "$gcloud_timeout" storage cp --if-generation-match=0 "$patch" "$input/change.patch"
    patch_gen=$(retry daemon_go_io "$gcloud_timeout" storage objects describe "$input/change.patch" --format='value(generation)')
  fi
  daemon_go_tools_tar "$work/tools.tar"
  tools_sha=$(sha256sum <"$work/tools.tar" | cut -d ' ' -f1)
  retry --snap daemon_go_io "$gcloud_transfer_timeout" storage cp --if-generation-match=0 "$work/tools.tar" "$input/tools.tar"
  tools_gen=$(retry daemon_go_io "$gcloud_timeout" storage objects describe "$input/tools.tar" --format='value(generation)')
  retry --snap daemon_go_io "$gcloud_timeout" storage cp --if-generation-match=0 "$work/config.json" "$input/config.json"
  config_gen=$(retry daemon_go_io "$gcloud_timeout" storage objects describe "$input/config.json" --format='value(generation)')
fi
PG_ARGS=$(jq -c '["postgres"] + [.[] | "-c", .]' <<<"$pg_settings")
PG_STAT_ARGS=$(jq -c '["postgres"] + [.[] | "-c", .] + ["-c", "port=5433"]' <<<"$pg_stat_settings")
export NAMESPACE="$namespace" OWNER="$owner" PROJECT="$project" LABEL_DOMAIN="$label_domain" RUN_LABEL="$run" SESSION="$session" SESSION_TITLE="$title" DEADLINE="$deadline" NODE_SELECTOR="$node_selector" CLUSTER="$cluster" IMAGE="$image" INPUT="$input" OUTPUT="$output" REF="$ref" MAIN="$main" SOURCE_GENERATION="$source_gen" SOURCE_SHA256="$source_sha" SNAPSHOT="$snapshot" MODULES="$modules" PATCH_GENERATION="$patch_gen" PATCH_SHA256="$patch_sha" TOOLS_GENERATION="$tools_gen" TOOLS_SHA256="$tools_sha" CONFIG_GENERATION="$config_gen" CONFIG_SHA256="$config_sha" CPU="$cpu" MEMORY="$memory" DISK="$disk" SCRATCH="$scratch" PG_ARGS PG_STAT_ARGS
cp "$here/daemon-go-job.yaml" "$work/daemon-go-job.yaml" || exit 3
daemon_go_submit() {
  local managed
  export SNAPSHOT_GENERATION="$snapshot_gen" SNAPSHOT_SHA256="$snapshot_sha" MODULES_GENERATION="$modules_gen" MODULES_SHA256="$modules_sha"
  # shellcheck disable=SC2016 # ${LABEL_DOMAIN} is template text that the Python substitution below fills.
  python3 -c 'import json, os, re, sys
s = open(sys.argv[1]).read()
cluster = os.environ["CLUSTER"]
marker = "        # Worker cluster\n"
if cluster and s.count(marker) != 1:
    sys.exit("daemon-go-job: the Job template has no unique place for the worker cluster annotation")
annotation = "        ${LABEL_DOMAIN}/cluster: " + json.dumps(cluster) + "\n" if cluster else ""
s = s.replace(marker, annotation, 1)
raw = {"LABEL_DOMAIN", "DEADLINE", "NODE_SELECTOR", "PG_ARGS", "PG_STAT_ARGS"}
s = re.sub(r"\$\{([A-Z0-9_]+)\}", lambda m: os.environ[m[1]] if m[1] in raw else json.dumps(os.environ[m[1]], ensure_ascii=False), s)
print(s, end="")
' "$work/daemon-go-job.yaml" > "$work/job.yaml" || exit 3
  cp "$work/job.yaml" "$out/job.yaml" || exit 3
  managed=$(retry kubectl --kubeconfig "$kube" -n "$namespace" create --dry-run=server -f "$work/job.yaml" -o 'jsonpath={.spec.managedBy}') || exit 3
  [ "$managed" = kueue.x-k8s.io/multikueue ] || { echo "manager did not admit MultiKueue: $managed" >&2; exit 3; }
  [ "$dry" = false ] || { echo "rendered $out/job.yaml"; exit 0; }
  : > "$work/job-name" || exit 3
  if [ "$replayed" = true ] && [ "$SECONDS" -ge "$wait_end" ]; then
    echo 'wait limit reached during replacement Job admission' >&2
    exit 3
  fi
  create_started=true
  (trap '' INT TERM HUP; retry --once kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s create -f "$work/job.yaml" -o 'jsonpath={.metadata.name}' > "$work/job-name") &
  if wait "$!"; then
    job=$(cat "$work/job-name") || exit 3
  else
    adopt_job || exit 3
  fi
  [ -n "$job" ] || exit 3
  echo "Job $job: $output"
}
daemon_go_cache_miss_pod() {
  jq -er --arg namespace "$namespace" --arg job "$job" '
    select((.status.failed // 0) == 1) |
    [.status.conditions[]? |
      select(.type == "Failed" and .status == "True" and .reason == "PodFailurePolicy") |
      (.message // "") |
      capture("^Container test for pod (?<namespace>[^ /]+)/(?<pod>[a-z0-9][a-z0-9.-]*) failed with exit code 75 matching FailJob rule at index [0-9]+$") |
      select(.namespace == $namespace and (.pod | startswith($job + "-"))) | .pod] |
    select(length == 1) | .[0]
  ' <<<"$state"
}
replayed=false
daemon_go_submit
complete=false
wait_end=$((SECONDS + deadline + wait_slack))
admission='' past_cutoff=false
while :; do
  [ "$SECONDS" -lt "$wait_end" ] || past_cutoff=true
  latest=$(retry kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json) || { echo 'cannot read Job state' >&2; exit 3; }
  state=$latest
  current_admission=$(jq -r '"suspended=\(.spec.suspend // false) start=\(.status.startTime // "not-started")"' <<<"$state")
  if [ "$current_admission" != "$admission" ]; then
    echo "Job admission: $current_admission"
    admission=$current_admission
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Failed" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    ended=true
    jq -r '.status.conditions[]? | select(.type == "Failed" and .status == "True") | "Job failed: \(.reason // "unknown"): \(.message // "")"' <<<"$state" >&2
    if retry --snap daemon_go_io "$gcloud_timeout" storage cp "$output/bootstrap.log" "$work/bootstrap.log" && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    if [ "$replayed" = false ] &&
      failed_pod=$(daemon_go_cache_miss_pod) &&
      retry --snap daemon_go_io "$gcloud_timeout" storage cp "$output/shared-cache-miss-$failed_pod" "$work/shared-cache-miss" &&
      printf '%s %s\n' "$job" "$failed_pod" | cmp -s - "$work/shared-cache-miss"; then
      echo "Shared cache changed before Job $job could read it; resolving the inputs again." >&2
      retry --snap kubectl --kubeconfig "$kube" -n "$namespace" delete job "$job" --ignore-not-found --wait=true --timeout=30s || exit 3
      job='' create_started=false ended=false state=''
      daemon_go_pin_snapshot || exit 3
      daemon_go_pin_modules || exit 3
      [ "$SECONDS" -lt "$wait_end" ] || { echo 'wait limit reached while resolving the shared cache' >&2; exit 3; }
      replayed=true admission=''
      daemon_go_submit
      continue
    fi
    exit 3
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Complete" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    ended=true
    if retry daemon_go_io "$gcloud_timeout" storage cp "$output/verdict.tsv" "$work/verdict.tsv"; then complete=true; break; fi
    if retry --snap daemon_go_io "$gcloud_timeout" storage cp "$output/bootstrap.log" "$work/bootstrap.log" && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    echo 'cannot read verdict.tsv of the completed Job' >&2
    exit 3
  fi
  [ "$past_cutoff" = false ] || break
  sleep 15
done
[[ $complete = true && -s "$work/verdict.tsv" ]] || { echo 'no completed verdict' >&2; exit 3; }
retry daemon_go_io "$gcloud_timeout" storage cp "$output/run.json" "$out/run.json" || exit 3
jq -e --slurpfile config "$work/config.json" '
  (.build_dispatch // []) as $built |
  all($built[]; .sha256 | type == "string" and test("^[0-9a-f]{64}$")) and
    ($built | map({name, commit})) == $config[0].build_dispatch' "$out/run.json" >/dev/null ||
  { echo "run.json records the builds $(jq -c '.build_dispatch' "$out/run.json"), not each --build-dispatch build of config.json with its SHA-256" >&2; exit 3; }
if jq -e 'any(.[]; .whole_package)' <<<"$step_json" >/dev/null; then
  step_json=$(jq -ce --slurpfile requested <(printf '%s' "$step_json") '
    .steps as $steps |
    if ([$steps[] | if .whole_package then .tests = [] else . end] != $requested[0])
      then error("Job changed a requested step")
    elif any($steps[] | select(.whole_package); .tests |
        (type != "array" or length == 0 or length != (unique | length) or
          any(.[]; type != "string" or (test("^(Test|Fuzz|Example)[\\p{L}\\p{Nd}_]*$") | not))))
      then error("whole-package step has no valid Go test inventory")
    else $steps end' "$out/run.json") || exit 3
fi
jq -r 'to_entries[] as $s | $s.value.tests[] | "\($s.key + 1)\t\(.)"' <<<"$step_json" > "$work/expected"
awk -F '\t' 'NF != 4 { exit 1 }' "$work/verdict.tsv" || { echo 'malformed verdict' >&2; exit 3; }
cut -f 1,2 "$work/verdict.tsv" > "$work/actual"
diff -u "$work/expected" "$work/actual" || { echo 'verdict does not match the requested tests' >&2; exit 3; }
for ((n=1; n<=job_steps; n++)); do
  retry daemon_go_io "$gcloud_timeout" storage cp "$output/step-$n.log" "$out/step-$n.log" || exit 3
  retry daemon_go_io "$gcloud_timeout" storage cp "$output/step-$n.stderr.log" "$out/step-$n.stderr.log" || exit 3
done
remote_archive_size=$(retry daemon_go_io "$gcloud_timeout" storage objects describe "$output/artifacts.tar" --format='value(size)') || exit 3
[[ $remote_archive_size =~ ^[0-9]+$ ]] && [ "$remote_archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB or has invalid size' >&2; exit 3; }
retry daemon_go_io "$gcloud_transfer_timeout" storage cp "$output/artifacts.tar" "$work/artifacts.tar" || exit 3
archive_size=$(stat -c %s "$work/artifacts.tar")
[[ $archive_size =~ ^[0-9]+$ ]] && [ "$archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB' >&2; exit 3; }
mkdir -p "$out/artifacts"
tar -xf "$work/artifacts.tar" -C "$out/artifacts" --strip-components=1 || exit 3
rm -f -- "$work/artifacts.tar"
state=$(retry kubectl --kubeconfig "$kube" -n "$namespace" get job "$job" -o json) || exit 3
failed_pods=$(jq -er '(.status.failed // 0) | select(type == "number" and . >= 0 and floor == .)' <<<"$state") || exit 3
echo "Job failed pods: $failed_pods"
jq -e --argjson count "$job_steps" '.step_exit_codes | type == "array" and length == $count and all(.[]; type == "number" and . >= 0 and floor == .)' "$out/run.json" >/dev/null || exit 3
jq --arg job "$job" --argjson failed "$failed_pods" '.job=$job | .job_failed_pods=$failed' "$out/run.json" > "$work/run.json"
mv "$work/run.json" "$out/run.json"
retry daemon_go_io "$gcloud_timeout" storage cp "$out/run.json" "$output/run.json" || exit 3
result=0 skipped=()
declare -A subtest_skips=()
while IFS=$'\t' read -r number name count; do
  subtest_skips["$number:$name"]=$count
done < <(jq -r '.skipped_subtests[]? | [.step, .test, .count] | @tsv' "$out/run.json")
if jq -e 'any(.step_exit_codes[]; . != 0)' "$out/run.json" >/dev/null; then result=1; fi
declare -A checked_envoy_steps=() envoy_skips=()
check_steps=$(jq -c --slurpfile steps <(printf '%s' "$step_json") '
  . as $run |
  $steps[0] | to_entries[] |
  select(.value.product == "envoy") |
  {index: .key, whole: (.value.whole_package // false), check: $run.database_skip_checks[.key]}
' "$out/run.json") || exit 3
if [ -n "$check_steps" ]; then
  checker=packages/envoy/scripts/database-skips.sh
  tested_checker=$(GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files -- "$checker") || exit 3
  if [ -z "$tested_checker" ]; then
    printf 'The tested tree has no %s; the Envoy database skip rule is not applied.\n' "$checker"
    check_steps=''
  fi
fi
while IFS= read -r step; do
  [ -n "$step" ] || continue
  number=$(jq -er '.index + 1' <<<"$step") || exit 3
  whole=$(jq -r '.whole' <<<"$step") || exit 3
  check=$(jq -c '.check' <<<"$step") || exit 3
  checked_envoy_steps["$number"]=1
  projected=$(jq -cen -L "$here/lib" --slurpfile report <(printf '%s' "$check") --argjson whole "$whole" \
    -f "$here/lib/daemon-go-skip-report.jq" "$out/step-$number.log") || exit 3
  if jq -e '.status != 0' <<<"$projected" >/dev/null; then
    echo "step $number: Envoy database skip check failed" >&2
    cat "$out/step-$number.stderr.log" >&2
    result=1
  fi
  skip_details=$(jq -r '.tests[] | [.disposition, .blocking, .test, .message] | @tsv' <<<"$projected") || exit 3
  while IFS=$'\t' read -r disposition blocking test_name message; do
    [ -n "$disposition" ] || continue
    printf '%s\n' "$message"
    if [[ $disposition != opt-in ]]; then
      envoy_skips["$number:$test_name"]=1
    fi
    if [[ $blocking = true && " ${skipped[*]} " != *" $test_name "* ]]; then
      skipped+=("$test_name")
    fi
  done <<<"$skip_details"
done <<<"$check_steps"
jq -r '.fixture_notice // empty' "$out/run.json"
jq -r '(.build_dispatch // [])[] | "BUILD-DISPATCH \(.name) commit \(.commit) sha256 \(.sha256)"' "$out/run.json"
jq -r --argjson with_step false -f "$here/lib/daemon-go-ci-only-report.jq" "$out/run.json" || exit 3
ci_only_details=$(jq -r '(.ci_only // [])[] | [.step, .test, .package] | @tsv' "$out/run.json") || exit 3
declare -A ci_only_packages=()
not_run_count=0
while IFS=$'\t' read -r number name package; do
  [ -n "$number" ] || continue
  ci_only_packages["$number:$name:$package"]=1
  ((not_run_count+=1))
done <<<"$ci_only_details"
while IFS=$'\t' read -r number name job_verdict packages || [ -n "$number" ]; do
  [ -n "$number" ] && [ -n "$name" ] && [ -n "$packages" ] || exit 3
  case "$job_verdict" in PASS|FAIL|SKIP|MISSING|NOT_RUN) ;; *) exit 3 ;; esac
  subtest_key=$number:$name
  script=$(jq -r --argjson n "$number" '.[$n - 1].script // empty' <<<"$step_json")
  if [ -n "$script" ]; then
    if [ "$job_verdict" = PASS ]; then
      printf 'PASS script:%s\n' "$script"
    else
      printf 'FAIL script:%s exit %s, its output in %s\n' "$script" \
        "$(jq -r --argjson n "$number" '.step_exit_codes[$n - 1]' "$out/run.json")" "$out/step-$number.log"
      result=1
    fi
    [ -f "$out/artifacts/step-$number/evidence.tgz" ] ||
      printf 'NO-EVIDENCE script:%s: no %s; see %s and %s\n' \
        "$script" "$out/artifacts/step-$number/evidence.tgz" "$out/step-$number.log" "$out/step-$number.stderr.log"
    continue
  fi
  printf 'RESULT %s %s packages=%s skipped_subtests=%s\n' "$name" "${job_verdict,,}" "$packages" "${subtest_skips[$subtest_key]:-0}"
  case "$job_verdict" in
    PASS) ;;
    NOT_RUN)
      IFS=, read -r -a result_packages <<<"$packages"
      for package in "${result_packages[@]}"; do
        if [[ ! ${ci_only_packages["$subtest_key:$package"]:-} ]]; then
          printf 'Not run here: %s in %s requires an image helper.\n' "$name" "$package"
          ((not_run_count+=1))
        fi
      done ;;
    SKIP)
      if [[ ${checked_envoy_steps[$number]:-} ]]; then
        [[ ${envoy_skips[$subtest_key]:-} ]] || { echo "step $number: no Envoy skip detail for $name" >&2; exit 3; }
      elif [[ " ${skipped[*]} " != *" $name "* ]]; then
        skipped+=("$name")
      fi ;;
    *) result=1 ;;
  esac
done < "$work/verdict.tsv"
if [ "$result" = 0 ] && { [ "${#skipped[@]}" -gt 0 ] || [ "$not_run_count" -gt 0 ]; }; then result=4; fi
cache_report=$(jq -er '
  .go_module_cache_misses as $misses |
  if $misses == null and .go_module_cache_miss_count == null then "Go module cache misses: not reported"
  elif ($misses | type) == "array" and all($misses[]; type == "string") and .go_module_cache_miss_count == ($misses | length)
  then "Go module cache misses: \($misses | length)", ($misses[] | "  \(.)")
  else empty end
' "$out/run.json" 2>/dev/null) || {
  echo 'warning: could not format Go module cache misses' >&2
  cache_report='Go module cache misses: not reported'
}
printf '%s\n' "$cache_report"
mv "$work/verdict.tsv" "$out/verdict.tsv"
case "$result" in
  0) echo 'VERDICT pass' ;;
  4)
    printf 'VERDICT skip tests=%s' "$(IFS=,; echo "${skipped[*]}")"
    if [ "$not_run_count" -gt 0 ]; then printf ' not_run=%s' "$not_run_count"; fi
    printf '\n' ;;
  *) echo 'VERDICT fail' ;;
esac
finished=true
exit "$result"
