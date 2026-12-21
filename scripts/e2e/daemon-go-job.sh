#!/usr/bin/env bash
# Run named Go tests in a build Job with CI's PostgreSQL servers beside them, and NATS.
# Needs git, jq, python3, gcc, kubectl, gcloud, a manager kubeconfig and the build bucket in LEGION_BUILD_JOB_SETTINGS.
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
    LEGION_TEST_PG_DSN|LEGION_E2E_PG_DSN|LEGION_GO_JOB_ARTIFACTS|LEGION_TEST_NATS_URL|LEGION_TEST_NATS_MONITOR_URL|LEGION_PREPUSH_STRACE)
      refuse 'runner-owned names: LEGION_TEST_PG_DSN LEGION_E2E_PG_DSN LEGION_GO_JOB_ARTIFACTS LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL LEGION_PREPUSH_STRACE' ;;
  esac
done
root=$(cd "$here/../.." && pwd)
# daemon_go_tools_tar <tar>: the Job's tools.tar: the checkout that makes REF's tree, the runner,
# the port reporter it sources, and the nats-server fetch it runs beside itself. The Job checks out
# REF, which may predate .github/scripts/fetch-ci-tool.sh, so the runner never takes the fetch from
# REF. The three fetch files keep their layout from the root, so ci-tools.sh's default manifest,
# ../ci-tools.yaml from its own directory, resolves. lib/daemon-go-job.test.ts stages its runner
# and checkout with this function.
daemon_go_tools_tar() {
  tar -cf "$1" -C "$here/lib" daemon-go-job-checkout.sh daemon-go-job-run.sh report-port.sh \
    -C "$root" .github/scripts/fetch-ci-tool.sh .github/scripts/ci-tools.sh .github/ci-tools.yaml
}
# daemon_go_pg_stat_tests: the tests that the go_test_part targets of the BUILD.bazel text on stdin
# run on //bazel/postgres:server_pg_stat, one a line: a target that sets
# DISPATCH_TEST_DATABASE_URL_FROM to DISPATCH_PG_STAT_DATABASE_URL, as api_pg_stat_test does, and
# names its tests in its -test.run list. It exits 1, naming the target, where such a target names
# no list it can read, since its tests would then run on the other server with nothing to say so.
daemon_go_pg_stat_tests() {
  python3 -c 'import re, sys
for part in re.findall(r"go_test_part\((.*?)\n\)", sys.stdin.read(), re.S):
    if not re.search(r"\"DISPATCH_TEST_DATABASE_URL_FROM\":\s*\"DISPATCH_PG_STAT_DATABASE_URL\"", part):
        continue
    run = re.search(r"\"-test\.run\",\s*anchored\(\[(.*?)\]\)", part, re.S)
    if not run:
        name = re.search(r"name\s*=\s*\"([^\"]+)\"", part)
        sys.exit("cannot read the tests of %s, which runs on the pg_stat server" % (name.group(1) if name else "a go_test_part"))
    print("\n".join(re.findall(r"\"(Test\w*)\"", run.group(1))))'
}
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
  # CI runs a test on //bazel/postgres:server, a server of CI's service settings, unless a target
  # of its package's BUILD.bazel runs it on server_pg_stat, which also preloads pg_stat_statements
  # (daemon_go_pg_stat_tests). The Job runs both (daemon-go-job.yaml), and each step on the server
  # CI runs its tests on: a step that names tests of both is split in two, the pg_stat tests
  # second, since one test binary reads one server. A package is read by its directory, with or
  # without a trailing slash, `.` being the module's own; a pattern names no one BUILD.bazel to read.
  for name in "${package_list[@]}"; do
    [[ $name != *...* ]] || refuse "invalid package in $step: $name is a pattern, so no BUILD.bazel says which server CI runs its tests on; name the packages"
  done
  pg_stat_tests=$(for name in "${package_list[@]}"; do
    build=$dir/${name#./}
    build=${build%/}
    [ "$name" != . ] || build=$dir
    git -C "$root" show "$ref:$build/BUILD.bazel" 2>/dev/null || true
  done | daemon_go_pg_stat_tests) || refuse "cannot tell which server CI runs $step on"
  pg_stat_tests=$(jq -Rsc '[splits("\n") | select(length > 0)]' <<<"$pg_stat_tests")
  # Linux caps one argument or environment string at 128 KiB (MAX_ARG_STRLEN), and the step list
  # of a whole package's tests passes it, so the list travels on stdin and in files, never as one.
  step_json=$(printf '%s' "$tests" | jq -c -R --arg dir "$dir" --arg pkgs "$pkgs" --argjson pg_stat "$pg_stat_tests" --slurpfile list <(printf '%s' "$step_json") '
    {dir:$dir, packages:($pkgs|split(","))} as $step | split(",") as $tests |
    ($tests | map(select(. as $t | $pg_stat | index($t) == null))) as $service |
    ($tests | map(select(. as $t | $pg_stat | index($t) != null))) as $stat |
    $list[0] + [if ($service | length) > 0 then $step + {tests:$service} else empty end,
      if ($stat | length) > 0 then $step + {tests:$stat, database:"pg_stat"} else empty end]')
done
# The Job's steps, which a split step (above) makes more than the --step flags.
job_steps=$(jq length <<<"$step_json")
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
    for ((n=1; n<=job_steps; n++)); do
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
# The leak guard's push tests record with the strace that .github/actions/install-strace builds
# (LEGION_PREPUSH_STRACE). The worker image has no make, so the Job cannot build it: the bucket
# keeps a build under the recipe's inputs hash, which changes with install-strace's source.json,
# install.sh or a patch, and the client copies it into this run's input. The build depends on
# those inputs alone, so every project's client reads the same one, outside the project's prefix.
prepush_strace=null
if [ "$dry" = false ]; then
  # The recorder is the build of this checkout's install-strace, so the tree the Job tests (REF, with
  # the patch) must hold the same one.
  GIT_INDEX_FILE="$work/strace.index" git -C "$root" read-tree "$ref"
  [ -z "$patch" ] || GIT_INDEX_FILE="$work/strace.index" git -C "$root" apply --cached "$patch"
  GIT_INDEX_FILE="$work/strace.index" git -C "$root" diff --quiet -- .github/actions/install-strace ||
    refuse "the tree the Job tests (--ref with --patch) holds another .github/actions/install-strace than this checkout, whose build the Job would use; run the client from a checkout that holds the tested tree's install-strace"
  strace_identity=$(bash "$root/.github/actions/install-strace/install.sh" --identity) || refuse 'install-strace --identity failed'
  strace_inputs=$(sed -n 's/^inputs=//p' <<<"$strace_identity")
  [[ $strace_inputs =~ ^[0-9a-f]{64}$ ]] || refuse "install-strace --identity printed no inputs hash: $strace_identity"
  strace_store="gs://$bucket/out/builds/prepush-strace/$strace_inputs"
  strace_upload="dir=\$(mktemp -d)/prepush-strace && bash .github/actions/install-strace/install.sh \"\$dir\" && gcloud storage cp --if-generation-match=0 \"\$dir/bin/strace\" \"\$dir/install-identity.json\" $strace_store/"
  strace_rebuild="Build it on a machine with make and a glibc no newer than the worker image's, and upload it: $strace_upload"
  # A listing of the one name exits 0 with [] when the object is absent, and fails when gcloud
  # cannot read the bucket, so a denied or failed read is not taken for a missing build. It also
  # holds the versions a replace or a delete left, which the bucket keeps for a day, each with a
  # noncurrent_time; only a version without one is the object.
  strace_listing=$(gcloud storage objects list "$strace_store/install-identity.json" --format=json) ||
    refuse "could not list $strace_store/install-identity.json (gcloud's error is above), so whether the bucket holds the prepush strace recorder of install-strace inputs $strace_inputs is unknown"
  jq -e 'any(.[]; .noncurrent_time == null)' <<<"$strace_listing" >/dev/null || case $? in
    1) refuse "the bucket holds no prepush strace recorder of install-strace inputs $strace_inputs. $strace_rebuild" ;;
    *) refuse "the listing of $strace_store/install-identity.json is no JSON list of objects: $strace_listing" ;;
  esac
  gcloud storage cp "$strace_store/install-identity.json" "$work/prepush-strace.json" ||
    refuse "could not read $strace_store/install-identity.json, which the bucket lists (gcloud's error is above)"
  strace_sha=$(jq -er --arg inputs "$strace_inputs" 'select(.inputs_sha256 == $inputs) | .binary_sha256 | select(test("^[0-9a-f]{64}$"))' "$work/prepush-strace.json") ||
    refuse "$strace_store/install-identity.json does not record a build of install-strace inputs $strace_inputs. The objects there must be removed before a build of these inputs can be uploaded, from a machine with make and a glibc no newer than the worker image's: $strace_upload"
  gcloud storage cp --if-generation-match=0 "$strace_store/strace" "$input/prepush-strace" ||
    refuse "could not copy $strace_store/strace, beside an identity of install-strace inputs $strace_inputs, into the run's input (gcloud's error is above)"
  strace_gen=$(gcloud storage objects describe "$input/prepush-strace" --format='value(generation)')
  prepush_strace=$(jq -cn --arg object "$input/prepush-strace" --arg generation "$strace_gen" --arg sha256 "$strace_sha" --arg inputs "$strace_inputs" \
    '{object:$object,generation:$generation,sha256:$sha256,inputs:$inputs}')
