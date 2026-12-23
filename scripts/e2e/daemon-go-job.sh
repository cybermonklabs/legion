#!/usr/bin/env bash
# Run named Go tests in a build Job with CI's PostgreSQL servers beside them, and NATS.
# Needs git, jq, python3 with PyYAML, gcc, go, kubectl, gcloud, a manager kubeconfig and the build bucket in LEGION_BUILD_JOB_SETTINGS.
set -euo pipefail
ref='' out='' patch='' image=''
# The memory and disk defaults come from the runs of this script that took them, 2026-12-14 to 2026-12-20.
# Disk: the largest use, 17.6 GiB, plus a tenth, rounded up (20Gi). Memory: the pod's high-water mark
# (container_memory_max_usage_bytes) reached 28.6 GiB without --race, which plus a tenth gives 32Gi; a run of the
# same package at 14Gi was killed for memory, though no per-minute sample showed more than 11.8 GiB. Runs under
# --race reached the 32 GiB limit itself, so their unbounded peak is unmeasured; they keep the same 32Gi, the
# size they ran at. A run's CPU is its timing condition (cpu-qos: guaranteed), and the 95th-percentile run's
# one-minute peak, 7.2 cores, nearly fills the 8.
timeout=60m deadline=7200 cpu=8 memory=32Gi disk=20Gi race=false nats=true dry=false
wait_slack=${LEGION_DAEMON_GO_JOB_WAIT_SLACK:-3600}
gcloud_timeout=${LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT:-120}
gcloud_transfer_timeout=1200
session=${OMP_SESSION_ID:-} title=''
steps=() envs=()
refuse() { echo "daemon-go-job: $*" >&2; exit 2; }
daemon_go_gcloud() {
  local limit=$1
  shift
  # Let the caller handle the failure, including the launcher's ERR trap.
  timeout -k 10 --verbose "$limit" gcloud "$@" || return
}
while [ "$#" -gt 0 ]; do
  case "$1" in
    --race) race=true; shift ;;
    --no-nats) nats=false; shift ;;
    --dry-run) dry=true; shift ;;
    --ref|--step|--patch|--image|--timeout|--deadline|--cpu|--memory|--disk|--env|--session|--session-title|--out)
      [ "$#" -ge 2 ] || refuse "$1 needs a value"
      case "$1" in
        --ref) ref=$2 ;; --step) steps+=("$2") ;; --patch) patch=$2 ;; --image) image=$2 ;;
        --timeout) timeout=$2 ;; --deadline) deadline=$2 ;; --cpu) cpu=$2 ;; --memory) memory=$2 ;; --disk) disk=$2 ;;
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
[[ $gcloud_timeout =~ ^[1-9][0-9]{0,2}$ ]] && [ "$gcloud_timeout" -le 120 ] ||
  refuse 'LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT must be whole seconds from 1 to 120'
[[ $timeout = 0 || $timeout =~ ^([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|µs|μs|ms|s|m|h)(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|µs|μs|ms|s|m|h))*$ ]] || refuse '--timeout must be a Go duration'
[[ $cpu =~ ^[0-9]+([.][0-9]+)?m?$ ]] || refuse '--cpu is not a quantity'
[[ $memory =~ ^[0-9]+([.][0-9]+)?(Ki|Mi|Gi|Ti|k|M|G|T)?$ ]] || refuse '--memory is not a quantity'
# At most four digits, so the GiB count never overflows Bash's arithmetic or a Kubernetes quantity.
[[ $disk =~ ^[1-9][0-9]{0,3}Gi$ ]] && [ "${disk%Gi}" -ge 3 ] || refuse '--disk must be whole GiB from 3Gi to 9999Gi'
# The scratch volume takes the disk less 1 GiB for the role-private volume and 1 GiB for the
# container's own writes and logs.
scratch=$((${disk%Gi} - 2))Gi
for pair in "${envs[@]}"; do
  [[ $pair =~ ^LEGION_[A-Z0-9_]+= ]] || refuse "invalid --env: $pair"
  case "${pair%%=*}" in
    LEGION_TEST_PG_DSN|LEGION_E2E_PG_DSN|LEGION_GO_JOB_ARTIFACTS|LEGION_TEST_NATS_URL|LEGION_TEST_NATS_MONITOR_URL|LEGION_PREPUSH_STRACE|LEGION_TEST_NATS_IMAGE_HELPER)
      refuse 'runner-owned names: LEGION_TEST_PG_DSN LEGION_E2E_PG_DSN LEGION_GO_JOB_ARTIFACTS LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL LEGION_PREPUSH_STRACE LEGION_TEST_NATS_IMAGE_HELPER' ;;
    LEGION_TEST_FIXTURE_*) refuse "runner-owned environment variable: ${pair%%=*}" ;;
  esac