fi
patch_sha=none
[ -z "$patch" ] || patch_sha=$(sha256sum "$patch" | cut -d ' ' -f1)
echo "patch sha256=$patch_sha"
# The Job's database is CI's Postgres service, beside the tests (daemon-go-job.yaml's postgres
# container): it runs the command line every CI service runs, which
# .github/scripts/postgres-service-settings.sh prints, and the runner reads each setting back.
pg_command=$("$root/.github/scripts/postgres-service-settings.sh" --command)
pg_settings=$(jq -Rce 'split(" ") as $w
  | if ($w[0] == "postgres") and (($w | length) % 2 == 1) and ([range(1; $w | length; 2) | $w[.]] | all(. == "-c"))
    then [range(2; $w | length; 2) | $w[.]] else error("not postgres -c <setting>...") end' <<<"$pg_command") ||
  refuse "postgres-service-settings.sh --command printed $pg_command, not postgres -c <setting>..."
# The pg_stat server is //bazel/postgres:server_pg_stat: those settings, then the arguments its
# target adds, a later setting of a name replacing the earlier, as on postgres' command line.
pg_stat_settings=$(python3 -c 'import json, re, sys
target = re.search(r"postgres_server\(\s*name\s*=\s*\"server_pg_stat\",\s*args\s*=\s*\[(.*?)\]", open(sys.argv[1]).read(), re.S)
words = re.findall(r"\"([^\"]*)\"", target.group(1)) if target else []
if not words or len(words) % 2 or any(word != "-c" for word in words[::2]):
    sys.exit("server_pg_stat in %s names no -c <setting> arguments" % sys.argv[1])
settings = dict(setting.split("=", 1) for setting in json.loads(sys.argv[2]) + words[1::2])
print(json.dumps([name + "=" + value for name, value in settings.items()]))' "$root/bazel/postgres/BUILD.bazel" "$pg_settings") ||
  refuse 'cannot read the settings of //bazel/postgres:server_pg_stat'
jq -c --arg run "$run" --arg job '' --arg ref "$ref" --arg patch_sha256 "$patch_sha" --arg image "$image" --arg timeout "$timeout" --argjson env "$env_json" --argjson race "$race" --argjson nats "$nats" --argjson postgres "$pg_settings" --argjson pg_stat "$pg_stat_settings" --argjson prepush_strace "$prepush_strace" '{run:$run,job:$job,ref:$ref,patch_sha256:$patch_sha256,image:$image,env:$env,steps:.,timeout:$timeout,race:$race,nats:$nats,postgres_settings:$postgres,postgres_pg_stat_settings:$pg_stat,prepush_strace:$prepush_strace}' <<<"$step_json" > "$work/config.json"
cp "$work/config.json" "$out/config.json"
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
PG_ARGS=$(jq -c '["postgres"] + [.[] | "-c", .]' <<<"$pg_settings")
PG_STAT_ARGS=$(jq -c '["postgres"] + [.[] | "-c", .] + ["-c", "port=5433"]' <<<"$pg_stat_settings")
export NAMESPACE="$namespace" OWNER="$owner" PROJECT="$project" LABEL_DOMAIN="$label_domain" RUN_LABEL="$run" SESSION="$session" SESSION_TITLE="$title" DEADLINE="$deadline" NODE_SELECTOR="$node_selector" IMAGE="$image" INPUT="$input" OUTPUT="$output" REF="$ref" BUNDLE_GENERATION="$bundle_gen" BUNDLE_SHA256="$bundle_sha" PATCH_GENERATION="$patch_gen" PATCH_SHA256="$patch_sha" TOOLS_GENERATION="$tools_gen" TOOLS_SHA256="$tools_sha" CONFIG_GENERATION="$config_gen" CONFIG_SHA256="$config_sha" CPU="$cpu" MEMORY="$memory" PG_ARGS PG_STAT_ARGS CALLER_ENV_JSON
python3 -c 'import json,os,re,sys; s=open(sys.argv[1]).read(); raw={"LABEL_DOMAIN","DEADLINE","NODE_SELECTOR","PG_ARGS","PG_STAT_ARGS"}; s=re.sub(r"\$\{([A-Z0-9_]+)\}", lambda m: os.environ[m[1]] if m[1] in raw else json.dumps(os.environ[m[1]], ensure_ascii=False), s); env=json.loads(os.environ["CALLER_ENV_JSON"]); entries="\n".join("            - name: "+json.dumps(k)+"\n              value: "+json.dumps(v, ensure_ascii=False) for k,v in env.items()); print(s.replace("            # Caller-provided environment\n", entries+"\n", 1),end="")' "$here/daemon-go-job.yaml" > "$work/job.yaml"
cp "$work/job.yaml" "$out/job.yaml"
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
awk -F '\t' 'NF != 4 { exit 1 }' "$out/verdict.tsv" || { echo 'malformed verdict' >&2; exit 3; }
cut -f 1,2 "$out/verdict.tsv" > "$work/actual"
diff -u "$work/expected" "$work/actual" || { echo 'verdict does not match the requested tests' >&2; exit 3; }
gcloud storage cp "$output/run.json" "$out/run.json" || exit 3
for ((n=1; n<=job_steps; n++)); do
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
jq -e --argjson count "$job_steps" '.step_exit_codes | type == "array" and length == $count and all(.[]; type == "number" and . >= 0 and floor == .)' "$out/run.json" >/dev/null || exit 3
jq --arg job "$job" --argjson failed "$failed_pods" '.job=$job | .job_failed_pods=$failed' "$out/run.json" > "$work/run.json"
mv "$work/run.json" "$out/run.json"
gcloud storage cp "$out/run.json" "$output/run.json" || exit 3
result=0 skipped=()
if jq -e 'any(.step_exit_codes[]; . != 0)' "$out/run.json" >/dev/null; then result=1; fi
while IFS=$'\t' read -r number name job_verdict packages || [ -n "$number" ]; do
  [ -n "$number" ] && [ -n "$name" ] && [ -n "$packages" ] || exit 3
  case "$job_verdict" in PASS|FAIL|SKIP|MISSING) ;; *) exit 3 ;; esac
  printf 'RESULT %s %s packages=%s\n' "$name" "${job_verdict,,}" "$packages"
  case "$job_verdict" in
    PASS) ;;
    SKIP) [[ " ${skipped[*]} " == *" $name "* ]] || skipped+=("$name") ;;
    *) result=1 ;;
  esac
done < "$out/verdict.tsv"
# A requested test that skipped proves nothing, so it is no pass; it did not fail either, so the
# verdict names it apart, with an exit of its own.
if [ "$result" = 0 ] && [ "${#skipped[@]}" -gt 0 ]; then result=4; fi
case "$result" in
  0) echo 'VERDICT pass' ;;
  4) echo "VERDICT skip tests=$(IFS=,; echo "${skipped[*]}")" ;;
  *) echo 'VERDICT fail' ;;
esac
finished=true
exit "$result"