done
root=$(cd "$here/../.." && pwd)
# daemon_go_tools_tar <tar>: the Job's tools.tar: the checkout that makes REF's tree, the runner,
# the reader of the bucket's shared copies, the port reporter the runner sources, and
# the Bazel readers used for Go test selection and fixture setup, and the database skip checker,
# in their layout from the root. The Job runs these from the tar and not from REF, which may
# hold older copies or none.
# lib/daemon-go-job.test.ts stages its runner and checkout with this function.
daemon_go_tools_tar() {
  tar -cf "$1" -C "$here/lib" daemon-go-job-checkout.sh daemon-go-job-run.sh daemon-go-job-shared.sh report-port.sh \
    -C "$root" .github/scripts/go_name_lists.py .github/scripts/go_build_tags.py bazel/bazel_patterns.py \
    scripts/e2e/lib/daemon-go-job-envoy.py scripts/e2e/lib/daemon-go-job-fixtures.py \
    packages/envoy/scripts/database-skips.sh
}
# daemon_go_pg_stat_tests: the tests that the go_test_part targets of the BUILD.bazel text on stdin
# run on //bazel/postgres:server_pg_stat, one a line: a target that sets
# DISPATCH_TEST_DATABASE_URL_FROM to DISPATCH_PG_STAT_DATABASE_URL, as api_pg_stat_test does, and
# names its tests in its -test.run list. It exits 1, naming the target, where such a target names
# no list it can read, since its tests would then run on the other server with nothing to say so.
daemon_go_pg_stat_tests() {
  python3 -c 'import ast, re, sys
tree = ast.parse(sys.stdin.read())
markers = {"DISPATCH_PG_STAT_DATABASE_URL", "postgres_pg_stat"}
unread = {id(node) for node in ast.walk(tree)
          if isinstance(node, ast.Constant) and isinstance(node.value, str) and node.value in markers}
for part in tree.body:
    call = part.value if isinstance(part, ast.Expr) else None
    if not (isinstance(call, ast.Call) and isinstance(call.func, ast.Name) and call.func.id == "go_test_part"):
        continue
    found = unread.intersection(id(node) for node in ast.walk(call))
    if not found:
        continue
    unread.difference_update(found)
    kwargs = {kw.arg: kw.value for kw in call.keywords}
    args = kwargs.get("args")
    items = args.elts if isinstance(args, ast.List) else []
    tests = []
    for flag, value in zip(items, items[1:]):
        if not (isinstance(flag, ast.Constant) and flag.value == "-test.run"):
            continue
        if isinstance(value, ast.Call) and isinstance(value.func, ast.Name) and value.func.id == "anchored" and len(value.args) == 1:
            try:
                tests = ast.literal_eval(value.args[0])
            except (SyntaxError, ValueError):
                pass
        break
    if not isinstance(tests, list) or not tests or not all(isinstance(test, str) and re.fullmatch(r"Test\w*", test) for test in tests):
        name = kwargs.get("name")
        sys.exit("cannot read the tests of %s, which runs on the pg_stat server" % (name.value if isinstance(name, ast.Constant) else "a go_test_part"))
    print("\n".join(tests))
if unread:
    sys.exit("pg_stat routing outside a supported go_test_part")'
}
ref=$(git -C "$root" rev-parse --verify "$ref^{commit}" 2>/dev/null) || refuse 'ref is not a commit'
mkdir -p "${TMPDIR:-$HOME/.cache}"
work=$(mktemp -d "${TMPDIR:-$HOME/.cache}/daemon-go-job.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
GIT_INDEX_FILE="$work/tree.index" git -C "$root" read-tree "$ref"
if [ -n "$patch" ]; then
  [ -f "$patch" ] || refuse 'patch is not a file'
  patch=$(realpath "$patch")
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" apply --cached "$patch" || refuse 'patch does not apply to the ref'
fi
daemon_module=''
step_json='[]'
for step in "${steps[@]}"; do
  [[ $step != *$'\n'* && $step != *$'\r'* && $step == *:*:* && ${step//[^:]/} == '::' ]] || refuse "invalid step: $step"
  IFS=: read -r dir pkgs tests <<< "$step"
  [[ $dir =~ ^[A-Za-z0-9_./-]+$ && $dir != /* && /$dir/ != *'/../'* && -n $pkgs && -n $tests ]] || refuse "invalid step: $step"
  dir=$(realpath -ms --relative-to="$root" -- "$root/$dir")
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" cat-file -e ":$dir/go.mod" 2>/dev/null || refuse "no go.mod at $dir in the tested tree"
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
  # CI runs a test on //bazel/postgres:server, a server of CI's service settings, unless a target
  # of its package's BUILD.bazel runs it on server_pg_stat, which also preloads pg_stat_statements
  # (daemon_go_pg_stat_tests). The Job runs both (daemon-go-job.yaml), and each step on the server
  # CI runs its tests on: a step that names tests of both is split in two, the pg_stat tests
  # second, since one test binary reads one server. A package is read by its directory, with or
  # without a trailing slash, `.` being the module's own; a pattern names no one BUILD.bazel to read.
  legion_fixtures=false
  package_dirs=()
  for name in "${package_list[@]}"; do
    [[ $name != *...* ]] || refuse "invalid package in $step: $name is a pattern, so no BUILD.bazel says which server CI runs its tests on; name the packages"
    case "$name" in
      .|..|./*|../*) package_dir=$(realpath -ms --relative-to="$root" -- "$root/$dir/$name") ;;
      /*) package_dir=$(realpath -ms --relative-to=/scratch/src -- "$name") ;;
      */cmd/legion|*/cmd/legion/)
        package_dir=''
        if [ ! -e "$work/daemon.go.mod" ] &&
          GIT_INDEX_FILE="$work/tree.index" git -C "$root" show ':packages/daemon/go.mod' >"$work/daemon.go.mod" 2>/dev/null; then
          daemon_module=$(GOWORK=off GOTOOLCHAIN=local go mod edit -json "$work/daemon.go.mod" |
            jq -er '.Module.Path') || refuse 'cannot read the module path of packages/daemon/go.mod in the tested tree'
        fi
        if [[ -n $daemon_module && ${name%/} = "$daemon_module/cmd/legion" ]]; then
          package_dir=packages/daemon/cmd/legion
        fi ;;
      *) package_dir='' ;;
    esac
    [[ $package_dir != packages/daemon/cmd/legion ]] || legion_fixtures=true
    package_dirs+=("${package_dir:-$dir/${name%/}}")
  done
  pg_stat_tests=$(for build in "${package_dirs[@]}"; do
    if GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files --error-unmatch -- "$build/BUILD.bazel" >/dev/null 2>&1; then
      GIT_INDEX_FILE="$work/tree.index" git -C "$root" show ":$build/BUILD.bazel" || exit 1
    fi
  done | daemon_go_pg_stat_tests) || refuse "cannot tell which server CI runs $step on"
  pg_stat_tests=$(jq -Rsc '[splits("\n") | select(length > 0)]' <<<"$pg_stat_tests")
  # Linux caps one argument or environment string at 128 KiB (MAX_ARG_STRLEN), and the step list
  # of a whole package's tests passes it, so the list travels on stdin and in files, never as one.
  step_json=$(printf '%s' "$tests" | jq -c -R --arg dir "$dir" --arg pkgs "$pkgs" \
    --argjson pg_stat "$pg_stat_tests" --argjson legion_fixtures "$legion_fixtures" \
    --slurpfile list <(printf '%s' "$step_json") '
    ({dir:$dir, packages:($pkgs|split(","))} |
      if $legion_fixtures then . + {legion_fixtures:true} else . end) as $step | split(",") as $tests |
    $list[0] + (if $tests == ["*"] then
      [$step + {whole_package:true, tests:[], pg_stat_tests:$pg_stat}]
    else
      ($tests | map(select(. as $t | $pg_stat | index($t) == null))) as $service |
      ($tests | map(select(. as $t | $pg_stat | index($t) != null))) as $stat |
      [if ($service | length) > 0 then $step + {tests:$service} else empty end,
        if ($stat | length) > 0 then $step + {tests:$stat, database:"pg_stat"} else empty end]
    end)')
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
if [ -z "$title" ] && command -v envoy >/dev/null && sessions=$(timeout 5s envoy ps --json 2>/dev/null); then
  title=$(jq -r --arg id "$session" '[.[] | select(.session_id == $id) | .title | select(type == "string" and length > 0)] | first // empty' <<<"$sessions" 2>/dev/null) || title=''
fi
title=${title:-Daemon Go test Job}
trap 'echo "daemon-go-job: could not obtain a verdict" >&2; exit 3' ERR
mkdir -p "$out"
job='' finished=false create_started=false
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
      daemon_go_gcloud "$gcloud_timeout" storage cp "$output/step-$n.log" "$out/step-$n.log" 2>/dev/null || true
    done
    kubectl --kubeconfig "$kube" -n "$namespace" delete job "$job" --ignore-not-found --wait=false >&2 || true
  fi
  # A Go toolchain switch while the client made the module cache leaves read-only files there.
  chmod -R u+w "$work" 2>/dev/null || true
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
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
prepush_strace=null nats_server=null jj=null
# Snapshot and module cache lifetimes follow reuse, but the bytes a Job gets must stay pinned.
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
    if ! info=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$object" --format='value(generation,custom_fields.sha256)' 2>/dev/null) || [ -z "$info" ]; then
      [ -f "$file" ] || "$@" "$file" >&2 || return 1
      sha=$(sha256sum "$file") || return 1
      sha=${sha%% *}
      [[ $sha =~ ^[0-9a-f]{64}$ ]] || return 1
      daemon_go_gcloud "$gcloud_transfer_timeout" storage cp --if-generation-match=0 --custom-metadata="sha256=$sha" "${time_flags[@]}" "$file" "$object" >&2 || true
      info=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$object" --format='value(generation,custom_fields.sha256)') || continue
    fi
    [[ $info =~ ^[0-9]+[[:space:]]+[0-9a-f]{64}$ ]] || { echo "$object records no generation and sha256: $info" >&2; return 1; }
    gen=${info%%[[:space:]]*}
    if [ "$policy" != refresh ] || daemon_go_gcloud "$gcloud_timeout" storage objects update "$object" "${time_flags[@]}" --if-generation-match="$gen" >&2; then
      printf '%s\n' "$info"
      return 0
    fi
    # A delete or another writer can win between the describe and the update.
    if daemon_go_recent_generation "$object" "$gen" "$custom_time"; then
      printf '%s\n' "$info"
      return 0
    fi
  done
  return 1
}

daemon_go_recent_generation() {
  local fields generation stamp stamp_seconds requested_seconds
  fields=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$1" --format='value(generation,custom_time)') || return 1
  read -r generation stamp <<<"$fields"
  [ "$generation" = "$2" ] && [ -n "$stamp" ] || return 1
  stamp_seconds=$(date -u -d "$stamp" +%s) || return 1
  requested_seconds=$(date -u -d "$3" +%s) || return 1
  [ "$stamp_seconds" -ge "$requested_seconds" ]
}
# daemon_go_snapshot <commit> <file>: the pack of <commit>, every object of its tree, and the commits
# and trees of its history, without their files. It runs under daemon_go_shared with errexit off, so
# the walks are joined with && to keep a failed first walk from packing a snapshot without its files.
# shellcheck disable=SC2329 # run by daemon_go_shared
daemon_go_snapshot() { { git -C "$root" rev-list --objects --no-walk "$1" && git -C "$root" rev-list --objects --filter=blob:none "$1"; } | git -C "$root" pack-objects --stdout -q > "$2"; }
# daemon_go_modules <file>: the tar of a Go module download cache (cache/download) holding each
# module the steps' go commands read, made from the tested tree's go.work and go.mod files alone.
# What this machine's own module cache lacks comes through this machine's GOPROXY.
# shellcheck disable=SC2329 # run by daemon_go_shared
daemon_go_modules() {
  local tree=$work/modules proxy dir want work_file
  mkdir -p "$tree" "$work/gomod/cache/download" || return 1
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index --prefix="$tree/" -- "${module_files[@]}" || return 1
  proxy="file://$(go env GOMODCACHE)/cache/download,$(go env GOPROXY)"
  for dir in "${module_dirs[@]}"; do
    # The Job's go finds go.work as the default GOWORK=auto does; a GOWORK this shell sets would
    # download another module set.
    GOWORK=auto GOMODCACHE="$work/gomod" GOPROXY="$proxy" GOFLAGS='-mod=mod -modcacherw' go -C "$tree/$dir" mod download || return 1
  done
  # The Go release the tested tree asks for, so a worker image with an older Go switches to it from
  # the cache and not from the module proxy. A client on that release downloads no toolchain above.
  # Each step's release is read from the go.work its go uses, or its own go.mod without one. Go runs
  # the higher of the go line's release and the toolchain line's, where that line is not "default";
  # a go line of two numbers is that release's .0.
  for dir in "${module_dirs[@]}"; do
    work_file=$(GOWORK=auto go -C "$tree/$dir" env GOWORK) || return 1
    if [ -n "$work_file" ] && [ "$work_file" != off ]; then
      want=$(go work edit -json "$work_file") || return 1
    else
      want=$(go mod edit -json "$tree/$dir/go.mod") || return 1
    fi
    want=$(jq -r '"go" + .Go, (.Toolchain // "default" | select(. != "default")) | if test("^go[0-9]+[.][0-9]+$") then . + ".0" else . end' <<<"$want" | sort -V | tail -n 1) || return 1
    GOMODCACHE="$work/gomod" GOPROXY="$proxy" GOFLAGS=-modcacherw go -C "$tree" mod download "golang.org/toolchain@v0.0.1-$want.linux-amd64" || return 1
  done
  tar -C "$work/gomod/cache" -cf "$1" download
}
# daemon_go_nats_copy <file>: builds at <file>, a path that ends in /nats-server, the nats-server
# of the tested tree's packages/envoy/go.mod and go.sum (nats_tree) with lib/daemon-go-job-run.sh's
# daemon_go_nats_build, in a shell of its own so the runner's functions stay out of this one.
# shellcheck disable=SC2329 # run by daemon_go_shared
daemon_go_nats_copy() {
  [ "${1##*/}" = nats-server ] || return 1
  (cd "$nats_tree" && bash -c '. "$1" && daemon_go_nats_build "$2"' _ "$here/lib/daemon-go-job-run.sh" "${1%/*}")
}
if [ "$dry" = false ]; then
  # The run pack carries the history this checkout holds, and the Job's checkout has no shallow
  # boundary, so a shallow checkout would send a history whose walk fails in the Job.
  [ "$(git -C "$root" rev-parse --is-shallow-repository)" = false ] ||
    refuse "this checkout is shallow, and the Job needs its whole history: run 'git fetch --unshallow origin' first"
  # ci-tools.sh reads the jj row of .github/ci-tools.yaml with PyYAML.
  python3 -c 'import yaml' 2>/dev/null ||
    refuse 'reading the jj row of .github/ci-tools.yaml needs python3 with PyYAML (python3-yaml); install it'
  # The recorder is the build of this checkout's install-strace, so the tree the Job tests (REF, with
  # the patch) must hold the same one.
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" diff --quiet -- .github/actions/install-strace ||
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
  strace_listing=$(daemon_go_gcloud "$gcloud_timeout" storage objects list "$strace_store/install-identity.json" --format=json) ||
    refuse "could not list $strace_store/install-identity.json (gcloud's error is above), so whether the bucket holds the prepush strace recorder of install-strace inputs $strace_inputs is unknown"
  jq -e 'any(.[]; .noncurrent_time == null)' <<<"$strace_listing" >/dev/null || case $? in
    1) refuse "the bucket holds no prepush strace recorder of install-strace inputs $strace_inputs. $strace_rebuild" ;;
    *) refuse "the listing of $strace_store/install-identity.json is no JSON list of objects: $strace_listing" ;;
  esac
  daemon_go_gcloud "$gcloud_timeout" storage cp "$strace_store/install-identity.json" "$work/prepush-strace.json" ||
    refuse "could not read $strace_store/install-identity.json, which the bucket lists (gcloud's error is above)"
  strace_sha=$(jq -er --arg inputs "$strace_inputs" 'select(.inputs_sha256 == $inputs) | .binary_sha256 | select(test("^[0-9a-f]{64}$"))' "$work/prepush-strace.json") ||
    refuse "$strace_store/install-identity.json does not record a build of install-strace inputs $strace_inputs. The objects there must be removed before a build of these inputs can be uploaded, from a machine with make and a glibc no newer than the worker image's: $strace_upload"
  daemon_go_gcloud "$gcloud_timeout" storage cp --if-generation-match=0 "$strace_store/strace" "$input/prepush-strace" ||
    refuse "could not copy $strace_store/strace, beside an identity of install-strace inputs $strace_inputs, into the run's input (gcloud's error is above)"
  strace_gen=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$input/prepush-strace" --format='value(generation)')
  prepush_strace=$(jq -cn --arg object "$input/prepush-strace" --arg generation "$strace_gen" --arg sha256 "$strace_sha" --arg inputs "$strace_inputs" \
    '{object:$object,generation:$generation,sha256:$sha256,inputs:$inputs}')
  # The Job's jj is the one the tested tree's .github/ci-tools.yaml pins (its jj row), as
  # .github/actions/install-jj installs it on CI: fixturegit.PinnedJJ tests the jj whose bytes have
  # that row's digest, and the worker image's own jj can be another release. The row's digest is the
  # binary's, which ci_tools_fetch holds the fetch to; the bucket keeps one copy per digest. The
  # build nodes are x86_64, so the row is jj on any client.
  GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index --prefix="$work/tested/" -- .github/ci-tools.yaml ||
    refuse 'the tree the Job tests holds no .github/ci-tools.yaml'
  jj_digest=$(CI_TOOLS_MANIFEST="$work/tested/.github/ci-tools.yaml" bash -c '. "$0" && ci_tools_digest jj' "$root/.github/scripts/ci-tools.sh") ||
    refuse "the tree the Job tests pins no jj in .github/ci-tools.yaml"
  [[ $jj_digest =~ ^[0-9a-f]{64}$ ]] || refuse "the tree the Job tests pins no jj in .github/ci-tools.yaml"
  jj_object="gs://$bucket/out/builds/$project/jj/$jj_digest/jj"
  # shellcheck disable=SC2016,SC2329 # the child shell expands these words; daemon_go_shared calls it
  daemon_go_jj() { CI_TOOLS_MANIFEST="$work/tested/.github/ci-tools.yaml" bash -c '. "$0" && ci_tools_fetch jj "$1"' "$root/.github/scripts/ci-tools.sh" "$1"; }
  jj_copy=$(daemon_go_shared "$jj_object" "$work/jj" fixed daemon_go_jj) ||
    refuse "no copy of jj at $jj_object"
  read -r jj_gen jj_sha <<<"$jj_copy"
  [ "$jj_sha" = "$jj_digest" ] || refuse "$jj_object records sha256 $jj_sha, not $jj_digest, the jj binary the tested tree pins"
  jj=$(jq -cn --arg object "$jj_object" --arg generation "$jj_gen" --arg sha256 "$jj_sha" '{object:$object,generation:$generation,sha256:$sha256}')
  # The Job's nats-server is the build of the nats-server the tested tree's packages/envoy/go.mod
  # names, made here by daemon_go_nats_copy with lib/daemon-go-job-run.sh's daemon_go_nats_build,
  # which the Job runs itself where it has no copy. The client runs on x86_64 Linux, as the build
  # nodes do, and the build uses no cgo, so the binary runs on the worker image whatever its C
  # library. The bucket keeps one copy per build, and the key hashes all that shapes it: the text
  # of the two functions, the Go release the build selects in that tree (`go env GOVERSION` there
  # with no workspace, as the build runs, so go.mod's toolchain line and this machine's Go both
  # count), and that go.mod and go.sum.
  if [ "$nats" = true ]; then
    [ "$(uname -m)" = x86_64 ] || refuse "the build nodes are x86_64, and this $(uname -m) machine would build another nats-server"
    nats_tree=$work/nats-tree
    GIT_INDEX_FILE="$work/tree.index" git -C "$root" checkout-index --prefix="$nats_tree/" -- packages/envoy/go.mod packages/envoy/go.sum ||
      refuse 'the tree the Job tests holds no packages/envoy/go.mod and go.sum to build its nats-server from'
    nats_recipe=$({ declare -f daemon_go_nats_copy; bash -c '. "$1" && declare -f daemon_go_nats_build' _ "$here/lib/daemon-go-job-run.sh"; }) ||
      refuse "lib/daemon-go-job-run.sh defines no daemon_go_nats_build"
    nats_go=$(GOWORK=off go -C "$nats_tree/packages/envoy" env GOVERSION) ||
      refuse "go could not name the Go release that builds nats-server from the tested tree's packages/envoy/go.mod (go's error is above)"
    nats_key=$({ printf '%s\n%s\n' "$nats_recipe" "$nats_go"; cat "$nats_tree/packages/envoy/go.mod" "$nats_tree/packages/envoy/go.sum"; } | sha256sum | cut -d ' ' -f1)
    nats_object="gs://$bucket/out/builds/$project/nats-server/$nats_key/nats-server"
    nats_copy=$(daemon_go_shared "$nats_object" "$work/nats-server" fixed daemon_go_nats_copy) ||
      refuse "no copy of nats-server at $nats_object"
    read -r nats_gen nats_sha <<<"$nats_copy"
    nats_server=$(jq -cn --arg object "$nats_object" --arg generation "$nats_gen" --arg sha256 "$nats_sha" '{object:$object,generation:$generation,sha256:$sha256}')
  fi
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
jq -c --arg run "$run" --arg job '' --arg ref "$ref" --arg patch_sha256 "$patch_sha" --arg image "$image" --arg timeout "$timeout" --argjson env "$env_json" --argjson race "$race" --argjson nats "$nats" --argjson postgres "$pg_settings" --argjson pg_stat "$pg_stat_settings" --argjson prepush_strace "$prepush_strace" --argjson nats_server "$nats_server" --argjson jj "$jj" '{run:$run,job:$job,ref:$ref,patch_sha256:$patch_sha256,image:$image,env:$env,steps:.,timeout:$timeout,race:$race,nats:$nats,postgres_settings:$postgres,postgres_pg_stat_settings:$pg_stat,prepush_strace:$prepush_strace,nats_server:$nats_server,jj:$jj}' <<<"$step_json" > "$work/config.json"
cp "$work/config.json" "$out/config.json"
config_sha=$(sha256sum "$work/config.json" | cut -d ' ' -f1)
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
  # The Job's checkout comes from the bucket, never from GitHub: a snapshot pack of an anchor commit
  # of main with its whole tree and the commits and trees of its history, which every run of that
  # anchor shares, and this run's pack of the commits and trees of REF's and origin/main's history
  # that the anchor's lacks, with every file REF's tree adds to the anchor's. The two hold what a
  # clone filtered by blob:none holds, so a history walk limited to a path reads no object from
  # GitHub. The anchor is the newest
  # first-parent ancestor of REF's merge base with origin/main that was committed before the start of
  # the base's six-hour UTC window, so one snapshot serves six hours of main.
  main=$(git -C "$root" rev-parse --verify 'origin/main^{commit}') || refuse 'this checkout has no origin/main'
  base=$(git -C "$root" merge-base "$ref" "$main") || refuse 'ref shares no history with origin/main'
  window=$(( $(git -C "$root" log -1 --format=%ct "$base") / 21600 * 21600 ))
  anchor=$(git -C "$root" rev-list -1 --first-parent --before="@$window" "$base")
  anchor=${anchor:-$base}
  snapshot="gs://$bucket/out/builds/$project/legion-snapshot/$anchor.trees.pack"
  daemon_go_pin_snapshot || exit 2
  # The objects REF's tree adds are those of its tree that the anchor's tree lacks, read tree against
  # tree: a walk of REF --not the anchor would also drop an object an older commit's tree holds, which
  # the snapshot does not.
  git -C "$root" rev-list --objects --no-walk "$anchor" | cut -d ' ' -f1 | LC_ALL=C sort > "$work/anchor.objects"
  { git -C "$root" rev-list --objects --filter=blob:none "$ref" "$main" --not "$anchor"
    git -C "$root" rev-list --objects --no-walk "$ref" | LC_ALL=C sort -k1,1 | LC_ALL=C join -v1 - "$work/anchor.objects"; } |
    git -C "$root" pack-objects --stdout -q > "$work/legion.pack"
  source_sha=$(sha256sum "$work/legion.pack" | cut -d ' ' -f1)
  daemon_go_gcloud "$gcloud_transfer_timeout" storage cp --if-generation-match=0 "$work/legion.pack" "$input/legion.pack"
  source_gen=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$input/legion.pack" --format='value(generation)')
  # The Job's Go module cache comes from the bucket too, one copy per set of the tested tree's
  # go.work and go.mod files and step directories.
  mapfile -t module_files < <(GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files -- ':(glob)**/go.work' ':(glob)**/go.work.sum' ':(glob)**/go.mod' ':(glob)**/go.sum')
  mapfile -t module_dirs < <(jq -r '.[].dir' <<<"$step_json" | sort -u)
  modules_key=$({ GIT_INDEX_FILE="$work/tree.index" git -C "$root" ls-files -s -- "${module_files[@]}"; printf 'dir %s\n' "${module_dirs[@]}"; echo 'cache with toolchain'; } | sha256sum | cut -d ' ' -f1)
  modules="gs://$bucket/out/builds/$project/gomodcache/$modules_key.tar"
  daemon_go_pin_modules || exit 2
  if [ -n "$patch" ]; then
    daemon_go_gcloud "$gcloud_timeout" storage cp --if-generation-match=0 "$patch" "$input/change.patch"
    patch_gen=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$input/change.patch" --format='value(generation)')
  fi
  daemon_go_tools_tar "$work/tools.tar"
  tools_sha=$(sha256sum "$work/tools.tar" | cut -d ' ' -f1)
  daemon_go_gcloud "$gcloud_transfer_timeout" storage cp --if-generation-match=0 "$work/tools.tar" "$input/tools.tar"
  tools_gen=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$input/tools.tar" --format='value(generation)')
  daemon_go_gcloud "$gcloud_timeout" storage cp --if-generation-match=0 "$work/config.json" "$input/config.json"
  config_gen=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$input/config.json" --format='value(generation)')
fi
# JSON strings are valid YAML scalars and keep input values out of the pod's shell program.
CALLER_ENV_JSON="$env_json"
PG_ARGS=$(jq -c '["postgres"] + [.[] | "-c", .]' <<<"$pg_settings")
PG_STAT_ARGS=$(jq -c '["postgres"] + [.[] | "-c", .] + ["-c", "port=5433"]' <<<"$pg_stat_settings")
export NAMESPACE="$namespace" OWNER="$owner" PROJECT="$project" LABEL_DOMAIN="$label_domain" RUN_LABEL="$run" SESSION="$session" SESSION_TITLE="$title" DEADLINE="$deadline" NODE_SELECTOR="$node_selector" IMAGE="$image" INPUT="$input" OUTPUT="$output" REF="$ref" MAIN="$main" SOURCE_GENERATION="$source_gen" SOURCE_SHA256="$source_sha" SNAPSHOT="$snapshot" MODULES="$modules" PATCH_GENERATION="$patch_gen" PATCH_SHA256="$patch_sha" TOOLS_GENERATION="$tools_gen" TOOLS_SHA256="$tools_sha" CONFIG_GENERATION="$config_gen" CONFIG_SHA256="$config_sha" CPU="$cpu" MEMORY="$memory" DISK="$disk" SCRATCH="$scratch" PG_ARGS PG_STAT_ARGS CALLER_ENV_JSON
# Keep the bootstrap template paired with the already-staged tools on replacement.
cp "$here/daemon-go-job.yaml" "$work/daemon-go-job.yaml" || exit 3
daemon_go_submit() {
  local managed
  export SNAPSHOT_GENERATION="$snapshot_gen" SNAPSHOT_SHA256="$snapshot_sha" MODULES_GENERATION="$modules_gen" MODULES_SHA256="$modules_sha"
  python3 -c 'import json,os,re,sys; s=open(sys.argv[1]).read(); raw={"LABEL_DOMAIN","DEADLINE","NODE_SELECTOR","PG_ARGS","PG_STAT_ARGS"}; s=re.sub(r"\$\{([A-Z0-9_]+)\}", lambda m: os.environ[m[1]] if m[1] in raw else json.dumps(os.environ[m[1]], ensure_ascii=False), s); env=json.loads(os.environ["CALLER_ENV_JSON"]); entries="\n".join("            - name: "+json.dumps(k)+"\n              value: "+json.dumps(v, ensure_ascii=False) for k,v in env.items()); print(s.replace("            # Caller-provided environment\n", entries+"\n", 1),end="")' "$work/daemon-go-job.yaml" > "$work/job.yaml" || exit 3
  cp "$work/job.yaml" "$out/job.yaml" || exit 3
  managed=$(kubectl --kubeconfig "$kube" -n "$namespace" create --dry-run=server -f "$work/job.yaml" -o 'jsonpath={.spec.managedBy}') || exit 3
  [ "$managed" = kueue.x-k8s.io/multikueue ] || { echo "manager did not admit MultiKueue: $managed" >&2; exit 3; }
  [ "$dry" = false ] || { echo "rendered $out/job.yaml"; exit 0; }
  : > "$work/job-name" || exit 3
  if [ "$replayed" = true ] && [ "$SECONDS" -ge "$wait_end" ]; then
    echo 'wait limit reached during replacement Job admission' >&2
    exit 3
  fi
  create_started=true
  (trap '' INT TERM HUP; kubectl --kubeconfig "$kube" -n "$namespace" --request-timeout=30s create -f "$work/job.yaml" -o 'jsonpath={.metadata.name}' > "$work/job-name") &
  wait "$!" || exit 3
  job=$(cat "$work/job-name") || exit 3
  [ -n "$job" ] || exit 3
  echo "Job $job: $output"
}
# Match the terminal Job controller message (pod_failure_policy.go, Kubernetes v1.36.6/v1.37.4).
# An unrecognized message, multiple matching conditions, or an earlier failed pod cannot authorize replay.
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
  current_admission=$(jq -r '"suspended=\(.spec.suspend // false) start=\(.status.startTime // "not-started")"' <<<"$state")
  if [ "$current_admission" != "$admission" ]; then
    echo "Job admission: $current_admission"
    admission=$current_admission
  fi
  if jq -e '[.status.conditions[]? | select(.type == "Failed" and .status == "True")] | length > 0' <<<"$state" >/dev/null; then
    jq -r '.status.conditions[]? | select(.type == "Failed" and .status == "True") | "Job failed: \(.reason // "unknown"): \(.message // "")"' <<<"$state" >&2
    if daemon_go_gcloud "$gcloud_timeout" storage cp "$output/bootstrap.log" "$work/bootstrap.log" 2>/dev/null && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    if [ "$replayed" = false ] &&
      failed_pod=$(daemon_go_cache_miss_pod) &&
      daemon_go_gcloud "$gcloud_timeout" storage cp "$output/shared-cache-miss-$failed_pod" "$work/shared-cache-miss" 2>/dev/null &&
      printf '%s %s\n' "$job" "$failed_pod" | cmp -s - "$work/shared-cache-miss"; then
      echo "Shared cache changed before Job $job could read it; resolving the inputs again." >&2
      kubectl --kubeconfig "$kube" -n "$namespace" delete job "$job" --ignore-not-found --wait=true --timeout=30s || exit 3
      job='' create_started=false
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
    if daemon_go_gcloud "$gcloud_timeout" storage cp "$output/verdict.tsv" "$work/verdict.tsv" 2>/dev/null; then complete=true; break; fi
    if daemon_go_gcloud "$gcloud_timeout" storage cp "$output/bootstrap.log" "$work/bootstrap.log" 2>/dev/null && [ -f "$work/bootstrap.log" ]; then cat "$work/bootstrap.log" >&2 || true; fi
    echo 'Job ended before verdict' >&2
    exit 3
  fi
  sleep 15
done
[[ $complete = true && -s "$work/verdict.tsv" ]] || { echo 'no completed verdict' >&2; exit 3; }
daemon_go_gcloud "$gcloud_timeout" storage cp "$output/run.json" "$out/run.json" || exit 3
if jq -e 'any(.[]; .whole_package)' <<<"$step_json" >/dev/null; then
  # Only a whole-package step gets its names from Go on the Job. All other request fields stay fixed.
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
  daemon_go_gcloud "$gcloud_timeout" storage cp "$output/step-$n.log" "$out/step-$n.log" || exit 3
  daemon_go_gcloud "$gcloud_timeout" storage cp "$output/step-$n.stderr.log" "$out/step-$n.stderr.log" || exit 3
done
remote_archive_size=$(daemon_go_gcloud "$gcloud_timeout" storage objects describe "$output/artifacts.tar" --format='value(size)') || exit 3
[[ $remote_archive_size =~ ^[0-9]+$ ]] && [ "$remote_archive_size" -le 1073741824 ] || { echo 'artifact archive exceeds 1 GiB or has invalid size' >&2; exit 3; }
daemon_go_gcloud "$gcloud_transfer_timeout" storage cp "$output/artifacts.tar" "$work/artifacts.tar" || exit 3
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
daemon_go_gcloud "$gcloud_timeout" storage cp "$out/run.json" "$output/run.json" || exit 3
result=0 skipped=()
declare -A subtest_skips=()
while IFS=$'\t' read -r number name count; do
  subtest_skips["$number:$name"]=$count
done < <(jq -r '.skipped_subtests[]? | [.step, .test, .count] | @tsv' "$out/run.json")
if jq -e 'any(.step_exit_codes[]; . != 0)' "$out/run.json" >/dev/null; then result=1; fi
declare -A checked_envoy_steps=() envoy_skips=()
check_steps=$(jq -c --slurpfile steps <(printf '%s' "$step_json") '
  . as $run |
  $steps[0] | to_entries[] | select(.value.dir == "packages/envoy") |
  {index: .key, whole: (.value.whole_package // false), check: $run.database_skip_checks[.key]}
' "$out/run.json") || exit 3
# Use the patched test index, not the staged checker's presence or the report's absence.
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
  # Validate this report against the downloaded Go log before rendering its verdict.
  projected=$(jq -cen --slurpfile report <(printf '%s' "$check") --argjson whole "$whole" \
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
while IFS=$'\t' read -r number name job_verdict packages || [ -n "$number" ]; do
  [ -n "$number" ] && [ -n "$name" ] && [ -n "$packages" ] || exit 3
  case "$job_verdict" in PASS|FAIL|SKIP|MISSING) ;; *) exit 3 ;; esac
  subtest_key=$number:$name
  printf 'RESULT %s %s packages=%s skipped_subtests=%s\n' "$name" "${job_verdict,,}" "$packages" "${subtest_skips[$subtest_key]:-0}"
  case "$job_verdict" in
    PASS) ;;
    SKIP)
      if [[ ${checked_envoy_steps[$number]:-} ]]; then
        [[ ${envoy_skips[$subtest_key]:-} ]] || { echo "step $number: no Envoy skip detail for $name" >&2; exit 3; }
      elif [[ " ${skipped[*]} " != *" $name "* ]]; then
        skipped+=("$name")
      fi ;;
    *) result=1 ;;
  esac
done < "$work/verdict.tsv"
if [ "$result" = 0 ] && [ "${#skipped[@]}" -gt 0 ]; then result=4; fi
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
  4) echo "VERDICT skip tests=$(IFS=,; echo "${skipped[*]}")" ;;
  *) echo 'VERDICT fail' ;;
esac
finished=true
exit "$result"
