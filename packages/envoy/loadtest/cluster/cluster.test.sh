#!/usr/bin/env bash
# If this test fails because it is brittle, delete it.
set -euo pipefail

cluster_test_lists_dir=$(dirname -- "${BASH_SOURCE[0]}")/..
declare -A cluster_test_list_of=()
cluster_test_parts=()
cluster_test_list_problems=()
for cluster_test_file in "$cluster_test_lists_dir"/cluster_parts*.bzl; do
  [ -f "$cluster_test_file" ] || continue
  cluster_test_name=${cluster_test_file##*/}
  mapfile -t cluster_test_vars < <(sed -n 's/^\([A-Z][A-Z0-9_]*\) = \[$/\1/p' "$cluster_test_file")
  if [ "${#cluster_test_vars[@]}" -ne 1 ]; then
    cluster_test_list_problems+=("$cluster_test_name defines ${#cluster_test_vars[@]} lists of parts: define one")
    continue
  fi
  grep -qxF "load(\":$cluster_test_name\", \"${cluster_test_vars[0]}\")" "$cluster_test_lists_dir/cluster_part_lists.bzl" &&
    grep -qxF "    ${cluster_test_vars[0]}," "$cluster_test_lists_dir/cluster_part_lists.bzl" ||
    cluster_test_list_problems+=("$cluster_test_name's ${cluster_test_vars[0]} is not in CLUSTER_PART_LISTS: load it and list it in cluster_part_lists.bzl")
  while IFS= read -r cluster_test_name_part; do
    if [ -n "${cluster_test_list_of[$cluster_test_name_part]-}" ]; then
      cluster_test_list_problems+=("part $cluster_test_name_part is in ${cluster_test_list_of[$cluster_test_name_part]} and in $cluster_test_name: list it once, in one list")
      continue
    fi
    cluster_test_list_of[$cluster_test_name_part]=$cluster_test_name
    cluster_test_parts+=("$cluster_test_name_part")
  done < <(sed -n 's/^    "\([a-z0-9-]*\)",$/\1/p' "$cluster_test_file")
done
readonly -a cluster_test_parts

membership_problems() {
  local self=${BASH_SOURCE[0]} dir file name part
  local -a files=("$self")
  local -A defined=()
  dir=$(dirname -- "$self")
  ((${#cluster_test_list_problems[@]} == 0)) || printf '%s\n' "${cluster_test_list_problems[@]}"
  ((${#cluster_test_parts[@]} > 0)) || printf 'no cluster_parts*.bzl lists a part\n'
  # shellcheck disable=SC2016 # this file's source lines, matched as written
  while IFS= read -r file; do
    files+=("$dir/$file")
  done < <(sed -n 's|^source "\$here/\([^"/]*\)"$|\1|p' "$self")
  while IFS= read -r name; do
    defined[${name//_/-}]=1
  done < <(sed -n 's/^part_\([[:alnum:]_]*\)[[:space:]]*().*/\1/p' "${files[@]}")
  for part in "${cluster_test_parts[@]}"; do
    [ -n "${defined[$part]-}" ] ||
      printf 'part %s is in %s, but no part_%s() is defined\n' "$part" "${cluster_test_list_of[$part]}" "${part//-/_}"
  done
  for part in "${!defined[@]}"; do
    [ -n "${cluster_test_list_of[$part]-}" ] ||
      printf 'part %s (part_%s) is in no list: list it in one cluster_parts*.bzl\n' "$part" "${part//-/_}"
  done
}
mapfile -t cluster_test_problems < <(membership_problems | sort)
if [ "${#cluster_test_problems[@]}" -gt 0 ]; then
  printf 'cluster.test.sh: %s\n' "${cluster_test_problems[@]}" >&2
  exit 1
fi

readonly cluster_test_part=${1-}
part_known=false
for part_name in "${cluster_test_parts[@]}"; do
  [ "$part_name" != "$cluster_test_part" ] && [ "--parts=$part_name" != "$cluster_test_part" ] || part_known=true
done
if [ "$#" -eq 1 ] && [ "$cluster_test_part" = --parts ]; then
  printf '%s\n' "${cluster_test_parts[@]}"
  exit 0
fi
if [ "$#" -eq 1 ] && [[ $cluster_test_part == --parts=* ]] && "$part_known"; then
  if [ -n "${TEST_TOTAL_SHARDS:-}" ] && [ "$TEST_TOTAL_SHARDS" != 1 ]; then
    printf 'cluster.test.sh: %s runs in %s shards: its target (BUILD.bazel) runs one part in one shard\n' "$cluster_test_part" "$TEST_TOTAL_SHARDS" >&2
    exit 1
  fi
  printf '%s\n' "${cluster_test_part#--parts=}"
  exit 0
fi
if [ "$#" -ne 1 ] || [[ $cluster_test_part == --parts=* ]] || ! "$part_known"; then
  {
    printf 'Usage: bash loadtest/cluster/cluster.test.sh <part>, or --parts=<part> to list one part\n'
    printf 'Parts, which --parts lists:\n'
    printf '%s\n' "${cluster_test_parts[@]}"
    printf '%s\n' 'Run all parts, each in its own process:' \
      'rc=0; for p in $(bash loadtest/cluster/cluster.test.sh --parts); do bash loadtest/cluster/cluster.test.sh "$p" || rc=1; done; [ "$rc" = 0 ]'
  } >&2
  exit 2
fi

part_render() (
  local here repo cluster tools helm tool out
  local -a chart
  here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
  helm=$(command -v helm) || { printf 'FAIL: render needs the pinned Helm on PATH\n' >&2; exit 1; }
  repo=$(mktemp -d "${TMPDIR:-/tmp}/cluster-render.XXXXXX")
  trap 'rm -rf -- "$repo"' EXIT
  cluster=$repo/packages/envoy/loadtest/cluster
  tools=$repo/bin
  out=$repo/nats.yaml
  mkdir -p "$cluster" "$tools" "$repo/scripts"
  cp -- "$here/../common.sh" "$cluster/.."
  cp -- "$here"/{cluster.sh,standins.sh,prewindow.sh,cilane.sh,held.sh,render-nats.sh,nats-values.yaml} "$cluster/"
  cp --no-preserve=mode -- "$here"/nats-*.tgz "$cluster/"
  chart=("$cluster"/nats-*.tgz)
  if ((${#chart[@]} != 1)) || [[ ! -f ${chart[0]} ]]; then
    printf 'FAIL: expected exactly one vendored chart in %s\n' "$cluster" >&2
    exit 1
  fi
  for tool in bash dirname mktemp cp sha256sum cut grep head sed sort tr cat mv rm; do
    ln -s "$(command -v "$tool")" "$tools/$tool"
  done
  export RENDER_FETCH_LOG=$repo/fetch.log RENDER_HELM=$helm
  cat >"$repo/scripts/fetch-ci-tool.sh" <<'EOF'
#!/bin/sh
set -eu
[ "$#" = 2 ] && [ "$1" = helm ]
printf '%s\n' "$1" >>"$RENDER_FETCH_LOG"
cp -- "$RENDER_HELM" "$2"
EOF
  chmod +x "$repo/scripts/fetch-ci-tool.sh"

  render() {
    PATH=$tools "$BASH" "$cluster/render-nats.sh" --pin-from "$here/manifests/nats.yaml" --out "$out"
  }
  fail_render() {
    printf 'FAIL: %s\n' "$1" >&2
    cat "$repo/render.log" >&2
    exit 1
  }

  printf 'changed chart\n' >>"${chart[0]}"
  if render >"$repo/render.log" 2>&1; then
    fail_render 'render accepted a changed chart'
  fi
  grep -Fq "${chart[0]} has sha256 " "$repo/render.log" &&
    grep -qE 'has sha256 [0-9a-f]{64}, not [0-9a-f]{64}; refusing it' "$repo/render.log" ||
    fail_render 'render did not diagnose the changed chart'
  [[ ! -e $RENDER_FETCH_LOG && ! -e $out && ! -e $out.tmp ]] ||
    fail_render 'render fetched Helm or wrote output before the chart check'
  cp -- "$here/${chart[0]##*/}" "${chart[0]}"

  printf '#!/bin/sh\nprintf "v0.0.0\\n"\n' >"$repo/wrong-helm"
  chmod +x "$repo/wrong-helm"
  if RENDER_HELM=$repo/wrong-helm render >"$repo/render.log" 2>&1; then
    fail_render 'render accepted the wrong fetched Helm version'
  fi
  [[ $(<"$RENDER_FETCH_LOG") == helm && ! -e $out ]] &&
    grep -qF 'gave a helm that answers v0.0.0, and HELM pins' "$repo/render.log" ||
    fail_render 'render did not diagnose the wrong fetched Helm'
  rm -- "$RENDER_FETCH_LOG"
  render >"$repo/render.log" 2>&1 || fail_render 'render using fetched Helm failed'
  [[ $(<"$RENDER_FETCH_LOG") == helm ]] && cmp -s "$here/manifests/nats.yaml" "$out" ||
    fail_render 'fetched Helm did not reproduce the NATS manifest'

  rm -- "$RENDER_FETCH_LOG" "$out"
  ln -s "$helm" "$tools/helm"
  render >"$repo/render.log" 2>&1 || fail_render 'render using Helm on PATH failed'
  [[ ! -e $RENDER_FETCH_LOG ]] && cmp -s "$here/manifests/nats.yaml" "$out" ||
    fail_render 'Helm on PATH fetched a tool or did not reproduce the NATS manifest'
  printf 'PASS: the vendored NATS chart renders offline, and a changed chart or wrong Helm is refused\n'
)

if [[ $cluster_test_part == render ]]; then
  part_render
  exit
fi

if [ ! -v CLUSTER_TEST_MARK ]; then
  export CLUSTER_TEST_MARK=$$.$EPOCHREALTIME
  reexec_bash_opts=()
  [[ $- != *x* ]] || reexec_bash_opts=(-x)
  exec bash "${reexec_bash_opts[@]}" "$0" "$@"
fi

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly cluster=$here/cluster.sh
readonly real_path=$PATH
real_sleep=$(PATH=$real_path command -v sleep)
readonly cleanup_term_seconds=10
tmp=$(mktemp -d "${TMPDIR:-/tmp}/cluster-test.XXXXXX")
readonly part_tmpdir=$tmp/scratch
mkdir -m 700 -- "$part_tmpdir"
export TMPDIR=$part_tmpdir
readonly fake=$tmp/fake bin=$tmp/bin
readonly ns=loadtest-test
readonly runner_pod=runner-7x9kq

own_steps() {
  local pid
  while read -r pid; do
    grep -qzxF -- "FAKE_DIR=$fake" "/proc/$pid/environ" 2>/dev/null || continue
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
  done < <(pgrep -f -- "$cluster step --namespace $ns ")
}

marked_processes_gone() {
  local action=$1 proc pid cmdline pending=0
  grep -lszxF -- "CLUSTER_TEST_MARK=$mark" /proc/[0-9]*/environ >"$scan" || true
  while IFS= read -r proc; do
    pid=${proc#/proc/}
    pid=${pid%/environ}
    [[ $pid != "$$" && $pid != "$check_pid" ]] || continue
    ((++pending))
    printf '%s\n' "$pid"
    if [ "$action" = term ]; then
      kill -TERM "$pid" 2>/dev/null || true
    elif [ "$action" = kill ]; then
      cmdline=$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline") || continue
      grep -qszxF -- "CLUSTER_TEST_MARK=$mark" "$proc" || continue
      if kill -KILL "$pid" 2>/dev/null; then
        printf 'cleanup: sent KILL to pid %s after %ss of TERM grace: %s\n' \
          "$pid" "$cleanup_term_seconds" "$cmdline" >&2
      fi
    fi
  done <"$scan"
  ((pending == 0))
}

cleanup() {
  local f pid
  for f in "$tmp"/root*/*/heartbeat.pid "$tmp"/root*/*/sampler.pid; do
    pid=$(cat -- "$f" 2>/dev/null) || continue
    kill -TERM -- "-$pid" 2>/dev/null || true
  done
  while read -r pid _; do
    kill -TERM -- "$pid" 2>/dev/null || true
  done < <(own_steps)
  local mark=$CLUSTER_TEST_MARK scan=$tmp/cleanup-processes check_pid=$BASHPID
  if ! marked_processes_gone term >/dev/null; then
    local action=wait now=${EPOCHREALTIME/[.,]/} deadline
    deadline=$((10#$now + cleanup_term_seconds * 1000000))
    until marked_processes_gone "$action" >/dev/null; do
      now=${EPOCHREALTIME/[.,]/}
      if ((10#$now >= deadline)); then action=kill; fi
      "$real_sleep" 0.1 || true
    done
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  if [ -f "$tmp/out" ]; then
    printf -- '--- last output:\n' >&2
    cat "$tmp/out" >&2
  fi
  exit 1
}
pass() { printf 'PASS: %s\n' "$*"; }
perm_bits() {
  local m
  m=$(stat -c %a "$1")
  ((${#m} == 4)) && m=${m#?}
  printf '%s' "$m"
}

work=$tmp
note() { printf '%s\n' "$*"; }
# shellcheck source=scripts/e2e/lib/proof-wait.sh
source "$here/../../../../scripts/e2e/lib/proof-wait.sh"
proof_guard_from_env

mkdir -p "$fake" "$bin" "$fake/stepdir"
mkfifo "$fake/sample-hold"

cat >"$bin/kubectl" <<'EOF'
#!/usr/bin/env bash
# The fake kubectl: records each call, flags one without -n <FAKE_NS>, answers from FAKE_DIR.
set -u
# A step that runs apart from its exec (copy_exec -t) is the call without that wrapper, run while its
# start is asked for. FAKE_EXEC_DROPPED=TEXT: the first step whose arguments hold TEXT loses the
# connection of its start and of its next look, each of which kubectl answers with 0 and nothing, and
# ends after one more look; an exec that holds its command itself loses its connection once. The
# command goes on, and kubectl.log holds the line "exec-ended" once it has ended.
for ((at = 1; at <= $#; at++)); do
  case ${!at} in
  loadtest-exec-start)
    id=$((at + 1)) exec_dir=$FAKE_DIR/execs/loadtest-exec-${!id}
    mkdir -p "$FAKE_DIR/execs"
    if mkdir "$exec_dir" 2>/dev/null; then
      bare=("${@:1:at-4}" "${@:at+3}")
      cat >"$exec_dir/in"
      if [ -n "${FAKE_EXEC_DROPPED:-}" ] && [[ $* == *"$FAKE_EXEC_DROPPED"* ]] && mkdir "$FAKE_DIR/exec-dropped" 2>/dev/null; then
        printf '3\n' >"$exec_dir/looks"
        (
          "$0" "${bare[@]}" <"$exec_dir/in" >"$exec_dir/out" 2>"$exec_dir/err"
          rc=$?
          while [ "$(<"$exec_dir/looks")" != 0 ]; do read -r -t 0.05 || :; done <>"$FAKE_DIR/sample-hold"
          printf 'exec-ended\n' >>"$FAKE_DIR/kubectl.log"
          printf '%s\n' "$rc" >"$exec_dir/rc"
        ) </dev/null >/dev/null 2>&1 &
        exit 0
      fi
      "$0" "${bare[@]}" <"$exec_dir/in" >"$exec_dir/out" 2>"$exec_dir/err"
      printf '%s\n' "$?" >"$exec_dir/rc"
    fi
    printf '/work/%s\n' "${exec_dir##*/}"
    exit 0
    ;;
  loadtest-exec-look)
    set -- "${@:at+1}"
    exec_dir=$FAKE_DIR/execs/${2##*/}
    case $1 in
    look)
      if [ -f "$exec_dir/rc" ]; then
        printf 'ended %s %s %s\n' "$(<"$exec_dir/rc")" "$(($(wc -c <"$exec_dir/out")))" "$(($(wc -c <"$exec_dir/err")))"
        exit 0
      fi
      looks=$(<"$exec_dir/looks")
      ((looks == 0)) || printf '%s\n' "$((looks - 1))" >"$exec_dir/looks"
      ((looks == 3)) || printf 'runs\n'
      ;;
    read) cat -- "$exec_dir/$3" ;;
    esac
    exit 0
    ;;
  esac
done
if [ -n "${FAKE_EXEC_DROPPED:-}" ] && [[ $* == *" exec "*"$FAKE_EXEC_DROPPED"* ]] && mkdir "$FAKE_DIR/exec-dropped" 2>/dev/null; then
  : >"$FAKE_DIR/exec-dropped/in"
  [[ $* != *" exec -i "* ]] || cat >"$FAKE_DIR/exec-dropped/in"
  {
    "$0" "$@" <"$FAKE_DIR/exec-dropped/in"
    printf 'exec-ended\n' >>"$FAKE_DIR/kubectl.log"
  } >/dev/null 2>&1 &
  exit 0
fi
# Production's two listeners, which run-job reads in namespaces of their own and so apart from every
# check of the copy's calls: production-reads holds one line per read. FAKE_PRODUCTION_LISTENER and
# FAKE_PRODUCTION_DISPATCH_LISTENER="CPU MEMORY": other sizes. FAKE_PRODUCTION_REFUSED: no right to read.
if [[ $* == "-n "*"-example get deployment "*listener" -o json"* ]]; then
  printf '%s\n' "$*" >>"$FAKE_DIR/production-reads"
  if [ -n "${FAKE_PRODUCTION_REFUSED:-}" ]; then
    echo 'Error from server (Forbidden): deployments.apps is forbidden' >&2
    exit 1
  fi
  size=${FAKE_PRODUCTION_LISTENER:-2 3Gi}
  [ "$5" = envoy-listener ] || size=${FAKE_PRODUCTION_DISPATCH_LISTENER:-500m 1Gi}
  jq -n --arg cpu "${size% *}" --arg memory "${size#* }" '{cpu: $cpu, memory: $memory} as $r
    | {spec: {template: {spec: {containers: [{name: "sidecar", resources: {}}, {name: "envoy-listener", resources: {requests: $r, limits: $r}}]}}}}'
  exit 0
fi
printf . >>"$FAKE_DIR/kubectl-count"
printf '%s\n' "$*" >>"$FAKE_DIR/kubectl.log"
# kubectl-calls.log: one line per call, tagged with the caller's session, so a check can pair two
# calls of one cluster.sh command whatever the run's daemons (each a session of its own, setsid)
# call in between, and whatever lines one call's arguments span. Not the process group: kube and
# kube_for run kubectl under timeout, which gives each call a process group of its own. Truncated
# to stay one short write, which the kernel appends whole.
# Read the fourth field after the command name with builtins, so each call starts no parser.
# Strip through the last ") " because the command name can itself contain ") ".
IFS= read -r stat_line <"/proc/$$/stat"
IFS=' ' read -r _ _ _ call_sid _ <<<"${stat_line##*) }"
call_args=${*//$'\n'/\\n}
printf '%s\t%s\n' "$call_sid" "${call_args:0:1000}" >>"$FAKE_DIR/kubectl-calls.log"
# FAKE_TERM_ON=TEXT: the first call whose arguments hold TEXT sends SIGTERM to the cluster.sh command
# that made it, as Kubernetes does to a Job pod it deletes: the outermost cluster.sh among the
# call's ancestors, so a call of the run's daemons (each a cluster.sh of its own session) never does.
if [ -n "${FAKE_TERM_ON:-}" ] && [[ $* == *"$FAKE_TERM_ON"* ]] && [ ! -e "$FAKE_DIR/term-sent" ]; then
  : >"$FAKE_DIR/term-sent"
  term_pid=$PPID term_target=""
  while [ "${term_pid:-0}" -gt 1 ]; do
    case $(tr '\0' ' ' <"/proc/$term_pid/cmdline" 2>/dev/null) in
      *cluster.sh\ *) term_target=$term_pid ;;
    esac
    IFS= read -r stat_line <"/proc/$term_pid/stat" || break
    IFS=' ' read -r _ term_pid _ <<<"${stat_line##*) }"
  done
  [ -z "$term_target" ] || kill -TERM "$term_target"
fi
if [ -n "${FAKE_DRIVE_LOST:-}" ] && [[ $* == *"$FAKE_DRIVE_LOST_ON"* ]] && [ ! -e "$FAKE_DIR/drive-lost" ] && [ -f "$FAKE_DIR/pods.role.drive.json" ]; then
  : >"$FAKE_DIR/drive-lost"
  if [ "$FAKE_DRIVE_LOST" = gone ]; then
    kill -KILL "$(cat "$FAKE_DIR/drive/work/logs/drive.pid")"
    rm -f "$FAKE_DIR/pods.role.drive.json"
  else
    printf '%s\n' "$FAKE_DRIVE_LOST" >"$FAKE_DIR/drive-end"
    for ((drive_naps = 0; drive_naps < 200; drive_naps++)); do
      [ ! -f "$FAKE_DIR/drive/work/logs/drive.rc" ] || break
      sleep 0.05
    done
    rm -f "$FAKE_DIR/drive-end"
  fi
fi
verb="" sel="" ctr="" prev="" has_ns=false seen=false cmd=()
for a in "$@"; do
  if $seen; then
    cmd+=("$a")
  elif [ "$a" = -- ]; then
    seen=true
  else
    [ "$prev" = -n ] && [ "$a" = "$FAKE_NS" ] && has_ns=true
    [ "$prev" = -l ] && sel=$a
    [ "$prev" = -c ] && ctr=$a
    if [ -z "$verb" ] && [ "$prev" != -n ] && [[ $a != -* ]]; then verb=$a; fi
  fi
  prev=$a
done
$has_ns || printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"
c=${cmd[*]:-}
# JSON fixtures have no NUL bytes. read reaches EOF without dropping trailing newlines.
print_json_file() {
  local json
  {
    IFS= read -r -d '' json || :
    printf '%s' "$json"
  } <"$1"
}
# credential_reader JOB DIR LOG: the job a call that carries the copy's credentials starts here
# (runner_start -c, replay_checksum) in place of loadgen: one line per file of DIR, "JOB FILE MODE
# DIR-MODE CONTENT", appended to LOG -- what the job would read, and how the runner kept it.
# DIR-MODE is the permission bits alone: a setgid, setuid or sticky digit, which a directory made
# under a setgid $TMPDIR inherits (every Legion pod's is), is dropped, so 2700 reads 700 and 2750
# still reads 750.
# shellcheck disable=SC2016 # expanded by the runner's sh
credential_reader='d=$(stat -c %a "$2"); case $d in ????) d=${d#?} ;; esac; for f in "$2"/*; do printf "%s %s %s %s %s\n" "$1" "${f##*/}" "$(stat -c %a "$f")" "$d" "$(cat "$f")"; done >>"$3"'
# flags_name_dir DIR ARG...: every -token-file, -listener-token-file, -pg-file, -key-file and
# -client-secret-file or -secret-file of the job's command ARG... names a file in DIR, the
# directory its start claims, and there is one at least: a job whose flags named another directory
# would open no file at all.
flags_name_dir() {
  local dir=$1 prev="" a n=0
  shift
  for a in "$@"; do
    case $prev in
      -token-file | -listener-token-file | -pg-file | -key-file | -client-secret-file | -secret-file)
        ((++n))
        [ "${a%/*}" = "$dir" ] || { echo "fake kubectl exec: the start claims $dir, and its job's $prev names $a" >&2; return 1; }
        ;;
    esac
    prev=$a
  done
  ((n > 0)) || { echo "fake kubectl exec: a start given credentials gives its job no -…-file flag" >&2; return 1; }
}
# The migrate step's two Jobs, migrate-probe and migrate-<deployment>, which the fake create keeps
# as FAKE_DIR/job.<name>.yaml until a delete of the Job by name removes it. job-events.log holds
# "create|poll|delete NAME LINE [END]", LINE the call's line in kubectl.log and END the end a poll
# answered ("running" while it has none), so a part orders them against the calls around them.
# An image carries envoy-dispatch migrate where FAKE_MIGRATE=carries, or where the image holds one
# of FAKE_MIGRATE_IMAGE's space-separated words; else its probe refuses migrate as an unknown
# subcommand, as an older build does. Its probe lists DISPATCH_FINAL_METRICS_LOG among its
# settings unless the image holds one of FAKE_NO_FINAL_METRICS_IMAGE's space-separated words, as
# legion-envoy-v44.1.0 does not list it. A migrate Job has no end for its first
# FAKE_MIGRATE_POLLS polls (default 0), then fails where FAKE_MIGRATE_FAIL is set (of the Jobs
# FAKE_MIGRATE_FAIL_JOBS names alone, for the reason FAKE_MIGRATE_FAIL_REASON), its command's
# output that text, or where its env sets DISPATCH_FINAL_METRICS_LOG and its image's
# probe does not list it, with `DISPATCH_FINAL_METRICS_LOG: unknown` as an older build's migrate
# step stops on it, and completes otherwise. Each Job started at 2026-12-20T09:00:00Z, and one
# that ended ended at 10:00:00Z. FAKE_MIGRATE_POD_GONE models
# restartPolicy OnFailure at the backoff limit: while the Job runs its pod waits in back-off, the
# attempt before holding that message, and once the Job has failed the Job controller has deleted
# the pod, so no pod and no log of it is left.
migrate_ended() {
  local polls=0
  [ ! -f "$FAKE_DIR/job.$1.polls" ] || polls=$(cat "$FAKE_DIR/job.$1.polls")
  ((polls > ${FAKE_MIGRATE_POLLS:-0}))
}
job_image() { awk '$1 == "image:" { print $2; exit }' "$FAKE_DIR/job.$1.yaml"; }
image_carries() {
  local word
  [ "${FAKE_MIGRATE:-}" != carries ] || return 0
  for word in ${FAKE_MIGRATE_IMAGE:-}; do
    [[ $1 != *"$word"* ]] || return 0
  done
  return 1
}
image_lists_final_metrics() {
  local word
  for word in ${FAKE_NO_FINAL_METRICS_IMAGE:-}; do
    [[ $1 != *"$word"* ]] || return 1
  done
}
migrate_fail_text() {
  if [ -n "${FAKE_MIGRATE_FAIL:-}" ] && [[ " ${FAKE_MIGRATE_FAIL_JOBS:-$1} " == *" $1 "* ]]; then
    printf '%s' "$FAKE_MIGRATE_FAIL"
  elif [ -f "$FAKE_DIR/job.$1.yaml" ] && ! image_lists_final_metrics "$(job_image "$1")" &&
    grep -q 'name: DISPATCH_FINAL_METRICS_LOG' "$FAKE_DIR/job.$1.yaml"; then
    printf '%s' 'DISPATCH_FINAL_METRICS_LOG: unknown'
  fi
}
# migrate_said NAME: runs the script of the Job NAME's container once, as the Job holds it, with a
# stand-in for envoy-dispatch that prints the Job's failure and exits 1, or prints FAKE_MIGRATE_LOG's
# file or a completion line. It keeps what the container printed, its termination message and its exit
# status in FAKE_DIR/job.NAME.said, .term and .exit. Under FAKE_MIGRATE_KILLED the container was killed
# before its command ended, so it printed its start alone and left no message.
migrate_said() {
  local at=$FAKE_DIR/job.$1 script status=0
  [ ! -e "$at.exit" ] || return 0
  mkdir -p "$at.home"
  : >"$at.term"
  migrate_fail_text "$1" >"$at.raw"
  if [ -s "$at.raw" ]; then
    echo >>"$at.raw"
    status=1
  elif [ -n "${FAKE_MIGRATE_LOG:-}" ]; then
    cat -- "$FAKE_MIGRATE_LOG" >"$at.raw"
  else
    echo 'migrate: completed release build fake' >"$at.raw"
  fi
  printf 'cat "%s"\nexit %s\n' "$at.raw" "$status" >"$at.command"
  script=$(awk '/^            - \|$/ { on = 1; next } on && !/^              / { exit } on { print substr($0, 15) }' "$at.yaml")
  script=${script//\/usr\/local\/bin\/envoy-dispatch migrate/sh $at.command}
  HOME=$at.home sh -c "${script//\/dev\/termination-log/$at.term}" >"$at.said" 2>&1 && status=0 || status=$?
  if [ -n "${FAKE_MIGRATE_KILLED:-}" ]; then
    sed -i 1q "$at.said"
    : >"$at.term"
    status=137
  fi
  echo "$status" >"$at.exit"
}
job_line() { wc -l <"$FAKE_DIR/kubectl.log"; }
case $verb in
  get)
    case "$*" in
      # FAKE_POD_WATCH_FAIL: the watch exits at once; FAKE_POD_WATCH_ERROR: it sends an ERROR event.
      *" --watch-only --output-watch-events "*)
        [ -z "${FAKE_POD_WATCH_FAIL:-}" ] || exit 1
        if [ -n "${FAKE_POD_WATCH_ERROR:-}" ]; then
          echo '{"type":"ERROR","object":{"kind":"Status","status":"Failure","reason":"Expired","code":410}}'
        else
          jq -c '.items[0] | {type:"DELETED",object:.}' "$FAKE_DIR/pods.json"
        fi
        trap 'exit 0' TERM
        while [ -d "$FAKE_DIR" ]; do read -r -t 1 || :; done <>"$FAKE_DIR/sample-hold"
        ;;
      # The API's PodList of a label selector (get --raw), with the list's resourceVersion where the
      # fake's pods.json holds one, as the API gives it and kubectl get -o json does not.
      *" get --raw /api/v1/namespaces/"*"/pods?labelSelector="*)
        jq '. + {kind: "PodList", apiVersion: "v1"}' "$FAKE_DIR/pods.json"
        ;;
      *" get job migrate-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/job.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        polls=0
        [ ! -f "$FAKE_DIR/job.$name.polls" ] || polls=$(cat "$FAKE_DIR/job.$name.polls")
        printf '%s\n' "$((polls + 1))" >"$FAKE_DIR/job.$name.polls"
        if [ "$name" = migrate-probe ]; then
          if image_carries "$(job_image "$name")"; then end=Complete; else end=Failed; fi
        elif ((polls < ${FAKE_MIGRATE_POLLS:-0})); then
          end=running
        elif [ -n "$(migrate_fail_text "$name")" ]; then
          end=Failed
        else
          end=Complete
          db=dispatch
          ! grep -qE 'dbname=dispatch_rank |RANK_DATABASE_URL' "$FAKE_DIR/job.$name.yaml" || db=dispatch_rank
          printf '%s %s\n' "$db" "$(job_image "$name")" >>"$FAKE_DIR/migrated"
        fi
        printf 'poll %s %s %s\n' "$name" "$(job_line)" "$end" >>"$FAKE_DIR/job-events.log"
        jq -n --arg n "$name" --arg e "$end" --arg r "${FAKE_MIGRATE_FAIL_REASON:-BackoffLimitExceeded}" '{metadata: {name: $n},
          status: ({startTime: "2026-12-20T09:00:00Z"}
            + (if $e == "running" then {active: 1} else {conditions: [{type: $e, status: "True", lastTransitionTime: "2026-12-20T10:00:00Z"} + (if $e == "Failed" then {reason: $r} else {} end)]} end)
            + (if $e == "Complete" then {completionTime: "2026-12-20T10:00:00Z"} else {} end))}'
        ;;
      *" get deployments,pods -l "*)
        # replay_listing's read: a table of the fake's pods with their Deployment and api columns.
        printf 'NAME READY STATUS DEPLOYMENT API\n'
        jq -r '.items[] | "pod/\(.metadata.name) 2/2 Running \(.metadata.labels["dispatch-loadtest/deployment"] // "") \(.metadata.labels["dispatch-loadtest/api"] // "")"' "$FAKE_DIR/pods.json"
        ;;
      # replay_listing's read of Service dispatch's EndpointSlices: one slice of the fake's api pods.
      # FAKE_SLICES_FORBIDDEN: the Role refuses the read, as one without the EndpointSlices rule does.
      *" get endpointslices.discovery.k8s.io -l kubernetes.io/service-name=listener -o json")
        jq -c '{items: [{endpoints: [.items[] | select(.metadata.labels["dispatch-loadtest/role"] == "listener")
          | {targetRef: {name: .metadata.name}, conditions: {ready: true, terminating: false}}]}]}' "$FAKE_DIR/pods.json"
        ;;
      *" get endpointslices.discovery.k8s.io -l kubernetes.io/service-name=dispatch "*)
        if [ -n "${FAKE_SLICES_FORBIDDEN:-}" ]; then
          echo 'Error from server (Forbidden): endpointslices.discovery.k8s.io is forbidden' >&2
          exit 1
        fi
        printf 'SLICE POD READY\n'
        jq -r '[.items[] | select(.metadata.labels["dispatch-loadtest/api"] == "true") | .metadata.name] | "dispatch-x1y2 \(join(",")) \(map("true") | join(","))"' "$FAKE_DIR/pods.json"
        ;;
      *" get pods,deployments,statefulsets,jobs -l "*" -o json")
        # disturbed_pods_json's listing of the run's pods and the objects that own them:
        # FAKE_DIR/run-objects.json where a part writes one, else the fake's pods, each of kind Pod.
        # FAKE_RUN_OBJECTS_FAIL: the listing fails as one a Role refuses a kind of does.
        if [ -n "${FAKE_RUN_OBJECTS_FAIL:-}" ]; then
          echo "Error from server (Forbidden): statefulsets.apps is forbidden: User \"system:serviceaccount:$FAKE_NS:dispatch-scratch-runner\" cannot list resource \"statefulsets\" in API group \"apps\" in the namespace \"$FAKE_NS\"" >&2
          exit 1
        fi
        if [ -f "$FAKE_DIR/run-objects.json" ]; then
          print_json_file "$FAKE_DIR/run-objects.json"
        else
          jq '.items |= map(. + {kind: "Pod"})' "$FAKE_DIR/pods.json"
        fi
        ;;
      *" get events --field-selector involvedObject.kind=Pod -o json")
        # The namespace's pod events: FAKE_DIR/events.json where a part writes one, else none.
        # FAKE_EVENTS_FAIL: the Role refuses them, as one with no rule for events does.
        if [ -n "${FAKE_EVENTS_FAIL:-}" ]; then
          echo "Error from server (Forbidden): events is forbidden: User \"system:serviceaccount:$FAKE_NS:dispatch-scratch-runner\" cannot list resource \"events\" in API group \"\" in the namespace \"$FAKE_NS\"" >&2
          exit 1
        fi
        if [ -f "$FAKE_DIR/events.json" ]; then print_json_file "$FAKE_DIR/events.json"; else echo '{"items": []}'; fi
        ;;
      # The CI lane's read of the listener's two CI settings before its switch: ENVOY_CI_VERIFY as
      # FAKE_DIR/listener-verify holds it (on, as up applies it, where there is no such file) and
      # ENVOY_GITHUB_CI_COPIES=on where FAKE_DIR/listener-copies is, as the fake's set env leaves them.
      *'get deployment listener -o jsonpath={.spec.template.spec.containers[?(@.name=="envoy-listener")].env}')
        jq -cn --arg v "$(cat "$FAKE_DIR/listener-verify" 2>/dev/null || echo on)" --argjson c "$([ -f "$FAKE_DIR/listener-copies" ] && echo true || echo false)" \
          '[{name: "ENVOY_CI_VERIFY", value: $v}] + (if $c then [{name: "ENVOY_GITHUB_CI_COPIES", value: "on"}] else [] end)'
        ;;
      # dispatch_rank_check's read of the ranking Dispatch: the last Deployment dispatch-rank applied,
      # as JSON, through the jq filter FAKE_RANK_DEPLOYMENT, a Deployment other than the render.
      *"get deployment dispatch-rank --ignore-not-found -o name") [ ! -f "$FAKE_DIR/rank-deployment" ] || echo deployment.apps/dispatch-rank ;;
      *"get deployment dispatch-rank -o json")
        chart=$FAKE_DIR/rank-chart
        mkdir -p "$chart/templates"
        printf 'apiVersion: v2\nname: rank\nversion: 0.0.0\n' >"$chart/Chart.yaml"
        printf '{{ .Files.Get "deployment.yaml" | fromYaml | toJson }}\n' >"$chart/templates/deployment.yaml"
        awk '
          function done() { if (kind && name) last = doc; doc = ""; kind = name = 0 }
          $0 == "---" { done(); next }
          { doc = doc $0 "\n" }
          $0 == "kind: Deployment" { kind = 1 }
          $0 == "  name: dispatch-rank" { name = 1 }
          END { done(); printf "%s", last }' "$FAKE_DIR/applied.yaml" >"$chart/deployment.yaml"
        [ -s "$chart/deployment.yaml" ] || { echo 'Error from server (NotFound): deployments.apps "dispatch-rank" not found' >&2; exit 1; }
        helm template rank "$chart" >"$chart/rendered" || exit 1
        grep '^{' "$chart/rendered" | jq "${FAKE_RANK_DEPLOYMENT:-.}"
        ;;
      *"get deployment dispatch-listener -o jsonpath="*ENVOY_DISPATCH_PRINCIPAL*)
        awk '$1 == "-" && $2 == "name:" && $3 == "ENVOY_DISPATCH_PRINCIPAL" { getline; print $2; exit }' "$FAKE_DIR/applied.yaml"
        ;;
      *"configmap dispatch-loadtest-lock"*)
        [ ! -f "$FAKE_DIR/lock.json" ] || print_json_file "$FAKE_DIR/lock.json"
        ;;
      # held_take_over's reads: the lock holder's pod, which has ended unless FAKE_HOLDER_PHASE says
      # otherwise, and the Secret that keeps the run's state.json.
      *"get pod test-worker-0 --ignore-not-found -o json")
        jq -n --arg u "$(jq -r '.data."holder-uid"' "$FAKE_DIR/lock.json")" --arg p "${FAKE_HOLDER_PHASE:-Failed}" \
          '{metadata: {name: "test-worker-0", uid: $u}, status: {phase: $p}}'
        ;;
      *"get volumesnapshots.snapshot.storage.k8s.io "*)
        for a in "$@"; do [ ! -f "$FAKE_DIR/snapshot.$a.json" ] || cat "$FAKE_DIR/snapshot.$a.json"; done
        ;;
      *"get job runner -o jsonpath={.status.startTime}") printf '2026-12-29T00:00:00Z' ;;
      *"get secret loadtest-run-state "*) [ ! -f "$FAKE_DIR/run-state.json" ] || cat "$FAKE_DIR/run-state.json" ;;
      # sign_in_issuer_place's read of Service stub-identity's cluster IP: FAKE_STUB_IDENTITY_IP, or
      # 10.96.0.77.
      *"get service stub-identity -o jsonpath={.spec.clusterIP}") printf '%s' "${FAKE_STUB_IDENTITY_IP-10.96.0.77}" ;;
      # runner_ended's read of the runner pod: FAKE_RUNNER_ENDED, or a pod that runs.
      *"get pod "*"-o jsonpath={.status.phase} {.status.containerStatuses[*].state.terminated.reason}") printf '%s' "${FAKE_RUNNER_ENDED-Running }" ;;
      # stub_embed_place's read of Service stub-embed's cluster IP: 10.96.0.79.
      *"get service stub-embed -o jsonpath={.spec.clusterIP}") printf '10.96.0.79' ;;
      # copy_load_state's read of Service postgres's run label: FAKE_PG_SERVICE_RUN, or the lock's
      # run, as up labels the Service it applies.
      *"get service postgres -o jsonpath={.metadata.labels.dispatch-loadtest/run}")
        if [ -n "${FAKE_PG_SERVICE_RUN+set}" ]; then
          printf '%s' "$FAKE_PG_SERVICE_RUN"
        elif [ -f "$FAKE_DIR/lock.json" ]; then
          jq -j '.data.run // ""' "$FAKE_DIR/lock.json"
        fi
        ;;
      *" get resourcequota -o json")
        if [ -n "${FAKE_QUOTA_FORBIDDEN:-}" ]; then
          echo "Error from server (Forbidden): resourcequotas is forbidden: User \"system:serviceaccount:$FAKE_NS:dispatch-scratch-runner\" cannot list resource \"resourcequotas\" in API group \"\" in the namespace \"$FAKE_NS\"" >&2
          exit 1
        fi
        if [ -n "${FAKE_QUOTA_JSON:-}" ]; then print_json_file "$FAKE_QUOTA_JSON"; else echo '{"apiVersion": "v1", "items": [], "kind": "List"}'; fi
        ;;
      *" get statefulset/nats "*" -o name")
        [ -e "$FAKE_DIR/hub-removed" ] || echo statefulset.apps/nats
        ;;
      *" get pvc -o json")
        if [ -n "${FAKE_PVCS_FILE:-}" ]; then
          cat -- "$FAKE_PVCS_FILE"
        else
          for p in ${FAKE_PVCS:-}; do echo "$p"; done | jq -R '{metadata: {name: .}, spec: {resources: {requests: {storage: "100Gi"}}}}' | jq -s '{items: .}'
        fi
        ;;
      # snapshot_end_check's read: the verbs FAKE_DIR/sweep-verbs names, or list and delete.
      *" get role dispatch-scratch-sql -o json")
        jq -n --arg v "$(cat "$FAKE_DIR/sweep-verbs" 2>/dev/null || echo list delete)" \
          '{rules: [{apiGroups: ["snapshot.storage.k8s.io"], resources: ["volumesnapshots"], verbs: ($v | split(" "))}]}'
        ;;
      *" get pvc -o name")
        if [ -n "${FAKE_PVCS_FILE:-}" ]; then
          jq -r '.items[] | "persistentvolumeclaim/\(.metadata.name)"' "$FAKE_PVCS_FILE"
        else
          for p in ${FAKE_PVCS:-}; do echo "persistentvolumeclaim/$p"; done
        fi
        ;;
      *jsonpath*)
        # Before "-o json", since "-o jsonpath" holds "-o json" as a substring.
        # get pod -l job-name=runner -o jsonpath: the runner Job's pod name(s), from the file
        # reset_fake writes (one per line); the two-pod refusal case writes two. Any other jsonpath
        # is print_resources', answered with the runner container's requests and limits.
        if [ "$sel" = job-name=runner ]; then
          [ ! -f "$FAKE_DIR/runner-pods" ] || cat -- "$FAKE_DIR/runner-pods"
        else
          printf '%s\trunner: requests {"cpu":"8"}, limits {"cpu":"8"}\n' "$(head -n1 "$FAKE_DIR/runner-pods" 2>/dev/null || echo runner)"
        fi
        ;;
      *"-o json"*)
        # A migrate Job's pod, its container ended as its script ended.
        if [[ $sel == job-name=migrate-* ]]; then
          name=${sel#job-name=}
          migrate_said "$name"
          if [ -z "${FAKE_MIGRATE_POD_GONE:-}" ]; then
            jq -n --arg n "$name-x2b7q" --arg m "$(cat "$FAKE_DIR/job.$name.term")" --argjson e "$(cat "$FAKE_DIR/job.$name.exit")" '{items: [{metadata: {name: $n},
              status: {phase: "Failed", containerStatuses: [{name: "envoy-dispatch", state: {terminated: {exitCode: $e, message: $m}}}]}}]}'
          elif migrate_ended "$name"; then
            echo '{"items": []}'
          else
            jq -n --arg n "$name-x2b7q" --arg m "$(cat "$FAKE_DIR/job.$name.term")" --argjson e "$(cat "$FAKE_DIR/job.$name.exit")" '{items: [{metadata: {name: $n},
              status: {phase: "Running", containerStatuses: [{name: "envoy-dispatch", state: {waiting: {reason: "CrashLoopBackOff"}},
                lastState: {terminated: {exitCode: $e, message: $m}}}]}}]}'
          fi
          exit 0
        fi
        if [ -n "${FAKE_SAMPLER_LOOKUP_GATE:-}" ] && [[ $sel == *dispatch-loadtest/role=* ]]; then
          printf '%s\n' "$$" >"$FAKE_SAMPLER_LOOKUP_GATE.$$.ready"
          while [ ! -e "$FAKE_SAMPLER_LOOKUP_GATE.go" ] && [ -d "$FAKE_DIR" ]; do
            read -r -t 0.1 || :
          done <>"$FAKE_DIR/sample-hold"
        fi
        file=$FAKE_DIR/pods.json
        if [[ $sel =~ dispatch-loadtest/role=([a-z-]+) ]]; then
          file=$FAKE_DIR/pods.role.${BASH_REMATCH[1]}.json
          [ -f "$file" ] || file=$FAKE_DIR/pods-empty.json
        fi
        deployment=""
        if [[ $sel =~ dispatch-loadtest/deployment=([a-z-]+) ]]; then
          deployment=${BASH_REMATCH[1]}
        fi
        replicas=""
        if [ -n "$deployment" ]; then
          while IFS= read -r line; do
            if [[ $line =~ scale\ deployment\ $deployment\ --replicas\ ([0-9]+)($|\ ) ]]; then
              replicas=${BASH_REMATCH[1]}
            fi
          done <"$FAKE_DIR/kubectl.log"
        fi
        jq --arg d "$deployment" --arg n "$replicas" '
          .metadata.resourceVersion = "" |
          if $d == "" then . else
            .items |= map(select(.metadata.labels["dispatch-loadtest/deployment"] == $d and $n != "0"))
          end' "$file"
        ;;
      # up's wait for the hub's claims (hub_claims_wait): the claim the StatefulSet makes for each
      # pod FAKE_HUB_PVCS names (space-separated; unset, every hub pod; empty, none).
      *" get pvc -l "*" -o name")
        for p in ${FAKE_HUB_PVCS-nats-0 nats-1 nats-2}; do echo "persistentvolumeclaim/nats-js-$p"; done
        ;;
      # The drive's and the restore's pods while their Jobs last (the fake create below writes
      # each, its delete removes it).
      *"-o name"*)
        if [[ $sel == *dispatch-loadtest/role=drive ]]; then
          [ ! -f "$FAKE_DIR/pods.role.drive.json" ] || echo pod/drive-x7k2p
        elif [[ $sel == *dispatch-loadtest/role=restore ]]; then
          [ ! -f "$FAKE_DIR/pods.role.restore.json" ] || echo pod/restore-q8x4m
        fi
        ;;
      *"-o wide"*) printf 'NAME     READY   STATUS\n%s   1/1     Running\n' "$(head -n1 "$FAKE_DIR/runner-pods" 2>/dev/null || echo runner)" ;;
      *) echo "No resources found in $FAKE_NS namespace." >&2 ;;
    esac
    ;;
  create)
    input=$(cat)
    if grep -q dispatch-loadtest-lock <<<"$input"; then
      if [ -f "$FAKE_DIR/lock.json" ]; then
        echo 'Error from server (AlreadyExists): configmaps "dispatch-loadtest-lock" already exists' >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$FAKE_DIR/lock.json"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: drive$' <<<"$input"; then
      # The drive's Job (manifests/drive.yaml), told from the runner's, which is a Job too, by its
      # role label: kept in created.yaml, and its one pod, drive-x7k2p, running until the Job is
      # deleted. AlreadyExists when a previous drive Job was left behind. drive-job.log holds
      # "create LINE SECONDS": the call's line in kubectl.log and its epoch second, with its
      # fraction.
      if [ -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo 'Error from server (AlreadyExists): jobs.batch "drive" already exists' >&2
        exit 1
      fi
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      jq -n '{items: [{metadata: {name: "drive-x7k2p", labels: {"dispatch-loadtest/role": "drive"}},
        spec: {nodeName: "node-2", containers: [{name: "drive", image: "example.io/x@sha256:00", resources: {}}]},
        status: {phase: "Running", containerStatuses: [{name: "drive", restartCount: 0, lastState: {}}]}}]}' >"$FAKE_DIR/pods.role.drive.json"
      printf 'create %s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "$EPOCHREALTIME" >>"$FAKE_DIR/drive-job.log"
      rm -f "$FAKE_DIR/drive-lost"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: restore$' <<<"$input"; then
      # The restore Job (manifests/restore.yaml): kept in created.yaml, and its one pod,
      # restore-q8x4m, running until the Job is deleted, unless FAKE_RESTORE_NO_POD leaves it
      # pending. restore-job.log holds "create LINE", the call's line in kubectl.log.
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      [ -n "${FAKE_RESTORE_NO_POD:-}" ] ||
        jq -n '{items: [{metadata: {name: "restore-q8x4m", labels: {"dispatch-loadtest/role": "restore"}},
          spec: {nodeName: "node-3", containers: [{name: "restore", image: "example.io/x@sha256:00", resources: {}}]},
          status: {phase: "Running", containerStatuses: [{name: "restore", restartCount: 0, lastState: {}}]}}]}' >"$FAKE_DIR/pods.role.restore.json"
      printf 'create %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/restore-job.log"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: migrate(-probe)?$' <<<"$input"; then
      # The migrate step's Jobs (manifests/migrate-probe.yaml, dispatch-migrate.yaml), kept by name;
      # AlreadyExists while an earlier one of the name is left.
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      if [ -f "$FAKE_DIR/job.$name.yaml" ]; then
        echo "Error from server (AlreadyExists): jobs.batch \"$name\" already exists" >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$FAKE_DIR/job.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/jobs.yaml"
      rm -rf -- "$FAKE_DIR/job.$name".{polls,home,exit}
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      [ "$name" != migrate-dispatch ] || : >"$FAKE_DIR/seed-migrated"
    elif jq -e '.kind == "VolumeSnapshot"' <<<"$input" >/dev/null 2>&1; then
      # cluster.sh snapshot's object: taken and ready at once, of a 20Gi disk.
      jq '. + {status: {creationTime: "2026-12-29T03:00:00Z", readyToUse: true, restoreSize: "20Gi"}}' <<<"$input" >"$FAKE_DIR/snapshot.$(jq -r .metadata.name <<<"$input").json"
      printf '%s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >"$FAKE_DIR/snapshot-created"
    elif jq -e '.kind == "Pod" and .metadata.name == "ci-backfill"' <<<"$input" >/dev/null 2>&1; then
      # The CI lane's backfill pod (cilane.sh ci_backfill_pod_start): kept in ci-backfill-pod.json
      # and running under its role label until a delete of it by name; ci-backfill-pod.log holds
      # "create LINE" and "delete LINE", LINE the call's line in kubectl.log.
      printf '%s\n' "$input" >"$FAKE_DIR/ci-backfill-pod.json"
      jq '{items: [{metadata, spec: (.spec + {nodeName: "node-4"}),
        status: {phase: "Running", containerStatuses: [{name: "envoy-dispatch", restartCount: 0, lastState: {}}]}}]}' <<<"$input" >"$FAKE_DIR/pods.role.ci-backfill.json"
      printf 'create %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/ci-backfill-pod.log"
    else
      # Every other create is the runner Job's (apply_manifest runner.yaml create -f -), kept as an
      # apply's render is kept in applied.yaml.
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
    fi
    ;;
  apply)
    input=$(cat)
    printf '%s\n' "$input" >>"$FAKE_DIR/applied.yaml"
    printf -- '---\n' >>"$FAKE_DIR/applied.yaml"
    if [[ $input == \{* ]]; then
      objects=$(jq -r '[if .kind == "List" then .items[] else . end | "\(.kind)/\(.metadata.name)"] | join(" ")' <<<"$input")
    else
      objects=$(awk '
        function emit() { if (kind && name) { printf "%s%s/%s", sep, kind, name; sep = " " } }
        /^---$/ { emit(); kind = name = ""; metadata = 0; next }
        /^kind: / { kind = $2 }
        /^metadata:$/ { metadata = 1; next }
        metadata && /^  name: / { name = $2 }
        /^[^[:space:]#]/ { metadata = 0 }
        END { emit(); print "" }' <<<"$input")
    fi
    [ "$objects" != Secret/loadtest-run-state ] || printf '%s\n' "$input" >"$FAKE_DIR/run-state.json"
    if [[ " $objects " == *" StatefulSet/nats "* ]]; then
      rm -f -- "$FAKE_DIR/hub-removed"
      if [ -n "${FAKE_PVCS_FILE:-}" ]; then
        jq --arg s "$(awk '$1 == "storage:" { print $2; exit }' <<<"$input")" \
          '.items |= map(select(.metadata.name | startswith("nats-js-") | not))
            + [range(3) | {metadata: {name: "nats-js-nats-\(.)"}, spec: {resources: {requests: {storage: $s}}}}]' \
          "$FAKE_PVCS_FILE" >"$FAKE_PVCS_FILE.new" && mv -- "$FAKE_PVCS_FILE.new" "$FAKE_PVCS_FILE"
      fi
    fi
    [[ " $objects " != *" StatefulSet/postgres "* ]] || rm -f -- "$FAKE_DIR/pg-old-log"
    printf '%s\n' "$objects" >>"$FAKE_DIR/applies-ok.log"
    ;;
  patch)
    [[ " $* " == *" patch configmap dispatch-loadtest-lock --type json -p "* ]] || exit 0
    jq --argjson p "${*: -1}" 'reduce $p[] as $o (.; ($o.path | ltrimstr("/") | split("/")) as $at
      | if $o.op == "test" then (if getpath($at) == $o.value then . else error("the test of \($o.path) failed") end) else setpath($at; $o.value) end)' \
      "$FAKE_DIR/lock.json" >"$FAKE_DIR/lock.json.new" || exit 1
    mv -- "$FAKE_DIR/lock.json.new" "$FAKE_DIR/lock.json"
    ;;
  auth) echo "${FAKE_SNAPSHOT_RIGHT:-yes}" ;;
  delete)
    kind="" before=""
    for word in "${@:3}"; do
      case $before,$word in
        -l,* | *,delete | *,-*) ;;
        *,*/*) printf '%s\n' "$word" ;;
        *) if [ -z "$kind" ]; then kind=$word; else printf '%s/%s\n' "$kind" "$word"; fi ;;
      esac
      before=$word
    done >>"$FAKE_DIR/deleted"
    if [[ " $* " == *" delete volumesnapshots.snapshot.storage.k8s.io "* ]]; then
      rm -f -- "$FAKE_DIR/snapshot.${*: -1}.json"
      exit 0
    fi
    if [[ " $* " == *" delete statefulset/nats "* ]]; then
      : >"$FAKE_DIR/hub-removed"
      if [ -n "${FAKE_ACTIVE_CLIENT_PID:-}" ] && kill -0 "$FAKE_ACTIVE_CLIENT_PID" 2>/dev/null; then
        echo "a window client still runs while NATS is deleted" >&2
        exit 1
      fi
      [ -z "${FAKE_PVCS_FILE:-}" ] ||
        { jq '.items |= map(select(.metadata.name | startswith("nats-js-") | not))' "$FAKE_PVCS_FILE" >"$FAKE_PVCS_FILE.new" && mv -- "$FAKE_PVCS_FILE.new" "$FAKE_PVCS_FILE"; }
      exit 0
    fi
    if [[ " $* " == *" delete pod ci-backfill "* ]]; then
      if [ -f "$FAKE_DIR/pods.role.ci-backfill.json" ]; then
        rm -f "$FAKE_DIR/pods.role.ci-backfill.json"
        printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/ci-backfill-pod.log"
      fi
      exit 0
    fi
    if [[ " $* " == *" delete job migrate-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      if [ -f "$FAKE_DIR/job.$name.yaml" ]; then
        rm -rf -- "$FAKE_DIR/job.$name".*
        printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      fi
      exit 0
    fi
    # The drive's Job, by the run's and the role's labels: its pod goes with it, and drive-job.log
    # holds "delete LINE" as it holds the create.
    if [[ $sel == *,dispatch-loadtest/role=drive ]]; then
      rm -f "$FAKE_DIR/pods.role.drive.json"
      printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/drive-job.log"
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=restore && " $* " == *" delete pvc "* ]]; then
      printf 'delete-claim %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/restore-job.log"
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=restore ]]; then
      rm -f "$FAKE_DIR/pods.role.restore.json"
      printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/restore-job.log"
      exit 0
    fi
    # FAKE_KILL_REMOVES: a pod deleted by name (replay-mix --kill-at) is gone from every listing
    # after it, as a pod no Deployment replaces is.
    if [ -n "${FAKE_KILL_REMOVES:-}" ] && [ -z "$sel" ] && [[ " $* " == *" delete pod "* ]]; then
      pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "pod") { print $(i + 1); exit } }' <<<"$*")
      for f in "$FAKE_DIR"/pods.json "$FAKE_DIR"/pods.role.*.json; do
        jq --arg p "$pod" '.items |= map(select(.metadata.name != $p))' "$f" >"$f.new" && mv -- "$f.new" "$f"
      done
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=dispatch ]]; then
      printf 'delete-dispatch %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/dispatch-delete.log"
      exit 0
    fi
    run=${sel#dispatch-loadtest/run=}
    if [ -f "$FAKE_DIR/lock.json" ] && [ "$(jq -r .data.run "$FAKE_DIR/lock.json")" = "$run" ]; then
      rm -f "$FAKE_DIR/lock.json"
    fi
    ;;
  exec)
    # FAKE_RUNNER_EXEC_FAIL=FILE: once FILE exists, every exec into the runner pod fails the way
    # kubectl answers an exec into a pod that has gone -- the reads of a job's .rc and .log and
    # the kill by its recorded pid alike, so nothing of that pod can be read or killed any more.
    if [ -n "${FAKE_RUNNER_EXEC_FAIL:-}" ] && [ -f "$FAKE_RUNNER_EXEC_FAIL" ] && [ "$ctr" = runner ]; then
      echo 'error: cannot exec into a container in a completed pod; current phase is Failed' >&2
      exit 1
    fi
    if [ "${cmd[0]:-}" = /work/loadgen ] && [ "${cmd[1]:-}" = phase-probe ]; then
      if [ "${cmd[4]:-}" = -record ]; then
        legion_receipts=${FAKE_LEGION_RECEIPTS:-}
        [ -n "$legion_receipts" ] || legion_receipts='{"phase_receipts":{"domain":"legion","attempts":[]},"attempts":0}'
        printf '%s\n' "$legion_receipts"
        exit 0
      fi
      while IFS= read -r _; do
        printf '%s\n' "${FAKE_PHASE_EVENTS:-0}"
      done
      exit 0
    fi
    # The drive's pod, drive-x7k2p: its sampling stream gives one block of the drive's container
    # (memory.max 8Gi) and then stays open; every other exec runs here as it would there, with each
    # /work of its arguments mapped to FAKE_DIR/drive/work, which the fake cp fills. So the start
    # runs cluster.sh's own script on its standard input, and the job it starts is the run's fake
    # loadgen open-docs, whose pid, log and exit status files are the ones cluster.sh then reads and
    # signals.
    drive_re=' exec (-i )?(drive-[a-z0-9]+) -c '
    if [[ " $* " =~ $drive_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      case $c in
        "sh -c u=; [ ! -r /proc/uptime ]"*)
          printf 'usage_usec 2000000\nthrottled_usec 0\ncpu_max 400000 100000\nmemory_current 1073741824\ninactive_file 4096\nmemory_max 8589934592\nend\n'
          while [ -d "$FAKE_DIR" ]; do
            read -r -t 1 || :
          done <>"$FAKE_DIR/sample-hold"
          exit 0
          ;;
      esac
      mkdir -p "$FAKE_DIR/drive/work"
      "${cmd[@]//\/work/$FAKE_DIR/drive/work}"
      exit $?
    fi
    # The restore's pod, restore-q8x4m: the one exec is loadgen restore with the copy's DSN on its
    # standard input. The fake records the command (restore-runs) and that input (restore-stdin)
    # in place of loadgen. FAKE_RESTORE=refuse answers as loadgen refuses a changed part, naming it;
    # =analyze-fails loads the dump and fails after it (restore-loaded, which the runner's job
    # restore-finish turns into restore-source); otherwise it records the source as loadgen does (restore-source, which the fake psql reads),
    # its snapshot FAKE_RESTORE_SNAPSHOT or 2026-12-19T03:00:00.123456Z, its restore's start
    # 2026-12-19T10:00:00Z, the dump's server version 18.7 (Ubuntu 18.7-1.pgdg24.04+1) and the
    # copy's 18.7 (Debian 18.7-1.pgdg13+5).
    restore_re=' exec (-i )?(restore-[a-z0-9]+) -c '
    if [[ " $* " =~ $restore_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.restore.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/restore-runs"
      cat >"$FAKE_DIR/restore-stdin"
      if [ "${FAKE_RESTORE:-}" = refuse ]; then
        echo 'restore: part masked-post-data.sql: sha256 1111 differs from the manifest'"'"'s 2222; nothing was loaded' >&2
        exit 1
      fi
      restored=$FAKE_DIR/restore-source
      [ "${FAKE_RESTORE:-}" != analyze-fails ] || restored=$FAKE_DIR/restore-loaded
      jq -cn --arg s "${FAKE_RESTORE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" --arg p "${cmd[5]:-}" \
        '{kind: "dump", snapshot_time: $s, build_started_at: "2026-12-19T10:00:00Z", dump_prefix: $p, manifest_sha256: "abcd", release_last_migration: "20261217112819",
          dump_server_version: "18.7 (Ubuntu 18.7-1.pgdg24.04+1)", copy_server_version: "18.7 (Debian 18.7-1.pgdg13+5)",
          stages: [{name: "stage-copy", started_at: "2026-12-19T10:00:05Z", ended_at: "2026-12-19T10:20:05Z", bytes: 205084464128},
            {name: "checksum", started_at: "2026-12-19T10:20:05Z", ended_at: "2026-12-19T10:28:05Z", bytes: 205084464128},
            {name: "load", started_at: "2026-12-19T10:28:05Z", ended_at: "2026-12-19T12:28:05Z", bytes: 205084464128}]}' >"$restored"
      if [ "${FAKE_RESTORE:-}" = analyze-fails ]; then
        echo 'restore: analyze the restored database: ERROR: canceling statement due to statement timeout' >&2
        exit 1
      fi
      echo "restore: restored the dump; the copy's source: $(cat "$FAKE_DIR/restore-source")"
      exit 0
    fi
    # FAKE_EXEC_RAW=TEXT: an exec whose command holds TEXT fails as a statement of psql, or of loadgen's
    # driver, does: with a row on its output and an error that quotes one.
    if [ -n "${FAKE_EXEC_RAW:-}" ] && [[ $c == *"$FAKE_EXEC_RAW"* ]]; then
      echo 'PRIVATE-5be1 row'
      if [[ $c == *VERBOSITY=verbose* ]]; then echo 'ERROR:  23505: duplicate key'; else echo 'ERROR: duplicate key (SQLSTATE 23505)'; fi >&2
      echo 'DETAIL:  Key (title)=(PRIVATE-5be1) already exists.' >&2
      exit 3
    fi
    case $c in
      'sh -c kill -QUIT 1')
        pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "exec") { print $(i + 1); exit } }' <<<"$*")
        printf '%s\n' "$pod" >>"$FAKE_DIR/quits"
        for f in "$FAKE_DIR/pods.json" "$FAKE_DIR/pods.role.dispatch.json"; do
          jq --arg p "$pod" '(.items[] | select(.metadata.name == $p) | .status.containerStatuses[] | select(.name == "envoy-dispatch") | .restartCount) += 1' "$f" >"$f.$$" &&
            mv -f -- "$f.$$" "$f"
        done
        ;;
      'date +%s%N')
        date +%s%N
        ;;
      'rm -f -- /work/phase-run.sock /work/phase-run.sock.final' | 'rm -f -- /work/phase-webhooks.sock /work/phase-webhooks.sock.final')
        ;;
      "/usr/local/bin/envoy-dispatch ci-lane "*)
        [ -f "$FAKE_DIR/ci-lane" ] || printf '%s\n' "${FAKE_CI_LANE:-f|0|none|f}" >"$FAKE_DIR/ci-lane"
        IFS='|' read -r _ lane_gen lane_op lane_runs <"$FAKE_DIR/ci-lane"
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "${cmd[*]:1}" >>"$FAKE_DIR/ci-lane-calls"
        [ "${cmd[2]}" != activate ] || cat >"$FAKE_DIR/ci-lane-evidence"
        if [ "${cmd[2]}" = "${FAKE_CI_LANE_FAIL:-}" ]; then
          echo "ci-lane: ${cmd[2]} generation ${cmd[4]} id \"${cmd[6]:-}\" digest 0a1b: the CI intake parked it (reason lane_control): fake refusal" >&2
          exit 3
        fi
        case ${cmd[2]} in
          suspend | activate)
            printf 'f|%s|%s|%s\n' "${cmd[4]}" "${cmd[2]}" "$lane_runs" >"$FAKE_DIR/ci-lane"
            printf '%s\n' "${cmd[6]}" >"$FAKE_DIR/ci-lane-id"
            echo "ci-lane: ${cmd[2]} generation ${cmd[4]} id \"${cmd[6]}\" digest 0a1b: applied"
            ;;
          serve)
            printf '%s|%s|%s|%s\n' "${FAKE_CI_LANE_SERVE_READS:-t}" "$lane_gen" "$lane_op" "$lane_runs" >"$FAKE_DIR/ci-lane"
            echo "ci-lane: serving stored CI evidence from activation ${cmd[4]}"
            ;;
        esac
        ;;
      'sh -c b=$1; shift; '*)
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "${cmd[*]:4}" >>"$FAKE_DIR/ci-backfill-runs"
        sed -i "s/|[tf]\$/|${FAKE_CI_LANE_BACKFILL_RUNS:-t}/" "$FAKE_DIR/ci-lane"
        ;;
      'sh -c cat "$1.rc" '*)
        if [ -f "$FAKE_DIR/ci-backfill-polled" ]; then
          echo "${FAKE_CI_BACKFILL_RC:-0} 2026-12-24T10:02:30Z"
        else
          : >"$FAKE_DIR/ci-backfill-polled"
          echo running
        fi
        ;;
      # The backfill's log: the spacing line envoy-dispatch ci-backfill prints where its command
      # carried DISPATCH_TEST_HOOKS=1 and DISPATCH_TEST_CI_BACKFILL_SPACING (as ci-backfill-runs
      # recorded it), then its lines.
      "cat /home/envoy/ci-backfill-"*.log)
        backfill_run=$(tail -n 1 "$FAKE_DIR/ci-backfill-runs")
        backfill_spacing=$(grep -o 'DISPATCH_TEST_CI_BACKFILL_SPACING=[^ ]*' <<<"$backfill_run" || true)
        if [[ " $backfill_run " == *" DISPATCH_TEST_HOOKS=1 "* ]] && [ -n "$backfill_spacing" ]; then
          echo "ci-backfill: DISPATCH_TEST_CI_BACKFILL_SPACING: each installation's calls go at least ${backfill_spacing#*=} apart, in place of 1s"
        fi
        echo 'ci-backfill: head whole before read: acme/widgets 1111111111111111111111111111111111111111'
        echo 'ci-backfill: started 2026-12-24T09:12:00Z, last call 2026-12-24T10:02:00Z, 1300 heads listed, 1234 heads read, 1 heads whole before read, 0 heads covered after the activation, 0 open heads still held, 5678 objects published, 4321 GitHub calls, 0 heads still not whole, 3 heads whose only gaps are suites running now, 12 heads GitHub holds no CI for, 0 status contexts the list did not reach, 0 heads whose status list stopped at 10 pages; window every hour; acme: reading 0, limit 15000, allowance 6000'
        ;;
      # The GitHub fake's own routes, sent from a Dispatch pod (github-fake-admin records each with
      # the kubectl.log line it came on): POST /_githubfake/ci-made answers the moment it stamps
      # the heads' CI as made; PUT /_githubfake/limits answers the core limit its body asks for,
      # refused (curl's 22) under FAKE_GITHUB_FAKE_LIMITS_FAIL; DELETE answers production's.
      *"curl -fsS --max-time 30 -X "*" http://github-fake.$FAKE_NS.svc:9022/_githubfake/"*)
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "${cmd[*]:5}" >>"$FAKE_DIR/github-fake-admin"
        case "${cmd[5]} ${cmd[-1]##*:9022}" in
          "POST /_githubfake/ci-made") echo '{"made_at":"2026-12-24T09:11:00Z"}' ;;
          "PUT /_githubfake/limits")
            if [ -n "${FAKE_GITHUB_FAKE_LIMITS_FAIL:-}" ]; then
              echo 'curl: (22) The requested URL returned error: 400' >&2
              exit 22
            fi
            jq -c '{core, graphql: 12500}' <<<"${cmd[-2]}"
            ;;
          "DELETE /_githubfake/limits") echo '{"core":15000,"graphql":12500}' ;;
          *)
            echo 'curl: (22) The requested URL returned error: 405' >&2
            exit 22
            ;;
        esac
        ;;
      # What each stand-in served (stand_in_served, STAND_IN_SERVED_ROUTE), read from a Dispatch
      # pod: each key the stand-in at that host serves, 10 answers more at each read of that host
      # (FAKE_DIR/served-<host> counts them), and, more at each read, FAKE_SERVED_REFUSED refusals
      # for the file store's, FAKE_SERVED_ABANDONED abandoned calls for the answerer's and
      # FAKE_SERVED_FAILED_PUBLISHES failed publishes for the Legion daemons'; a host
      # FAKE_SERVED_DOWN names is not reached, and one FAKE_SERVED_NO_ABANDONED names answers no
      # abandoned count.
      *"curl -fsS"*"/loadgen/served")
        served_host=${cmd[-1]#*://}
        served_host=${served_host%%[.:]*}
        if [[ " ${FAKE_SERVED_DOWN:-} " == *" $served_host "* ]]; then
          echo "curl: (7) Failed to connect to $served_host" >&2
          exit 7
        fi
        served_n=0
        [ ! -f "$FAKE_DIR/served-$served_host" ] || served_n=$(cat "$FAKE_DIR/served-$served_host")
        served_n=$((served_n + 1))
        echo "$served_n" >"$FAKE_DIR/served-$served_host"
        case $served_host in
          stub-chat) served_keys='chat model_gateway' ;;
          stub-merge-window) served_keys=merge_window ;;
          stub-identity) served_keys=identity ;;
          stub-broker) served_keys=secrets_broker ;;
          stub-embed) served_keys='embed embed_documents' ;;
          stub-legion) served_keys=legion ;;
          storage) served_keys=file_store ;;
          session-list) served_keys=session_list ;;
          *) served_keys=unknown ;;
        esac
        no_abandoned=false
        [[ " ${FAKE_SERVED_NO_ABANDONED:-} " != *" $served_host "* ]] || no_abandoned=true
        jq -cn --arg keys "$served_keys" --argjson n "$served_n" --argjson r "${FAKE_SERVED_REFUSED:-0}" \
          --argjson ab "${FAKE_SERVED_ABANDONED:-0}" --argjson fp "${FAKE_SERVED_FAILED_PUBLISHES:-0}" --argjson none "$no_abandoned" \
          '[$keys | split(" ")[] | {(.): ({alive: true, answered: (10 * $n), refused: (if . == "file_store" then $r * $n else 0 end),
            abandoned: (if . == "chat" then $ab * $n else 0 end), failed_publishes: (if . == "legion" then $fp * $n else 0 end)}
            | if $none then del(.abandoned) else . end)}] | add'
        ;;
      # The Legion daemons' stand-in told what to publish (stub_legion_publishing), from a Dispatch
      # pod: each mode recorded in legion-publishing, with the kubectl.log line it was sent at; the
      # stand-in refuses a mode that begins with FAKE_LEGION_PUBLISHING_FAIL, as it answers 400.
      *"curl -fsS -X POST"*"/loadgen/publishing?mode="*)
        publishing_mode=${cmd[-1]#*\?mode=}
        printf '%s %s\n' "$publishing_mode" "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/legion-publishing"
        if [ -n "${FAKE_LEGION_PUBLISHING_FAIL:-}" ] && [[ $publishing_mode == "$FAKE_LEGION_PUBLISHING_FAIL"* ]]; then
          echo 'curl: (22) The requested URL returned error: 400' >&2
          exit 22
        fi
        echo "{\"mode\": \"${publishing_mode%%&*}\"}"
        ;;
      # The copy's record in the runner, which replay-mix reads the copy's multiple and source from:
      # FAKE_COPY_MULTIPLE, 10 unless set, and FAKE_COPY_SOURCE, a dump's copy unless set.
      "cat /work/copy/copy.json") jq -cn --argjson m "${FAKE_COPY_MULTIPLE:-10}" --arg k "${FAKE_COPY_SOURCE:-dump}" --arg r "${FAKE_COPY_READY_AT:-}" \
        '{schema: 1, copy_id: "cp-fake-1", multiple: $m, source: {kind: $k}} + (if $r == "" then {} else {ready_at: $r} end)' ;;
      # loadgen legion-settings in the runner (stub_legion_start), which names the Legion stand-in in
      # each project's setting as a signed-in person: each run recorded in legion-settings-runs; it
      # fails, as a refused setting does, where FAKE_LEGION_SETTINGS_FAIL is set.
      *"/work/loadgen legion-settings "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/legion-settings-runs"
        if [ -n "${FAKE_LEGION_SETTINGS_FAIL:-}" ]; then
          echo 'loadgen legion-settings: naming the stand-in in LGB'"'"'s Legion setting answered 403' >&2
          exit 1
        fi
        ;;
      # loadgen delivery-settings in the runner (delivery_settings_give), which gives a copy that
      # holds no delivery settings agent-infra's through Dispatch's own route: each run recorded in
      # delivery-settings-runs; it fails, as a PUT the route refuses does, where
      # FAKE_DELIVERY_SETTINGS_FAIL is set.
      *"/work/loadgen delivery-settings "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/delivery-settings-runs"
        if [ -n "${FAKE_DELIVERY_SETTINGS_FAIL:-}" ]; then
          echo 'loadgen delivery-settings: PUT /api/v1/settings/delivery refused the delivery settings of theorem-labs/agent-infra: 409 {"code":"DELIVERY_SETTINGS_ACCESS"}' >&2
          exit 1
        fi
        echo 'delivery-settings: the copy held no delivery settings: gave those of theorem-labs/agent-infra' >&2
        ;;
      # The file store's stand-in's certificate, which it writes once it holds its port.
      "cat /work/stub-file-store/cert.pem") printf -- '-----BEGIN CERTIFICATE-----\nc3RvcmU=\n-----END CERTIFICATE-----\n' ;;
      # The copy target guard (copy_guard): the runner's sh composes the DSN of DSN_DBNAME and runs
      # loadgen copy -check-target. The fake answers it in place of loadgen. FAKE_GUARD=broker
      # refuses the guard on dispatch, FAKE_RANK_GUARD=broker the one on the ranking copy
      # (DSN_DBNAME=dispatch_rank), naming broker as the guard refuses a database that still holds
      # it; any other value passes. Each call is recorded so a part sees it ran.
      *"copy -check-target"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/guard-runs"
        guard_kind=${FAKE_GUARD:-pass}
        [[ $c != *DSN_DBNAME=dispatch_rank* ]] || guard_kind=${FAKE_RANK_GUARD:-pass}
        if [ "$guard_kind" = broker ]; then
          echo 'loadgen copy: refusing Cloud SQL clone: database "broker" still exists (INFRA-7289 deletes every database but dispatch and the system ones before the copy)' >&2
          exit 1
        fi
        exit 0
        ;;
      *"/work/loadgen copy -probe-visibility "*)
        probe_v=${c##*-probe-visibility }
        probe_v=${probe_v%% *}
        if [ -n "${FAKE_NO_PROBE_PROJECTS:-}" ]; then
          echo 'loadgen copy: the copy holds 0 of its probe projects PROBEA and PROBEB, so neither was changed' >&2
          exit 1
        fi
        printf '%s\n' "$probe_v" >"$FAKE_DIR/probe-visibility"
        echo "PROBEA is $probe_v, PROBEB is $probe_v"
        ;;
      *"/work/loadgen copy -check-visibility "*)
        probe_v=public private_held=""
        [ ! -f "$FAKE_DIR/probe-visibility" ] || probe_v=$(<"$FAKE_DIR/probe-visibility")
        if [[ $c == *"-check-visibility private "* ]]; then
          [ "$probe_v" = private ] || { echo 'loadgen copy: the copy does not hold PROBEA, PROBEB as private' >&2; exit 1; }
          exit 0
        fi
        [ "$probe_v" = public ] || private_held="PROBEA, PROBEB"
        private_held+=${FAKE_PRIVATE_PROJECT:+${private_held:+, }$FAKE_PRIVATE_PROJECT}
        [ -z "$private_held" ] || { echo "loadgen copy: the copy holds what production does not (private projects: $private_held)" >&2; exit 1; }
        ;;
      # start --reuse-copy's completeness check (reuse_check_complete): loadgen copy -check-complete
      # reads the clone's public.loadtest_copy_progress and exits 0 only when its -copy-id is a
      # complete copy. The fake answers it in place of loadgen, recording the call with its copy-id.
      # FAKE_REUSE=foreign refuses (the copy-id is not the clone's complete copy); any other value
      # passes.
      *"copy -check-complete"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/reuse-checks"
        if [ "${FAKE_REUSE:-pass}" = foreign ]; then
          echo 'loadgen copy: copy-id is not a complete copy in public.loadtest_copy_progress (a foreign or unfinished copy)' >&2
          exit 1
        fi
        if [ -n "${FAKE_SCRUB_PROJECTS:-}" ]; then
          if [[ $c != *'-private-projects "$2"'* ]] ||
            [ "$(tr ',' '\n' <<<"${cmd[-1]}" | sort -u)" != "$(tr ',' '\n' <<<"$FAKE_SCRUB_PROJECTS" | sort -u)" ]; then
            echo 'loadgen copy: copy was scrubbed with other -private-projects; restore the dump afresh' >&2
            exit 1
          fi
        fi
        if [ "${FAKE_SCRUB_RULES_CHANGED:-}" = 1 ]; then
          echo 'loadgen copy: copy was scrubbed with other privacy rules; restore the dump afresh' >&2
          exit 1
        fi
        exit 0
        ;;
      # The wait before a replay's window (replay_tree_fill_wait): loadgen tree-fill reads whether the
      # copy's display tree fill is done. Each read is recorded in tree-fill-reads. FAKE_DIR/tree-fill
      # holds the answers in turn, its last repeated; without it the fill of version 10 is done. The
      # read numbered FAKE_TREE_FILL_LINE_AT appends the fill's finished line to each Dispatch pod's log.
      *"/work/loadgen tree-fill"*)
        echo read >>"$FAKE_DIR/tree-fill-reads"
        reads=$(wc -l <"$FAKE_DIR/tree-fill-reads")
        if [ "$reads" = "${FAKE_TREE_FILL_LINE_AT:-}" ]; then
          for p in $(jq -r '.items[].metadata.name' "$FAKE_DIR/pods.role.dispatch.json"); do
            printf '2027-01-15T09:00:00.000000000Z time=2027-01-15T09:00:00.000Z level=INFO msg="dispatch: display tree fill" version=10 rows=9000 texts=9000 batches=9 finished=true seconds=1800 rested_seconds=1\n' >>"$FAKE_DIR/podlog.$p"
          done
        fi
        if [ -s "$FAKE_DIR/tree-fill" ]; then
          answers=$(wc -l <"$FAKE_DIR/tree-fill")
          sed -n "$((reads < answers ? reads : answers))p" "$FAKE_DIR/tree-fill"
        else
          echo '{"version":10,"done":true}'
        fi
        ;;
      # replay-mix: loadgen fleet-peers reads the copy's server_processes for fleet.json. The fake
      # records the call; its script composes the DSN but carries no credential on a command line.
      *"/work/loadgen fleet-peers"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/fleet-peers-runs"
        ;;
      # The CI lane's read (cilane.sh ci_lane_read): loadgen ci-lane through the copy target guard,
      # answered from FAKE_DIR/ci-lane, each read recorded in ci-lane-reads and ci-lane-guarded.
      # FAKE_CI_LANE_VIEW=f answers a build with no ci_lane_serving; FAKE_CI_LANE_GUARD=production
      # refuses, as the guard refuses production's instance.
      *"/work/loadgen ci-lane "*)
        lane_flags=${cmd[2]##*/work/loadgen ci-lane }
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "${lane_flags%$'\n'}" >>"$FAKE_DIR/ci-lane-guarded"
        if [ "${FAKE_CI_LANE_GUARD:-}" = production ]; then
          echo 'loadgen ci-lane: refusing Cloud SQL target: DSN host 10.20.0.5 matches production address 10.20.0.5' >&2
          exit 1
        fi
        if [ "${FAKE_CI_LANE_VIEW:-t}" != t ]; then
          echo '{"view":false}'
          exit 0
        fi
        [ -f "$FAKE_DIR/ci-lane" ] || printf '%s\n' "${FAKE_CI_LANE:-f|0|none|f}" >"$FAKE_DIR/ci-lane"
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "$(cat "$FAKE_DIR/ci-lane")" >>"$FAKE_DIR/ci-lane-reads"
        IFS='|' read -r lane_serving lane_gen lane_op lane_runs <"$FAKE_DIR/ci-lane"
        lane_id=""
        if [ -f "$FAKE_DIR/ci-lane-id" ]; then
          lane_id=$(cat "$FAKE_DIR/ci-lane-id")
        elif ((lane_gen > 0)); then
          lane_id=ops-$lane_gen
        fi
        jq -cn --arg s "$lane_serving" --argjson g "$lane_gen" --arg o "$lane_op" --arg r "$lane_runs" --arg id "$lane_id" \
          '{view: true, serving: ($s == "t"), generation: $g, op: $o, id: $id, check_runs: (if $r == "t" then 3 else 0 end)}'
        ;;
      # replay-mix on a seed's copy: loadgen attribution-passes reads the window's attribution
      # passes into the step. The fake records its flags.
      *"/work/loadgen attribution-passes "*)
        printf '%s\n' "${c##*attribution-passes }" >>"$FAKE_DIR/attribution-passes-runs"
        ;;
      # replay-mix's counts of the copy's vectors (loadgen copy-vectors), each recorded with the
      # length of kubectl.log at its call: the first writes the step's vectors-before.json and prints
      # the host and deployment that made the copy's vectors, FAKE_COPY_VECTORS, or nothing for a copy
      # that holds none.
      *"/work/loadgen copy-vectors "*)
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "${c##*copy-vectors }" >>"$FAKE_DIR/copy-vectors-runs"
        if [[ $c == *"-phase before"* ]]; then
          f=${c##*-step }
          f=$FAKE_DIR/runner${f%% *}
          mkdir -p "$f" && printf '{}\n' >"$f/vectors-before.json"
          [ -z "${FAKE_COPY_VECTORS:-}" ] || printf '%s\n' "$FAKE_COPY_VECTORS"
        fi
        ;;
      # stub_embed_resolves asks each Dispatch pod where its embedder's host leads: FAKE_EMBED_RESOLVES,
      # or the Service stub-embed's address.
      *"getent hosts "*)
        [ "$ctr" = envoy-dispatch ] || { echo "fake kubectl exec: getent hosts in the $ctr container: $c" >&2; exit 1; }
        printf '%s   the-embedder\n' "${FAKE_EMBED_RESOLVES-10.96.0.79}"
        ;;
      'sh -c umask 077; IFS= read -r token'*)
        IFS= read -r service
        [ -n "$service" ] || exit 1
        ;;
      # cluster.sh copy step 2: the clone's ranking through dispatch-rank. The runner reads the
      # ranking copy's DSN on standard input and runs loadgen copy -rank -rank-side clone, then
      # touches the step dir's marker so copy --resume skips it; the fake records the call and the
      # marker without running loadgen. FAKE_RANK_CLONE_FAILS=TEXT: the ranking fails with TEXT, and
      # with FAKE_RANK_LOCK_LOST set another run has taken the lock by then.
      *"copy -rank -rank-side clone"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/rank-clone-runs"
        if [ -n "${FAKE_RANK_CLONE_FAILS:-}" ]; then
          [ -z "${FAKE_RANK_LOCK_LOST:-}" ] ||
            { jq '.data.run = "lt-20261220t110000-beef"' "$FAKE_DIR/lock.json" >"$FAKE_DIR/lock.json.new" && mv -- "$FAKE_DIR/lock.json.new" "$FAKE_DIR/lock.json"; }
          printf '%s\n' "$FAKE_RANK_CLONE_FAILS" >&2
          exit 7
        fi
        : >"$FAKE_DIR/rank-clone-done"
        exit 0
        ;;
      # cluster.sh copy --resume's read of the step dir's clone-ranking marker (copy_rank_clone_done).
      'sh -c test -e "$1" sh '*)
        [ -f "$FAKE_DIR/rank-clone-done" ]
        exit $?
        ;;
      "sh -c u=; [ ! -r /proc/uptime ]"*)
        if [ -n "${FAKE_SAMPLE:-}" ]; then
          [[ " $* " =~ \ exec\ ([^ ]+)\ -c\ ([^ ]+)\  ]] && printf '%s %s %s\n' "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${cmd[4]:-}" >>"$FAKE_DIR/sample-every"
          sample=${cmd[2]//\/sys\/fs\/cgroup/$FAKE_DIR/cgroup}
          sample=${sample//\/proc\/diskstats/$FAKE_DIR/diskstats}
          sample=${sample//\/proc\/uptime/$FAKE_DIR/uptime}
          sample=${sample//\/proc\/cpuinfo/$FAKE_DIR/cpuinfo}
          sh -c "${sample//sleep \"\$1\"/exit 0}"
        else
          # Keep the idle exec stream open on a read/write FIFO without a child.
          # sample_role_once sends TERM to this PID when parse_samples stops reading.
          while [ -d "$FAKE_DIR" ]; do
            read -r -t 1 || :
          done <>"$FAKE_DIR/sample-hold"
        fi
        ;;
      # A runner job's start (runner_start). One started with the copy's credentials (-c) runs the
      # runner's own script here, on the fake runner's /work with this call's standard input, so
      # the script itself writes the credentials and its job's EXIT trap removes them; the job it
      # starts is credential_reader, in place of the loadgen command the start line names.
      # FAKE_RUNNER_EXEC_FAIL_AT_START: the pod goes away once the job runs in it, so the start is
      # the last exec of the runner that answers, and a step has nothing left but its wait.
      "sh -c name="*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/runner-starts"
        case ${cmd[4]} in
          copy-rank-make) : >"$FAKE_DIR/rank-database" ;;
          copy-rank-drop) [ "${FAKE_RC_FAIL_JOB:-}" = copy-rank-drop ] || rm -f -- "$FAKE_DIR/rank-database" ;;
        esac
        if [ "${cmd[5]:-} ${cmd[6]:-}" = "/work/loadgen run" ]; then
          jq -nc '$ARGS.positional' --args -- "${cmd[@]:4}" >>"$FAKE_DIR/runner-argv.jsonl"
        fi
        if [ "${cmd[4]}" = restore-finish ] && [ "${FAKE_RC_FAIL_JOB:-}" != restore-finish ]; then
          mv -- "$FAKE_DIR/restore-loaded" "$FAKE_DIR/restore-source"
        fi
        if [[ $c == *"/work/loadgen mix-credentials "* ]]; then
          printf '%s\n' "$c" >>"$FAKE_DIR/mix-credentials-runs"
        fi
        if [[ $c == *"/work/loadgen roster-sessions "* ]]; then
          roster_dir=$FAKE_DIR/runner/work/steps/${cmd[4]#roster-sessions-}
          mkdir -p "$roster_dir"
          printf '{"registered":2289,"registered_ids":["registered-author"],"added":20601,"from_copy":436,"made_up":20165,"added_without_events":20165,"ids":["copy-session"]}\n' >"$roster_dir/roster-sessions.json"
        fi
        if [[ ${cmd[2]} == *'read -r v'* ]]; then
          mkdir -p "$FAKE_DIR/runner/work"
          # The directory the start claims is in its script (runner_start -c DIR), and it is the
          # one the job's -…-file flags name.
          [[ ${cmd[2]} =~ secrets=\'(/work/secrets/[A-Za-z0-9._-]+)\' ]] || { echo "fake kubectl exec: a start given credentials names no directory: $c" >&2; exit 1; }
          claimed=${BASH_REMATCH[1]}
          flags_name_dir "$claimed" "${cmd[@]:5}" || exit 1
          sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "${cmd[4]}" \
            sh -c "$credential_reader" sh "${cmd[4]}" "$FAKE_DIR/runner$claimed" "$FAKE_DIR/runner-credentials" || exit $?
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_START:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        ;;
      # replay_checksum: the runner's own script too, with credential_reader and then the checksum
      # line standing in for loadgen replay-checksum.
      'sh -c secrets=$1; '*)
        if [ "${cmd[5]:-} ${cmd[6]:-}" != "/work/loadgen replay-checksum" ]; then
          echo "fake kubectl exec: unexpected command given the copy's credentials: $c" >&2
          exit 1
        fi
        flags_name_dir "${cmd[4]}" "${cmd[@]:5}" || exit 1
        mkdir -p "$FAKE_DIR/runner/work"
        sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "$FAKE_DIR/runner${cmd[4]}" \
          sh -c "$credential_reader"' && echo "{\"issues\": 1047, \"md5\": \"fakemd5\"}"' \
          sh replay-checksum "$FAKE_DIR/runner${cmd[4]}" "$FAKE_DIR/runner-credentials"
        exit $?
        ;;
      # The job a stop names (runner_stop, runner_wait's bound, typing_stop) and, in a file of
      # its own so that every exact check of runner-stops keeps reading one job name per line,
      # the job a SIGKILL names (runner_wait past its grace).
      # FAKE_RUNNER_EXEC_FAIL_AT_STOP: the pod goes away with that signal, so the stop is the
      # last exec of the runner that answers (the TERM left this pod, and nothing after it does).
      # FAKE_RUNNER_EXEC_FAIL_AT_KILL: the same at the SIGKILL alone -- the TERM is answered and
      # the job ignores it (FAKE_RC_UNTIL_KILL), the SIGKILL reaches the job, and no exec of the
      # runner answers after it, so the exit status that SIGKILL makes the job record is one no
      # read can ever bring back.
      "sh -c pid="*)
        printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-stops"
        if [[ ${cmd[2]} == *"kill -KILL"* ]]; then
          printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-kills"
          [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_KILL:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_STOP:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        ;;
      "sh -c cd /work/logs "*)
        sh -c "${cmd[2]//\/work\/logs/$FAKE_DIR/runner/work/logs}" "${cmd[@]:3}"
        exit $?
        ;;
      # The Postgres pod's private log, FAKE_DIR/private-log/postgres.log, which gains two statements after
      # each read of its end, so the bytes between two such reads are those two. FAKE_PG_LOG_SHORT: a
      # read of a stage's bytes brings its first line alone, in a whole gzip stream.
      *" pg-log-end /private-log/postgres.log")
        live=$FAKE_DIR/private-log/postgres.log
        mkdir -p "${live%/*}"
        [ -e "$live" ] || : >"$live"
        sh -c "${cmd[2]}" pg-log-end "$live" || exit 1
        printf '%s\n' '2026-12-20 10:00:00.000 UTC [70] LOG:  duration: 1500.000 ms  statement: commit' \
          '2026-12-20 10:00:01.000 UTC [71] LOG:  duration: 2500.000 ms  statement: select 1' >>"$live"
        ;;
      *" pg-log-sum /private-log/postgres.log "* | *" pg-log-read /private-log/postgres.log "*)
        sh -c "${cmd[2]}" "${cmd[3]}" "$FAKE_DIR/private-log/postgres.log" "${cmd[@]:5}" |
          if [ "${cmd[3]}" = pg-log-read ] && [ -n "${FAKE_PG_LOG_SHORT:-}" ]; then gzip -dc | sed 1q | gzip; else cat; fi
        ;;
      "rm -f -- /work/steps/"*"/postgres.log" | "rm -f -- /work/stage-logs/postgres-"*".log") rm -f -- "$FAKE_DIR/runner${cmd[3]}" ;;
      # dispatch-rank's output, which FAKE_RANK_LOG_LOST's container, ended by then, cannot give.
      "cat /home/envoy/dispatch-rank.log")
        if [ -n "${FAKE_RANK_LOG_LOST:-}" ]; then
          echo 'error: unable to upgrade connection: container not found ("envoy-dispatch")' >&2
          exit 1
        fi
        echo 'level=ERROR msg="dispatch: rank" title="a private title of dispatch-rank"'
        ;;
      # The copy's records, packed in the runner and kept beside the database (FAKE_DIR/pgdisk, the
      # claim's disk, which outlives a run), and the password a snapshot's database is given.
      *" snapshot-records")
        mkdir -p "$FAKE_DIR/runner/work/copy"
        sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" snapshot-records || exit 1
        ;;
      "tar -C /work -xf /work/run-records.tar") tar -C "$FAKE_DIR/runner/work" -xf "$FAKE_DIR/runner/work/run-records.tar" ;;
      "sha256sum /work/run-records.tar" | "cat /work/run-records.tar") "${cmd[0]}" "$FAKE_DIR/runner/work/run-records.tar" ;;
      "sha256sum /var/lib/postgresql/copy/run-records.tar" | "cat /var/lib/postgresql/copy/run-records.tar") "${cmd[0]}" "$FAKE_DIR/pgdisk/run-records.tar" ;;
      'sh -c cat >"$1" sh /var/lib/postgresql/copy/run-records.tar')
        mkdir -p "$FAKE_DIR/pgdisk"
        cat >"$FAKE_DIR/pgdisk/run-records.tar"
        ;;
      "env PGOPTIONS=-c statement_timeout=0 psql "*" -d dispatch -v ON_ERROR_STOP=1 -q -f -") cat >"$FAKE_DIR/snapshot-role" ;;
      # replay-prepare: the dump streamed into the Postgres pod, its sha256 there, the restore.
      'sh -c cat >"$1" sh '*) cat >"$FAKE_DIR/pod-dump" ;;
      "sha256sum "*) sha256sum "$FAKE_DIR/pod-dump" ;;
      "env PGOPTIONS=-c max_parallel_maintenance_workers=0 pg_restore --no-owner --no-privileges "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/restores"
        rm -f "$FAKE_DIR/seed-migrated"
        ;;
      "rm -f /var/lib/postgresql/copy/replay-seed.dump") ;;
      # runner_has: the runner's file (FAKE_DIR/runner, which cp fills) when it passes the test.
      'sh -c test "$1" "$2" && sha256sum "$2" sh '*)
        f=$FAKE_DIR/runner${cmd[5]}
        test "${cmd[4]}" "$f" && sha256sum "$f" || exit 1
        ;;
      # A step's directory and copy-meta file, removed from the runner once copied back.
      "rm -rf /work/steps/"*) ;;
      "rm -rf -- /work/secrets/mix-"*) ;;
      'sh -c rm -f "/work/meta/'*)
        if [ -n "${FAKE_HEAP_KEEP_REMOVE_FAIL:-}" ]; then
          echo 'error: unable to upgrade connection: container not found ("runner")' >&2
          exit 1
        fi
        printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-heap-kept"
        ;;
      # Browser typing: the step's document list removed from the runner when typing stops. No
      # call writes a credential of the copy there, so a token write would reach the catch-all
      # below and fail the call.
      "rm -f /work/typing/"*) ;;
      # A replay step: the runner's directories, the bundle copied in and verified there.
      "sh -c rm -rf /work/bundle"*) ;;
      "tar -C /work -xf -") cat >/dev/null ;;
      "/work/loadgen replay-verify-bundle "*) echo '{"files": 28}' ;;
      # The listener's 400 answer names the role no claim can name; identity-probes records the
      # container the call names.
      'sh -c printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" | curl -fsS --max-time 5 -H @- "$ENVOY_URL/v1/registry/$1"'*)
        if [ -n "${FAKE_SESSION_REGISTRY_FAIL:-}" ]; then exit 22; fi
        printf '{"session_id":"%s","state":"live"}\n' "${cmd[-1]}"
        ;;
      'sh -c printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" |'*)
        printf '%s\n' "$ctr" >>"$FAKE_DIR/identity-probes"
        printf '%s\n%s' '{"error":"role \"-identity-probe\" is no role a claim can name","expected":["role"]}' 400
        ;;
      # A build with the migrate step answers /readyz as cmd/dispatch's readyz.go does: ready, or,
      # with FAKE_READYZ_MISSING, not ready, naming each release prerequisite it waits for as
      # readiness.Check names it.
      *"/readyz")
        if [ -n "${FAKE_READYZ_MISSING:-}" ]; then
          printf '{"ready":false,"missing":["migration 20261222175000_release_pass_receipts","pass parent-status-repair"]}\n'
        else
          printf '{"ready":true,"missing":[]}\n'
        fi
        ;;
      *"/healthz")
        # outbox_publisher is true only for FAKE_OUTBOX_HOLDER's pod (the exec names the pod right
        # after "exec "), so replay-mix --kill outbox-holder finds the lease holder by its /healthz.
        # commit is the run's dispatch_commit, or FAKE_HEALTHZ_COMMIT's JSON value where that is set.
        # FAKE_HEALTHZ_OUTBOX is the outbox's fields (outbox_inbox, outbox_one_at_a_time) as a JSON
        # fragment, none where it is unset, as an older build answers; a read that asks for the
        # status (curl -w '%{http_code}') gets 200 on a line of its own. FAKE_HEALTHZ_NO_OUTBOX names,
        # between spaces, the pods that run no outbox: each answers those fields null, as
        # cmd/dispatch's outboxProbe does for a process without the outbox publisher's job.
        oh_pub=false
        [ -z "${FAKE_OUTBOX_HOLDER:-}" ] || [[ " $* " != *" exec ${FAKE_OUTBOX_HOLDER} "* ]] || oh_pub=true
        hz_commit=null
        if [ -n "${FAKE_HEALTHZ_COMMIT:-}" ]; then
          hz_commit=$FAKE_HEALTHZ_COMMIT
        elif [ -f "$FAKE_DIR/lock.json" ]; then
          hz_commit=$(jq -c '.dispatch_commit // null' "$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$FAKE_DIR/lock.json")/state.json" 2>/dev/null) || hz_commit=null
        fi
        hz_outbox=${FAKE_HEALTHZ_OUTBOX:-}
        for hz_pod in ${FAKE_HEALTHZ_NO_OUTBOX:-}; do
          [[ " $* " != *" exec $hz_pod "* ]] || hz_outbox='"outbox_nats":null,"outbox_inbox":null,"outbox_inbox_refused":null,"outbox_one_at_a_time":null'
        done
        printf '{"ok":true,"nats":true,%s"schema_version":121,"outbox_publisher":%s,"commit":%s}\n' "${hz_outbox:+$hz_outbox,}" "$oh_pub" "${hz_commit:-null}"
        [[ $* != *'%{http_code}'* ]] || echo 200
        # FAKE_QUIET: two good reads of an idle Dispatch, 40 s apart, after any quiet check's start.
        if [ -n "${FAKE_QUIET:-}" ] && [ -f "$FAKE_DIR/lock.json" ]; then
          for at in 2099-01-01T00:00:00.000000Z 2099-01-01T00:00:40.000000Z; do
            printf '{"at":"%s","role":"dispatch","pod":"dispatch-5d9c","container":"envoy-dispatch","usage_usec":5000000,"throttled_usec":0,"cpu_max":"1600000 100000","memory_current":1048576,"inactive_file":0,"memory_max":"34359738368","error":""}\n' \
              "$at" >>"$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$FAKE_DIR/lock.json")/cgroup.jsonl"
          done
        fi
        ;;
      # A Dispatch pod's /metrics: FAKE_DIR/metrics.POD where a part writes one, else nothing.
      *"http://127.0.0.1:8766/metrics")
        pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "exec") { print $(i + 1); exit } }' <<<"$*")
        [ ! -f "$FAKE_DIR/metrics.$pod" ] || cat -- "$FAKE_DIR/metrics.$pod"
        if [ -n "${FAKE_OUTBOX_SENDS_MOVE:-}" ]; then
          printf '%s\n' "$(($(cat "$FAKE_DIR/sends.$pod" 2>/dev/null || echo 0) + 1))" >"$FAKE_DIR/sends.$pod"
          printf 'envoy_dispatch_outbox_send_seconds_count %s\n' "$(<"$FAKE_DIR/sends.$pod")"
        fi
        ;;
      # The run's bus stream holds allow_atomic and its generation, which replay-mix records, and
      # allow_batched once a stream edit set it: true, or FAKE_ALLOW_BATCHED_READBACK's value. The
      # read just before the window's CI lane read empties the lane's ci_check_runs where
      # FAKE_CI_LANE_EMPTY_BY_WINDOW is set, and sets its serving to FAKE_CI_LANE_MODE_BY_WINDOW's t
      # or f where that is set.
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream info ENVOY_NOTIFICATIONS --json")
        batched=""
        [ ! -f "$FAKE_DIR/allow-batched" ] || batched=",\"allow_batched\":${FAKE_ALLOW_BATCHED_READBACK:-true}"
        printf '{"config":{"name":"ENVOY_NOTIFICATIONS","num_replicas":3,"allow_atomic":true%s,"metadata":{"dispatch.stream-generation":"9"}},"state":{"messages":0}}\n' "$batched"
        [ -z "${FAKE_CI_LANE_EMPTY_BY_WINDOW:-}" ] || [ ! -f "$FAKE_DIR/ci-lane" ] || sed -i 's/|t$/|f/' "$FAKE_DIR/ci-lane"
        [ -z "${FAKE_CI_LANE_MODE_BY_WINDOW:-}" ] || [ ! -f "$FAKE_DIR/ci-lane" ] || sed -i "s/^[tf]|/$FAKE_CI_LANE_MODE_BY_WINDOW|/" "$FAKE_DIR/ci-lane"
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream edit ENVOY_NOTIFICATIONS --allow-fast --force") : >"$FAKE_DIR/allow-batched" ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream info "*" --json") echo '{"config":{"num_replicas":3}}' ;;
      # The fixture's marker stream is listed while the fake fixturebuckets has made it and no stream
      # rm has removed it since.
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream ls --names")
        echo ENVOY_NOTIFICATIONS
        [ ! -f "$FAKE_DIR/fixture-marker" ] || echo ENVOY_TEST_FIXTURE
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream rm ENVOY_TEST_FIXTURE -f") rm -f "$FAKE_DIR/fixture-marker" ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 kv ls --names") echo interests ;;
      # The listener's repairs durable: bound and folded, or with FAKE_CI_REPAIRS=absent none, and
      # with FAKE_CI_REPAIRS=pending answers it has not folded.
      "nats --server nats://nats.$FAKE_NS.svc:4222 consumer info ENVOY_NOTIFICATIONS listener-ci-repairs --json")
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "${FAKE_CI_REPAIRS:-folded}" >>"$FAKE_DIR/ci-repairs-reads"
        case ${FAKE_CI_REPAIRS:-} in
          absent)
            echo 'nats: error: could not load Consumer ENVOY_NOTIFICATIONS > listener-ci-repairs: consumer not found' >&2
            exit 1
            ;;
          pending) echo '{"stream_name":"ENVOY_NOTIFICATIONS","name":"listener-ci-repairs","num_pending":12,"num_ack_pending":3}' ;;
          *) echo '{"stream_name":"ENVOY_NOTIFICATIONS","name":"listener-ci-repairs","num_pending":0,"num_ack_pending":0}' ;;
        esac
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 "*) ;;
      *"from pull_request_heads where state in ('open', 'merged')"*) echo "${FAKE_CI_LANE_OWNERS-acme cybermonklabs}" ;;
      *"interval '10 minutes'"*) echo 30 ;;
      # A restored seed with no older id map to move.
      *"to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null"*) echo f
        ;;
      *"public.loadtest_replay_ids"*) cat "$FAKE_DIR/replay-ids" ;;
      *"datname = 'dispatch_seed'"*) if [ -f "$FAKE_DIR/seeded" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_seed"*) : >"$FAKE_DIR/seeded" ;;
      *"datname = 'dispatch_rank'"*) if [ -f "$FAKE_DIR/rank-database" ]; then echo 1; else echo 0; fi ;;
      *"datname = 'dispatch_replay'"*) if [ -f "$FAKE_DIR/replay-template" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_replay"*) : >"$FAKE_DIR/replay-template" ;;
      *"drop database if exists dispatch_replay"*) rm -f "$FAKE_DIR/replay-template" ;;
      *"to_regclass('pg_catalog.pg_stat_checkpointer')"*) echo f ;;
      *"to_regclass('public.priority_members') is not null"*) echo t ;;
      *pg_stat_bgwriter*) echo '{"at": "2026-10-28T12:00:00+00:00", "bgwriter": {"buffers_clean": 0, "maxwritten_clean": 0}}' ;;
      *"select version()"*) echo 'PostgreSQL 18.6 (fake)' ;;
      *"show all"*) echo 'max_connections|800|Sets the maximum number of concurrent connections.' ;;
      *"max(version)"*) echo 121 ;;
      # The seed's counts: every key of common.sh's SEED_COUNTS_SQL (FAKE_DIR/seed-counts.sql) is
      # answered only for exactly that query, so a cluster.sh that counts less than stack.sh does
      # writes a seed.meta.json that lacks those counts; any other json_build_object read gets the
      # short object.
      *json_build_object*)
        if [ "${cmd[-1]}" = "$(<"$FAKE_DIR/seed-counts.sql")" ]; then
          echo '{"projects": 4, "issues": 1000, "comments": 2000, "artifacts": 300, "artifact_versions": 900, "ref_targets": 20, "ref_target_versions": 60, "ref_sources": 5, "artifact_refs": 40, "events": 8000}'
        else
          echo '{"projects": 4, "issues": 1000}'
        fi
        ;;
      # The stored-order evidence export: each table's CSV (a quoted field holding a line break and
      # quotes, so a record is not a line), doc_checkpoints with no row and failing for
      # 22222222-..., the issue's events, version 7's markdown as base64, and from a template
      # database (dispatch_seed or dispatch_replay) one doc_updates row and no row of the others.
      *"-d dispatch_"*"\\copy (select * from doc_updates "*) printf 'artifact_id,version,update\nfake,1,\\x01\n' ;;
      *"-d dispatch_"*"\\copy (select * from "*) printf 'artifact_id\n' ;;
      *"\\copy (select * from doc_checkpoints where artifact_id = '22222222-"*)
        echo 'ERROR:  canceling statement due to statement timeout' >&2
        exit 1
        ;;
      *"\\copy (select * from doc_checkpoints "*) printf 'artifact_id,ceiling,state\n' ;;
      *"\\copy (select * from artifacts "*) printf 'id,name\nfake,"a ""quoted""\nname"\n' ;;
      *"\\copy (select * from artifact_versions "*) printf 'number,markdown\n1,"# One\n\nbody"\n7,"# Seven ""x"""\n' ;;
      *"\\copy (select * from doc_updates "*) printf 'version,update\n1,\\x01\n2,\\x02\n3,\\x03\n' ;;
      *"\\copy (select * from doc_snapshots "*) printf 'artifact_id,name,version,state\nfake,main,3,\\x03\n' ;;
      *"\\copy (select e.* from events e "*) printf 'id,issue_key,seq,type,payload\n1,LGA-1,1,doc.updated,"{""a"":\n1}"\n2,LGA-1,2,doc.updated,{}\n' ;;
      *"encode(convert_to(markdown, 'UTF8'), 'base64')"*"number = 7 "*) printf '# Seven "x"\n\nbody\n' | base64 ;;
      *"-- replay fixture preparation "*)
        printf '%s\n' "${cmd[-1]}" >"$FAKE_DIR/fixture-preparation.sql"
        [ "${FAKE_REPLAY_NULL_DEFAULT:-}" != EMPTY ] || { echo 'fixture has no expected creator' >&2; exit 1; }
        sha=${cmd[-1]##*-- replay fixture preparation }
        jq -cn --arg sha "$sha" '{ran:true,seed_dump_sha256:$sha,project:"LINUX",person:"person-seed",events_changed:1}'
        ;;
      # The restore's reads of what it loaded: the source loadgen restore recorded (none before a
      # restore), and the database's size, FAKE_RESTORED_BYTES or 10 GiB.
      *"to_regclass('loadtest_restore.loaded') is not null then 'loaded'"*)
        if [ -f "$FAKE_DIR/restore-source" ]; then echo finished; elif [ -f "$FAKE_DIR/restore-loaded" ]; then echo loaded; else echo none; fi
        ;;
      *"select record::text from loadtest_restore.source"*)
        [ -f "$FAKE_DIR/restore-source" ] || { echo 'ERROR:  relation "loadtest_restore.source" does not exist' >&2; exit 1; }
        cat "$FAKE_DIR/restore-source"
        ;;
      *"select pg_database_size('dispatch')"*) echo "${FAKE_RESTORED_BYTES:-10737418240}" ;;
      *"pg_stat_get_tuples_updated('public.events'"*) echo "${FAKE_OUTBOX_DB:-0|0}" ;;
      *"alter system set max_wal_size = "*)
        printf '%s\n' "${cmd[-1]}" | cut -d"'" -f2 >>"$FAKE_DIR/max-wal-sizes"
        ;;
      *"current_setting('max_wal_size')) = pg_size_bytes('"*)
        want=${cmd[-1]##*pg_size_bytes(\'}
        if [ "${want%%\'*}" = "${FAKE_WAL_STUCK:-$(tail -n 1 "$FAKE_DIR/max-wal-sizes" 2>/dev/null)}" ]; then echo t; else echo f; fi
        ;;
      *"show max_wal_size"*) echo "${FAKE_WAL_STUCK:-$(tail -n 1 "$FAKE_DIR/max-wal-sizes" 2>/dev/null)}" ;;
      *"as tier(name, want)"*) echo "${FAKE_TIER_DIFFERS:-}" ;;
      # Where Postgres writes its log: the pod's private volume, or, while FAKE_DIR/pg-old-log is there,
      # its container's output, as an older manifest's Postgres does until postgres.yaml is applied.
      *"current_setting('logging_collector')"*)
        if [ -e "$FAKE_DIR/pg-old-log" ]; then echo 'off log/postgresql-%Y-%m-%d_%H%M%S.log'; else echo 'on /private-log/postgres.log'; fi
        ;;
      *"from pg_stat_activity where backend_type = 'client backend'"*) echo "${FAKE_PG_SESSIONS:-0}" ;;
      # Role dispatch's log settings on a new connection: the server's 1kB until the role's own are
      # set, and still on a connection to the database FAKE_LOG_PARAMETERS_KEPT names.
      *"alter role dispatch set log_parameter_max_length = 0; alter role dispatch set log_parameter_max_length_on_error = 0") : >"$FAKE_DIR/log-parameters-off" ;;
      *"current_setting('log_parameter_max_length')"*)
        if [ -f "$FAKE_DIR/log-parameters-off" ] && [[ " $c " != *" -d ${FAKE_LOG_PARAMETERS_KEPT:-none} "* ]]; then echo '0 0'; else echo '1kB 1kB'; fi
        ;;
      # The issue whose repository a seed's copy loses, and the one loadgen would stage for, which is
      # the same unless FAKE_ATTRIBUTION_GIVEN or FAKE_ATTRIBUTION_STAGED (each may be empty) says so.
      *"update issues set repo = null"*) [ -z "${FAKE_ATTRIBUTION_GIVEN-LGA-1}" ] || echo "${FAKE_ATTRIBUTION_GIVEN-LGA-1}" ;;
      *"with recursive subjects as (select key from issues)"*) [ -z "${FAKE_ATTRIBUTION_STAGED-LGA-1}" ] || echo "${FAKE_ATTRIBUTION_STAGED-LGA-1}" ;;
      psql* | "env PGOPTIONS=-c statement_timeout=0 psql "*) ;;
      *cpuinfo*) printf 'model name\t: Fake CPU @ 2.00GHz\n' ;;
      # Dispatch's container keeps its 16-core limit; Postgres's reads FAKE_DIR/cpu.max.
      "cat /sys/fs/cgroup/cpu.max") if [ "$ctr" = envoy-dispatch ]; then echo '1600000 100000'; else cat "$FAKE_DIR/cpu.max"; fi ;;
      # The Postgres data volume (pg_disk). FAKE_PG_DF_SEQ names a file of `size used avail`
      # lines, one per read, the last repeated; with none, a 100Gi volume a tenth used.
      # FAKE_PG_DF_DELAY=S: this read takes a while -- it leaves FAKE_DIR/pg-df-started behind
      # and answers once the test has written FAKE_DIR/pg-df-go, or S seconds have passed. It
      # waits in 0.05 s naps, which the fake sleep hands to the real one whatever
      # FAKE_FAST_SLEEP shortens, so a signal sent once the marker is there lands while the
      # caller is inside this exec, with every other sleep of its loop still fast.
      "df -B1 --output=size,used,avail /var/lib/postgresql/copy")
        if [ -n "${FAKE_PG_DF_DELAY:-}" ]; then
          : >"$FAKE_DIR/pg-df-started"
          df_until=$((EPOCHSECONDS + FAKE_PG_DF_DELAY))
          until [ -f "$FAKE_DIR/pg-df-go" ] || ((EPOCHSECONDS >= df_until)); do sleep 0.05; done
        fi
        df_line='107374182400 10737418240 96636764160'
        if [ -n "${FAKE_PG_DF_SEQ:-}" ] && [ -s "$FAKE_PG_DF_SEQ" ]; then
          df_line=$(head -n1 "$FAKE_PG_DF_SEQ")
          [ "$(wc -l <"$FAKE_PG_DF_SEQ")" -le 1 ] || sed -i 1d "$FAKE_PG_DF_SEQ"
        fi
        printf '%s %s %s\n%s\n' 1B-blocks Used Avail "$df_line"
        ;;
      # A hub pod's data volume (hub_store_read): busybox df -Pk's header and one line, in KiB.
      # FAKE_HUB_DF_DIR=DIR holds, for each pod, a file DIR/<pod> of `size used` KiB lines, one a
      # read, the last repeated; a pod with none answers a 114Gi volume a tenth used.
      # FAKE_HUB_DF_FAIL=POD: that pod's read fails as an exec into a gone container does.
      "df -Pk /data")
        hub_pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "exec") { print $(i + 1); exit } }' <<<"$*")
        if [ "$hub_pod" = "${FAKE_HUB_DF_FAIL:-}" ]; then
          echo "error: unable to upgrade connection: container not found (\"nats\") in $hub_pod" >&2
          exit 1
        fi
        hub_line='119537664 11953766'
        hub_seq=${FAKE_HUB_DF_DIR:-}/$hub_pod
        if [ -n "${FAKE_HUB_DF_DIR:-}" ] && [ -s "$hub_seq" ]; then
          hub_line=$(head -n1 "$hub_seq")
          [ "$(wc -l <"$hub_seq")" -le 1 ] || sed -i 1d "$hub_seq"
        fi
        read -r hub_size hub_used <<<"$hub_line"
        printf 'Filesystem           1024-blocks    Used Available Capacity Mounted on\n/dev/sdb %s %s %s %s%% /data\n' \
          "$hub_size" "$hub_used" "$((hub_size - hub_used))" "$((hub_used * 100 / hub_size))"
        ;;
      # The runner jobs that have recorded no exit status (hub_store_stop), one name a line from
      # FAKE_DIR/runner-running, none where it is absent.
      'sh -c for p in /work/logs/*.pid; '*) cat -- "$FAKE_DIR/runner-running" 2>/dev/null || true ;;
      # Whether a runner job's shell ended with no status recorded (runner_unrecorded): the script
      # itself, on the fake runner's /work.
      'sh -c f=/work/logs/$1; read -r pid <"$f.shell"'*)
        sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "${cmd[4]}"
        exit $?
        ;;
      # browsertype's exit status (FAKE_TYPING_RC, default 0) and its peer lines: with exit 1, a
      # third peer that failed to connect.
      "cat /work/logs/typing-"*.rc) echo "${FAKE_TYPING_RC:-0}" ;;
      "cat /work/logs/typing-"*.log)
        printf 'artifact=a peer=0 sent=40 skipped=1 errors=0 error=""\nartifact=a peer=1 sent=38 skipped=0 errors=0 error=""\n'
        [ "${FAKE_TYPING_RC:-0}" = 0 ] || printf 'artifact=b peer=0 sent=0 skipped=0 errors=1 error="websocket: bad handshake"\n'
        ;;
      # The pre-window phase's lists of the copy's documents (loadgen open-docs-lists -out), one
      # artifact id a line.
      "cat /work/steps/"*"/roster-sessions.json") cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      "cat /work/steps/"*"/phase-rooms/"*.txt) printf '%s\n' 00000000-0000-4000-a000-000000000001 00000000-0000-4000-a000-000000000002 ;;
      # The stub embedder's, the answerer's and the sign-in's stand-ins' certificates, which each
      # writes once it holds its port, and the secrets broker's stand-in's log line that it serves,
      # which it writes then too. FAKE_STAND_IN_DOWN names a stand-in that never takes its port, so
      # it writes none.
      "cat /work/stub-embed/"*"/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-embed ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\nZmFrZQ==\n-----END CERTIFICATE-----\n'
        ;;
      "cat /work/stub-chat/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-chat ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\nY2hhdA==\n-----END CERTIFICATE-----\n'
        ;;
      "cat /work/stub-identity/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-identity ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\naWRlbnRpdHk=\n-----END CERTIFICATE-----\n'
        ;;
      "grep -qF loadgen stub-"*": serving "*" /work/logs/"*.log | "grep -qF loadgen roster-front: serving "*" /work/logs/"*.log)
        serving_name=${cmd[-1]##*/}
        serving_name=${serving_name%.log}
        [[ $serving_name != "${FAKE_STAND_IN_DOWN:-}" && $serving_name != "${FAKE_STAND_IN_DOWN:-}"-* ]] || exit 1
        ;;
      "cat /work/logs/"*.rc)
        # The window's webhook sender runs until something stops it. FAKE_SENDER_ENDED_EARLY: it
        # ended by itself, before the run did.
        sender=${cmd[1]##*/}
        sender=${sender%.rc}
        if [[ $sender == webhooks-* && $sender != webhooks-phase-* && -z ${FAKE_SENDER_ENDED_EARLY:-} ]] &&
          ! grep -qxF -- "$sender" "$FAKE_DIR/runner-stops" 2>/dev/null; then
          echo "cat: /work/logs/$sender.rc: No such file or directory" >&2
          exit 1
        fi
        # FAKE_RC_UNTIL_STOP: the job has no exit status until something stops it (the disk
        # watcher), as a job that still runs has none. At most 200 reads, so a watcher that never
        # fires fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_STOP:-}" ] && [ ! -s "$FAKE_DIR/runner-stops" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-polls" ] || polls=$(cat "$FAKE_DIR/rc-polls")
          if [ "$polls" -lt 200 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        # FAKE_RC_UNTIL_KILL: the job ignores the SIGTERM, so it records no exit status until a
        # SIGKILL reaches it (runner-kills), which is what the runner's sh wrapper does. The
        # wait polls the file on while the grace it gives the TERM runs out, so the cap here is
        # 2000 reads, again so that a wait that never kills fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_KILL:-}" ] && [ ! -s "$FAKE_DIR/runner-kills" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-kill-polls" ] || polls=$(cat "$FAKE_DIR/rc-kill-polls")
          if [ "$polls" -lt 2000 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-kill-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        # FAKE_RC_FAIL_JOB=NAME: the runner job NAME records exit status 1.
        if [ -n "${FAKE_RC_FAIL_JOB:-}" ] && [ "$c" = "cat /work/logs/$FAKE_RC_FAIL_JOB.rc" ]; then
          echo 1
          exit 0
        fi
        # FAKE_COPY_FULL_FAIL_ONCE: cluster.sh copy's multiply (job copy-multiply) records a
        # non-zero exit once, so copy --resume re-runs it; later reads of its .rc pass.
        if [ -n "${FAKE_COPY_FULL_FAIL_ONCE:-}" ] && [ "$c" = "cat /work/logs/copy-multiply.rc" ] && [ ! -f "$FAKE_DIR/copy-full-failed" ]; then
          : >"$FAKE_DIR/copy-full-failed"
          echo 1
        else
          echo 0
        fi
        ;;
      "cat /work/logs/"*) echo 'fake runner log' ;;
      "tail -n 40 -- /work/logs/"*.log) echo 'fake runner log tail: ERROR: duplicate key value (SQLSTATE 23505)' ;;
      "cat /work/seed.json") echo '{"projects": ["LGA"]}' ;;
      # loadgen pr-subscribers' record (replay_pr_subscribers_start), which the job writes once the
      # listener has taken its sessions. FAKE_PR_SUBSCRIBERS_DOWN: a job that registers none.
      "test -s /work/steps/"*"/pr-subscribers.json") [ -z "${FAKE_PR_SUBSCRIBERS_DOWN:-}" ] || exit 1 ;;
      "test -e /work/steps/"*) [ -e "$FAKE_DIR/runner${cmd[2]}" ] || exit 1 ;;
      # loadgen pr-heads' list of the copy's heads, which github_fake_start reads for the fake's
      # -repos: two of repositories production's merge window does not name, and one of one it
      # does. FAKE_SEEDED_HEADS_EMPTY: a copy that holds no head. FAKE_SEEDED_HEADS_LARGE: 12,000
      # heads of acme/widgets, a list past 1 MiB.
      "cat /work/copy/seeded-heads.json")
        if [ -n "${FAKE_SEEDED_HEADS_EMPTY:-}" ]; then
          echo '{"multiple": 10, "written": 0, "heads": []}'
        elif [ -n "${FAKE_SEEDED_HEADS_LARGE:-}" ]; then
          jq -cn '{multiple: 10, written: 12000, heads: [range(1; 12001) | {repo: "acme/widgets", number: ., sha: ("0000000000000000000000000000000000000000" + tostring | .[-40:]), state: "open", check_runs: 1, seeded: true}]}'
        else
          echo '{"multiple": 10, "written": 3, "heads": [{"repo": "acme/widgets", "number": 7, "sha": "1111111111111111111111111111111111111111", "state": "open", "check_runs": 3, "seeded": false}, {"repo": "acme/gears", "number": 9, "sha": "2222222222222222222222222222222222222222", "state": "merged", "check_runs": 2, "seeded": true}, {"repo": "cybermonklabs/legion", "number": 11, "sha": "3333333333333333333333333333333333333333", "state": "open", "check_runs": 1, "seeded": true}]}'
        fi
        ;;
      "tar -C /work/steps/"*)
        # Each step's meta.json starts now, so the steps' start order is the order they ran.
        jq --arg start "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" '.start = $start' "$FAKE_DIR/stepdir/meta.json" >"$FAKE_DIR/meta.tmp"
        mv "$FAKE_DIR/meta.tmp" "$FAKE_DIR/stepdir/meta.json"
        # The copy-back streams everything but heap.txt, compressed; heap.txt comes separately.
        tar -C "$FAKE_DIR/stepdir" --exclude=./heap.txt -czf - .
        ;;
      "sh -c if test -f "*)
        if [ -f "$FAKE_DIR/stepdir/heap.txt" ]; then echo yes; else echo no; fi
        ;;
      "gzip -1 -c /work/steps/"*)
        gzip -1 -c "$FAKE_DIR/stepdir/heap.txt"
        ;;
      chmod* | mkdir*) ;;
      # The stored-order check: the runner's own script, on the fake runner's /work (where cp put
      # the fake envoy-dispatch), with this call's standard input and its exit status.
      "sh -c IFS= read -r DATABASE_URL;"*)
        sh -c "${cmd[2]//\/work\//$FAKE_DIR/runner/work/}" "${cmd[@]:3}"
        exit $?
        ;;
      # replay-mix: loadgen judge-input assembles the step's files in the runner. The fake records
      # the call and succeeds in place of loadgen, or fails for the step FAKE_JUDGE_INPUT_FAIL names.
      "/work/loadgen judge-input "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/judge-input-runs"
        if [ "${cmd[3]}" = "/work/steps/${FAKE_JUDGE_INPUT_FAIL:-}" ]; then
          echo 'loadgen judge-input: the step has no meta.json' >&2
          exit 1
        fi
        : >"$FAKE_DIR/runner${cmd[3]}/envoy-processes-window.jsonl.gz"
        ;;
      # replay-mix: loadgen job-files writes the step's framed files to the runner's standard output,
      # which cluster.sh forwards to the Job's log. The fake records the call and prints one framed
      # line that holds no credential, so a part can prove no Secret value reaches the Job's log.
      'sh -c cd "/work/steps/'*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs"
        script=${cmd[2]//\/work\/loadgen/echo}
        printf '%s %s\n' "${cmd[4]}" "$(sh -c "${script//\/work\//$FAKE_DIR/runner/work/}" "${cmd[@]:3}")" >>"$FAKE_DIR/job-files-names"
        printf 'loadtest-file %s judge-input.json begin 0 %s 0\nloadtest-file %s judge-input.json end\n' \
          "${cmd[5]:-run}" "$(printf '' | sha256sum | cut -d' ' -f1)" "${cmd[5]:-run}"
        ;;
      # replay-mix: copy.json, the census and the rankings copied into the runner's step dir.
      'sh -c d=/work/steps/'*) ;;
      "du -sb /work") printf '%s\t/work\n' "${FAKE_RUNNER_WORK_BYTES:-1048576}" ;;
      *)
        echo "fake kubectl exec: unexpected command: $c" >&2
        exit 1
        ;;
    esac
    ;;
  # A probe's log: what the probe Job's own script (manifests/migrate-probe.yaml, as created) prints
  # when the fake probe-envoy-dispatch below stands for the image's envoy-dispatch; what a migrate
  # Job's container printed (migrate_said).
  logs)
    case " $* " in
      # What the Postgres pod prints over its stop: a clean shutdown, or, the first time with
      # FAKE_PG_UNCLEAN_ONCE, none.
      *" -f postgres-0 -c postgres --since=10s "*)
        if [ -z "${FAKE_PG_UNCLEAN_ONCE:-}" ] || ! mkdir "$FAKE_DIR/pg-unclean" 2>/dev/null; then
          echo 'postgres: ended with exit 0; database system is shut down'
        fi
        ;;
      *" job/migrate-probe "*)
        image=$(job_image migrate-probe)
        script=$(awk '/^ *args:$/ { a = 1; next } a && /^ *- \|$/ { b = 1; next } b { if ($0 !~ /^              /) exit; print substr($0, 15) }' "$FAKE_DIR/job.migrate-probe.yaml")
        PROBE_CARRIES=$(image_carries "$image" && echo 1) PROBE_LISTS_FINAL=$(image_lists_final_metrics "$image" && echo 1) \
          sh -c "${script//\/usr\/local\/bin\/envoy-dispatch/probe-envoy-dispatch}" 2>&1 || true
        ;;
      *" job/migrate-"*)
        for a in "$@"; do [[ $a != job/migrate-* ]] || name=${a#job/}; done
        if [ -n "${FAKE_MIGRATE_POD_GONE:-}" ] && migrate_ended "$name"; then
          echo 'error: timed out waiting for the condition' >&2
          exit 1
        fi
        migrate_said "$name"
        cat -- "$FAKE_DIR/job.$name.said"
        ;;
      # A Dispatch pod's followed log (-f), its last line (--tail=1) or its lines from a second on
      # (--since-time), each behind the kubelet's time for it under --timestamps. FAKE_DIR/livelog.POD,
      # where a part writes one, is the pod's whole log with those times, and livelog.POD.follows says
      # how its next follows go, one a line and each used once: "N stall" gives the log's first N lines
      # and the start of the next, then nothing until it is killed; "N cut" gives them and ends. A
      # follow with no such line gives the whole log and ends once the listing holds the pod no more.
      # With no livelog the log is one line, and a follow ends once it is printed.
      *" -c envoy-dispatch -f "* | *" -c envoy-dispatch --tail=1 --timestamps "* | *" -c envoy-dispatch --since-time="*)
        pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "logs") { print $(i + 1); exit } }' <<<"$*")
        live=$FAKE_DIR/livelog.$pod since="" tail=0 times=false follows=false most=0 how=""
        for a in "$@"; do
          case $a in
            -f) follows=true ;;
            --timestamps) times=true ;;
            --tail=1) tail=1 ;;
            --since-time=*) since=${a#*=} ;;
          esac
        done
        if "$follows" && [ -s "$live.follows" ]; then
          read -r most how <"$live.follows"
          sed -i 1d "$live.follows"
        fi
        if [ -f "$live" ]; then
          cat -- "$live"
        else
          echo 'time=2026-12-22T10:00:00Z level=INFO msg="outbox: published 12"'
        fi | awk -v live="$([ ! -f "$live" ] || echo 1)" -v since="${since%Z}" -v tail="$tail" -v times="$times" -v most="$most" '
          !live { $0 = sprintf("2026-12-22T10:%02d:%02d.000000000Z ", NR / 60, NR % 60) $0 }
          substr($0, 1, 19) < since { next }
          { line = times == "true" ? $0 : substr($0, index($0, " ") + 1) }
          most && NR > most { printf "%s", substr(line, 1, 60); exit }
          !tail { print line }
          END { if (tail) print line }'
        if ! "$follows" || [ "$how" = cut ] || [ ! -f "$live" ]; then exit 0; fi
        while [ "$how" = stall ] || grep -qF "\"$pod\"" "$FAKE_DIR/pods.role.dispatch.json"; do
          [ -d "$FAKE_DIR" ] || break
          read -r -t 0.1 || :
        done <>"$FAKE_DIR/sample-hold"
        ;;
      # A Dispatch pod's log with kubectl's timestamps: FAKE_DIR/podlog.POD where a part writes one.
      *" -c envoy-dispatch --timestamps "*)
        pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "logs") { print $(i + 1); exit } }' <<<"$*")
        [ ! -f "$FAKE_DIR/podlog.$pod" ] || cat -- "$FAKE_DIR/podlog.$pod"
        ;;
      *" -c envoy-listener --limit-bytes="*)
        [ ! -f "$FAKE_DIR/listener-copies" ] || echo 'level=INFO msg="ENVOY_GITHUB_CI_COPIES=on: each CI delivery is also published whole on GitHub'"'"'s lane, notifications.github.<owner>.<repo>.ci.<event>.<action>"'
        ;;
      *" -c envoy-dispatch --previous "*)
        pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "logs") { print $(i + 1); exit } }' <<<"$*")
        printf 'SIGQUIT: quit\ngoroutine 1 [running]: %s\n' "$pod"
        ;;
      *) echo 'fake log line' ;;
    esac
    ;;
  # A port-forward: the lines kubectl prints once it listens, on the port this fake always takes,
  # and then held until it is killed, as kubectl holds one.
  port-forward)
    printf 'Forwarding from 127.0.0.1:14222 -> 4222\nForwarding from [::1]:14222 -> 4222\n'
    exec tail -f /dev/null
    ;;
  cp)
    # A copy into the runner lands under FAKE_DIR/runner, where runner_has reads it, one into the
    # drive's pod under FAKE_DIR/drive, where that pod's execs run, and one into the restore's pod
    # under FAKE_DIR/restore. A link is copied as a link, as kubectl cp's tar copies one. A source
    # that is not there fails, as kubectl cp's does.
    # FAKE_CP_GROWING: a file a writer still appends to, whose copy kubectl cp's tar refuses once
    # the file outgrows the size it read first.
    if [ ! -e "$4" ]; then
      echo "error: $4 doesn't exist in local filesystem" >&2
      exit 1
    fi
    if [ -n "${FAKE_CP_GROWING:-}" ] && [ "$(readlink -f -- "$4")" = "$(readlink -f -- "$FAKE_CP_GROWING")" ]; then
      echo 'error: archive/tar: write too long' >&2
      exit 1
    fi
    case $5 in
      drive-*:*) dst=$FAKE_DIR/drive${5#*:} ;;
      restore-*:*) dst=$FAKE_DIR/restore${5#*:} ;;
      *) dst=$FAKE_DIR/runner${5#*:} ;;
    esac
    mkdir -p "${dst%/*}" && cp -P "$4" "$dst" || exit 1
    ;;
  rollout)
    # FAKE_READYZ_MISSING: a Dispatch pod that is never ready, as a build with the migrate step is on
    # a database the step did not migrate.
    if [ -n "${FAKE_READYZ_MISSING:-}" ] && [[ " $* " == *" rollout status deployment/dispatch"* && " $* " != *" deployment/dispatch-listener "* ]]; then
      echo 'error: timed out waiting for the condition' >&2
      exit 1
    fi
    # FAKE_SERVER_IMAGE: the servers run this image, and are ready only where its own migrate step
    # completed on their database, since a build waits for its own receipts and dashboard.
    if [ -n "${FAKE_SERVER_IMAGE:-}" ] && [[ " $* " == *" rollout status deployment/dispatch"* && " $* " != *" deployment/dispatch-listener "* ]]; then
      db=dispatch
      [[ " $* " != *" deployment/dispatch-rank "* ]] || db=dispatch_rank
      if ! grep -qxF "$db $FAKE_SERVER_IMAGE" "$FAKE_DIR/migrated" 2>/dev/null; then
        echo 'error: timed out waiting for the condition' >&2
        exit 1
      fi
    fi
    if [[ " $* " == *" rollout history deployment/"* ]]; then
      args="$*"
      printf 'deployment.apps/%s\nREVISION  CHANGE-CAUSE\n1         <none>\n2         <none>\n' "${args##*deployment/}"
    fi
    ;;
  set)
    if [[ " $* " == *" set env deployment/listener "* ]]; then
      for setting in "$@"; do
        case $setting in
          ENVOY_GITHUB_CI_COPIES=on) : >"$FAKE_DIR/listener-copies" ;;
          ENVOY_GITHUB_CI_COPIES-) rm -f "$FAKE_DIR/listener-copies" ;;
          ENVOY_CI_VERIFY=*) printf '%s\n' "${setting#*=}" >"$FAKE_DIR/listener-verify" ;;
        esac
      done
    fi
    ;;
  scale)
    if [[ "$* " =~ \ scale\ deployment\ ([^\ ]+)\  ]] && ! grep -qE "(^| )Deployment/${BASH_REMATCH[1]}( |\$)" "$FAKE_DIR/applies-ok.log" 2>/dev/null; then
      echo "Error from server (NotFound): deployments.apps \"${BASH_REMATCH[1]}\" not found" >&2
      exit 1
    fi
    ;;
  wait) ;;
  *)
    echo "fake kubectl: unexpected call: $*" >&2
    exit 1
    ;;
esac
exit 0
EOF

cat >"$bin/gh" <<'EOF'
#!/usr/bin/env bash
# The fake gh: the production repository's two files.
printf '%s\n' "$*" >>"$FAKE_DIR/gh.log"
case $* in
  *contents/dispatch/database.go*) printf 'const (\n\tdatabaseVersion = "POSTGRES_18"\n)\n' ;;
  *contents/dispatch/Pulumi.prod.yaml*) printf 'config:\n  example:listenerImage: ghcr.io/cybermonklabs/legion/envoy@sha256:%064d\n' 1 ;;
  *)
    echo "fake gh: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/curl" <<'EOF'
#!/usr/bin/env bash
# The fake curl: a registry manifest read answers 200 with a digest, or 404 for a ref among
# FAKE_UNPUBLISHED_COMMIT's space-separated refs; a token read answers a token;
# a Dispatch artifact version download (-o OUT) writes FAKE_DIR/parts/<slug>, after it reads the
# bearer header from its standard input; the metadata server's project id answers example-project
# to a read that sends Metadata-Flavor: Google.
url=${*: -1}
case $url in
  */token\?*) echo '{"token": "anonymous"}' ;;
  */api/v1/issues/*/artifacts/*/versions/*)
    cat >/dev/null
    out="" prev=""
    for a in "$@"; do
      [ "$prev" = -o ] && out=$a
      prev=$a
    done
    slug=${url#*/artifacts/}
    cp "$FAKE_DIR/parts/${slug%%/versions/*}" "$out" || exit 22
    ;;
  */manifests/*)
    ref=${url##*/manifests/}
    for unpublished in ${FAKE_UNPUBLISHED_COMMIT:-}; do
      if [ "$ref" = "$unpublished" ]; then
        printf 'HTTP/2 404 \r\n\r\n'
        exit 0
      fi
    done
    if [[ $ref == sha256:* ]]; then
      printf 'HTTP/2 200 \r\ndocker-content-digest: %s\r\n\r\n' "$ref"
    else
      printf 'HTTP/2 200 \r\ndocker-content-digest: sha256:%s\r\n\r\n' "$(printf '%s' "$url" | sha256sum | cut -c1-64)"
    fi
    ;;
  http://metadata.google.internal/computeMetadata/v1/project/project-id)
    [[ " $* " == *" -H Metadata-Flavor: Google "* ]] || {
      echo "fake curl: a metadata server read without Metadata-Flavor: Google: $*" >&2
      exit 22
    }
    echo example-project
    ;;
  *)
    echo "fake curl: unexpected call: $*" >&2
    exit 22
    ;;
esac
EOF

cat >"$bin/probe-envoy-dispatch" <<'EOF'
#!/usr/bin/env bash
# The fake envoy-dispatch a migrate probe's script runs (the fake kubectl's logs): settings writes
# the settings JSON, indented as cmd/dispatch/settings.go writes it, of three settings, the two test
# hooks, DISPATCH_ROLES, DISPATCH_ACCESS_ACCOUNTS, DISPATCH_VERSION_PASS and the eight pool sizes but each of FAKE_SETTINGS_OMIT's space-separated
# names and, where PROBE_LISTS_FINAL is set, DISPATCH_FINAL_METRICS_LOG; FAKE_SETTINGS=fail exits
# 1, empty lists none, and unknown refuses settings as a build from before its settings table does.
# migrate --help answers migrate's usage where PROBE_CARRIES is set, else refuses migrate.
case ${1:-} in
  settings)
    case ${FAKE_SETTINGS:-} in
      fail)
        echo 'envoy-dispatch: settings: write /dev/stdout: broken pipe' >&2
        exit 1
        ;;
      empty) printf '{\n  "settings": []\n}\n' ;;
      unknown)
        echo 'envoy-dispatch: unknown subcommand "settings"; the subcommands are census, stored-order, and envoy-dispatch with no argument serves' >&2
        exit 2
        ;;
      *)
        printf '{\n  "settings": ['
        sep=""
        for name in DISPATCH_LISTEN_HOST DISPATCH_PPROF_PORT DISPATCH_MIGRATE_STEP DISPATCH_TEST_ROUTE_DELAY DISPATCH_TEST_PLANT_ITEM DISPATCH_ROLES DISPATCH_ACCESS_ACCOUNTS DISPATCH_VERSION_PASS \
          DISPATCH_POOL_SIZE_SHARED DISPATCH_POOL_SIZE_ROOMS DISPATCH_POOL_SIZE_ROOM_APPENDS DISPATCH_POOL_SIZE_COMPACTION \
          DISPATCH_POOL_SIZE_EVENT_HORIZON DISPATCH_POOL_SIZE_OUTBOX DISPATCH_POOL_SIZE_TEXT_TREES DISPATCH_POOL_SIZE_LEASES \
          ${PROBE_LISTS_FINAL:+DISPATCH_FINAL_METRICS_LOG}; do
          [[ " ${FAKE_SETTINGS_OMIT:-} " != *" $name "* ]] || continue
          printf '%s\n    {\n      "name": "%s",\n      "required": false,\n      "description": "the fake build'"'"'s setting"\n    }' "$sep" "$name"
          sep=,
        done
        printf '\n  ]\n}\n'
        ;;
    esac
    ;;
  migrate)
    if [ -n "${PROBE_CARRIES:-}" ]; then
      echo 'Usage: envoy-dispatch migrate [--help] | migrate wait [--timeout <duration>]'
      exit 0
    fi
    echo 'envoy-dispatch: unknown subcommand "migrate"; the subcommands are backfill-block-ids, census, stored-order, and envoy-dispatch with no argument serves' >&2
    exit 2
    ;;
  *)
    echo "fake probe-envoy-dispatch: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/go" <<'EOF'
#!/usr/bin/env bash
# The fake go: `go build -o PATH ./loadtest` writes a fake loadgen to PATH, `go build ... -o PATH
# ./cmd/dispatch`, in a directory that holds cmd/dispatch/storedorder.go, a fake envoy-dispatch,
# with GOWORK and CGO_ENABLED recorded in FAKE_DIR/go-dispatch.log, and
# `go build ... -o PATH ./loadtest/browsertype`, in a directory that holds loadtest/browsertype, a
# fake browsertype, recorded so in FAKE_DIR/go-browsertype.log.
out=""
prev=""
for a in "$@"; do
  [ "$prev" = -o ] && out=$a
  prev=$a
done
[ "${1:-}" = build ] && [ -n "$out" ] || {
  echo "fake go: unexpected call: $*" >&2
  exit 1
}
if [ "${*: -1}" = ./loadtest/browsertype ]; then
  [ -d loadtest/browsertype ] || {
    echo "fake go: $PWD holds no loadtest/browsertype" >&2
    exit 1
  }
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-browsertype.log"
  # Its -help lists -protect and -person and names LOADTEST_SIGN_IN_ISSUER, as the driver that signs
  # its peers in does; FAKE_BT_NO_PERSON=1 builds one without -person, as the driver before it
  # connected as people, and FAKE_BT_NO_SIGN_IN=1 one that names no sign-in, as the driver that
  # names its people in a header.
  if [ -n "${FAKE_BT_NO_PERSON:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  elif [ -n "${FAKE_BT_NO_SIGN_IN:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; echo "  -person string"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  else
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; echo "  -person string"; echo "with LOADTEST_SIGN_IN_ISSUER set"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  fi
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./internal/testnats/cmd/fixturebuckets ]; then
  cat >"$out" <<'FIXTUREBUCKETS'
#!/usr/bin/env bash
# The fake fixturebuckets: as the real one, it leaves a server that holds the fixture's marker
# stream (FAKE_DIR/fixture-marker, which the fake nats-box lists and removes) as it is, and on any
# other makes the buckets and the marker. Each run is recorded in fixturebuckets-runs with its
# arguments and the kubectl.log line it came after; a run whose arguments hold
# FAKE_FIXTUREBUCKETS_FAIL fails as a refused stream does.
printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "$*" >>"$FAKE_DIR/fixturebuckets-runs"
if [ -n "${FAKE_FIXTUREBUCKETS_FAIL:-}" ] && [[ " $* " == *" $FAKE_FIXTUREBUCKETS_FAIL "* ]]; then
  echo 'fixturebuckets: provision fixture stream ENVOY_CI_COPIES: insufficient storage resources available' >&2
  exit 1
fi
[ -f "$FAKE_DIR/fixture-marker" ] || : >"$FAKE_DIR/fixture-marker"
FIXTUREBUCKETS
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./cmd/dispatch ]; then
  [ -f cmd/dispatch/storedorder.go ] || {
    echo "fake go: $PWD holds no cmd/dispatch/storedorder.go" >&2
    exit 1
  }
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-dispatch.log"
  cat >"$out" <<'DISPATCH'
#!/usr/bin/env bash
# The fake envoy-dispatch: stored-order records its arguments and DATABASE_URL, then answers as
# FAKE_STORED_ORDER says: clean (the default) or nosummary.
printf 'args %s\nDATABASE_URL %s\n' "$*" "${DATABASE_URL:-}" >>"$FAKE_DIR/stored-order.log"
case ${FAKE_STORED_ORDER:-clean} in
  clean)
    echo 'stored-order: 11111111-1111-4111-8111-111111111111 base=4 updates_checked=9 updates_skipped=3 versions_checked=2 versions_skipped=1 mismatches=0'
    echo 'stored-order: 22222222-2222-4222-8222-222222222222 base=0 updates_checked=5 updates_skipped=0 versions_checked=1 versions_skipped=0 mismatches=0'
    echo 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0'
    ;;
  nosummary)
    echo 'stored-order: open database: failed to connect: connection refused' >&2
    exit 1
    ;;
esac
DISPATCH
  chmod +x "$out"
  exit 0
fi
cat >"$out" <<'LOADGEN'
#!/usr/bin/env bash
# up's check that loadgen mints (loadgen_mints): oidc-mint -h prints its usage without adding a
# subcommand to loadgen.log.
if [ "$*" = "oidc-mint -h" ]; then
  echo 'usage: loadgen oidc-mint -issuer <url> -audience <aud> -lifetime <duration> -sub <subject>=<file> [-sub <subject>=<file>]...' >&2
  exit 0
fi
printf '%s\n' "$*" >>"$FAKE_DIR/loadgen.log"
if [ "$1" = replay-plan ]; then
  jq -nc '$ARGS.positional' --args -- "$@" >>"$FAKE_DIR/plan-argv.jsonl"
  plan="" share=1 prev=""
  for a in "$@"; do
    [ "$prev" != -plan ] || plan=$a
    [ "$prev" != -share ] || share=$a
    prev=$a
  done
  if [ -n "$plan" ] && ! jq -e --argjson s "$share" '(.share // 1) == $s' "$plan" >/dev/null; then
    echo "fake loadgen: -plan $plan is of another share than $share" >&2
    exit 1
  fi
fi
if [ "${FAKE_LOADGEN_FAIL:-}" = "$1" ]; then
  echo "fake loadgen: $1 failed" >&2
  exit 1
fi
out="" prev=""
for a in "$@"; do
  [ "$prev" = -out ] && out=$a
  prev=$a
done
if [ "$1" = pod-clocks ]; then
  printf 'GOMAXPROCS=%s GOMEMLIMIT=%s\n' "${GOMAXPROCS:-}" "${GOMEMLIMIT:-}" >>"$FAKE_DIR/pod-clock-runtime"
  [[ ${GOMAXPROCS:-} =~ ^[1-9][0-9]*$ ]] && [ -n "${GOMEMLIMIT:-}" ] || {
    echo "fake loadgen: pod-clocks requires holder runtime limits" >&2
    exit 2
  }
  ready="" stop="" prev=""
  for a in "$@"; do
    [ "$prev" != -ready ] || ready=$a
    [ "$prev" != -stop ] || stop=$a
    prev=$a
  done
  jq -n '{schema:1,namespace:"test-copy",start_resource_version:"100",end_resource_version:"200",watch_complete:true,pods:[]}' >"$out"
  : >"$ready"
  while [ ! -e "$stop" ]; do sleep 0.01; done
  printf '%s\n' stopped >>"$FAKE_DIR/pod-clock-stops"
  exit 0
fi
case $1 in
  sample-filter)
    sample=""
    for ((n=2; n<=$#; n++)); do [ "${!n}" != -sample ] || { n=$((n+1)); sample=${!n}; }; done
    # FAKE_SAMPLE_FILTER_REFUSE: a refusal that quotes the sample it refused, as a parser's error may.
    if [ -n "${FAKE_SAMPLE_FILTER_REFUSE:-}" ]; then cat "$sample"; cat "$sample" >&2; exit 1; fi
    jq '.lines |= map(if type == "object" then {time,message,duration} else sub(" caller=private"; "") | sub(" address=private"; "") | sub(" peer=private"; "") | sub(" user_agent=private"; "") end)' "$sample"
    ;;
  replay-creator-sql)
    [ "$2" = -seed-dump-sha256 ] && [ -n "$3" ] || exit 2
    printf '%s\n' "-- replay fixture preparation $3"
    ;;
  trigger-sql) printf '%s\n' '-- the commit-time trigger of loadgen trigger-sql' ;;
  open-docs-reading) cat -- "$FAKE_OPEN_DOCS_EMBEDDED" ;;
  replay-input)
    case $2 in
      manifest) cat -- "$FAKE_REPLAY_MANIFEST" ;;
      residual) cat -- "$FAKE_REPLAY_RESIDUAL" ;;
      *) exit 1 ;;
    esac
    ;;
  # The stand-ins' -describe: the answer time each applies, the sample's day and source, its count
  # of lines and a fixed p50 and p95, or the fallback at -latency (loadgen's default where none is
  # given) for -no-record's words; stub-chat's, of its two routes, and stub-embed's, of its meaning
  # searches and its document embedding calls (always the fallback at -documents-latency), by the
  # key stand-ins.json names each by.
  stub-chat | stub-merge-window | stub-broker | stub-embed | stub-identity | stub-file-store)
    declare -A given=()
    prev=""
    for a in "$@"; do
      case $prev in -sample | -gateway-sample | -no-record | -gateway-no-record | -latency | -gateway-latency | -documents-latency) given[$prev]=$a ;; esac
      prev=$a
    done
    # answer PREFIX DEFAULT: the answer time of one route, its flags named with PREFIX.
    answer() {
      if [ -n "${given[-$1sample]:-}" ]; then
        jq -c '{answer_time: "sample", day, source, answers: (.lines | length), p50_seconds: 1.2, p95_seconds: 3.4}' "${given[-$1sample]}"
      else
        jq -cn --arg l "${given[-$1latency]:-$2}" --arg w "${given[-$1no-record]:-no sample was given}" '{answer_time: "fallback", latency: $l, why: $w}'
      fi
    }
    case $1 in
      stub-chat)
        chat=$(answer "" 1s) && model_gateway=$(answer gateway- 5s) || exit 1
        printf '{"chat":%s,"model_gateway":%s}\n' "$chat" "$model_gateway"
        ;;
      stub-embed)
        embed=$(answer "" 0s) || exit 1
        jq -cn --argjson e "$embed" --arg l "${given[-documents-latency]:-0s}" \
          '{embed: $e, embed_documents: {answer_time: "fallback", latency: $l, why: "production logs no line of a document embedding call"}}'
        ;;
      *) answer "" 1s || exit 1 ;;
    esac
    ;;
  # The Legion daemons' stand-in's -describe: its sample's answer time (its count of lines and a
  # fixed p50 and p95) and each project its lines name, at fixed rates.
  stub-legion)
    sample="" prev=""
    for a in "$@"; do
      [ "$prev" != -sample ] || sample=$a
      prev=$a
    done
    jq -c '{legion: {answer_time: "sample", day, source, answers: (.lines | length), p50_seconds: 1.2, p95_seconds: 2.4},
      projects: ([.lines[] | capture("project=(?<p>[A-Z][A-Z0-9]+)").p] | unique | map({project: ., events_per_day: 86400, whole_reads_per_day: 2, issues: 100}))}' "$sample" || exit 1
    ;;
  # The fake plan-docs: the seed's spec documents, each with the planned versions
  # FAKE_PLAN_VERSIONS names (whitespace-separated, in the seed's order; 100 for the rest), most
  # versions first, the first -top of them; with -json the objects, else one artifact id per line.
  plan-docs)
    seed="" top=20 json=false prev=""
    for a in "$@"; do
      case $prev in
        -seed) seed=$a ;;
        -top) top=$a ;;
      esac
      [ "$a" != -json ] || json=true
      prev=$a
    done
    jq -r --argjson top "$top" --argjson json "$json" --arg counts "${FAKE_PLAN_VERSIONS:-}" '
      ($counts | split(" ") | map(select(. != "") | tonumber)) as $c
      | [.issues[] | .artifact_id] | to_entries
      | map(($c[.key] // 100) as $v | {artifact: .value, edits: ($v - ($v / 3 | floor)), uploads: ($v / 3 | floor), versions: $v})
      | sort_by(-.versions, .artifact) | .[:$top]
      | if $json then tojson else map(.artifact) | .[] end' "$seed"
    ;;
  # pod-cpu: the database's CPU of the step's window, written as <step>/db-cpu.json (C1's shape,
  # the pod's source), from the samples file it is given, which it records in pod-cpu.log.
  pod-cpu)
    step="" samples="" prev=""
    for a in "$@"; do
      case $prev in
        -step) step=$a ;;
        -samples) samples=$a ;;
      esac
      prev=$a
    done
    printf '%s %s\n' "$step" "$samples" >>"$FAKE_DIR/pod-cpu.log"
    [ -n "$step" ] && echo '{"source": "pod", "metric": "pod/postgres-0/postgres cpu usage over cpu limit", "instance": "postgres-0", "limit_cores": 32, "points": [0.1], "samples": 12}' >"$step/db-cpu.json"
    ;;
  series-sessions) echo 400 ;;
  replay-unpack)
    # The bundle: its meta, and FAKE_DIR/bundle-fixture's files (state.json, window.jsonl) when the
    # test wrote them.
    mkdir -p "$out"
    echo '{"project": "FAKE"}' >"$out/bundle.meta.json"
    [ ! -d "$FAKE_DIR/bundle-fixture" ] || cp "$FAKE_DIR/bundle-fixture"/* "$out/"
    ;;
  replay-verify-bundle) echo '{"bundle_meta_sha256": "feed", "files": 1}' ;;
  tables) [ -z "$out" ] || echo '# Load test tables' >"$out" ;;
  curves)
    mkdir -p "$out"
    echo '# Scaling curves' >"$out/CURVES.md"
    echo '# Knees' >"$out/KNEES.md"
    : >"$out/refine.txt"
    ;;
  codepaths) echo '# Code paths' >"$out/CODEPATHS.md" ;;
  # The fake oidc-mint: for each -sub <subject>=<file>, a token of the shape loadgen's own writes
  # (three dot-joined segments), or FAKE_MINT_TOKEN's, written to that file by printf, a builtin, so
  # the token is in no argument the jq stand-in could record in part path. It then prints the
  # key id and point (43 base64url characters each).
  oidc-mint)
    prev=""
    for a in "$@"; do
      [ "$prev" != -sub ] || printf '%s' "${FAKE_MINT_TOKEN-fake-jose-header.fake-mint-claims.fake-mint-signature}" >"${a#*=}"
      prev=$a
    done
    printf '{"kid":"%s","x":"%s","y":"%s"}\n' "$(printf 'K%.0s' {1..43})" "$(printf 'X%.0s' {1..43})" "$(printf 'Y%.0s' {1..43})"
    ;;
  # The fake drive, loadgen open-docs as the drive's pod runs it (the fake kubectl maps that pod's
  # /work to FAKE_DIR/drive/work): it records how its token reached it (the file's mode, its
  # directory's mode and its content) in FAKE_DIR/drive-credentials, prints the holding line,
  # writes open-docs.json from the -mix rows, or with no -mix from the reading the binary embeds
  # (FAKE_OPEN_DOCS_EMBEDDED, the committed file), -multiple times, and exits 0.
  # FAKE_DRIVE_PARTIAL syncs one socket alone: the drive prints the warm-up's end line of a hold
  # short of its sockets, never the holding line, and its report has no holding_at.
  # FAKE_DRIVE_SAMPLED=FILE holds until FILE holds a good sample, at most 60 s.
  # FAKE_DRIVE_UNTIL_TERM holds until the drive's SIGTERM, at most 60 s.
  open-docs)
    mix="" token_file="" multiple=1 prev=""
    for a in "$@"; do
      case $prev in
        -mix) mix=$a ;;
        -token-file) token_file=$a ;;
        -multiple) multiple=$a ;;
      esac
      prev=$a
    done
    mkdir -p "$out"
    dir_mode=$(stat -c %a "${token_file%/*}")
    case $dir_mode in ????) dir_mode=${dir_mode#?} ;; esac
    printf '%s %s %s\n' "$(stat -c %a "$token_file")" "$dir_mode" "$(cat "$token_file")" >>"$FAKE_DIR/drive-credentials"
    mix_file=$mix
    [ -n "$mix" ] || mix=$FAKE_OPEN_DOCS_EMBEDDED mix_file="${FAKE_OPEN_DOCS_EMBEDDED##*/} (embedded)"
    docs=$(jq -c --argjson m "$multiple" '[range($m) as $c | .rows | to_entries[]
      | {id: "doc-\($c)-\(.key)", row: .key, target_bytes: .value.bytes, stored_bytes: .value.bytes, sockets: .value.sockets}]' "$mix")
    echo "open-docs: seeding $(jq length <<<"$docs") documents" >&2
    if [ -n "${FAKE_DRIVE_PARTIAL:-}" ]; then
      printf "open-docs: holding 1 of %s documents, 1 of %s sockets at the warm-up's end\n" "$(jq length <<<"$docs")" "$(jq 'map(.sockets) | add' <<<"$docs")"
    else
      printf 'open-docs: holding %s documents, %s sockets\n' "$(jq length <<<"$docs")" "$(jq 'map(.sockets) | add' <<<"$docs")"
    fi
    # Keep the drive alive on TERM until it writes open-docs.json.
    termed=""
    trap 'termed=1' TERM
    for ((naps = 0; naps < 1200; naps++)); do
      if [ -f "$FAKE_DIR/drive-end" ]; then
        [ "$(cat "$FAKE_DIR/drive-end")" = done ] || exit 1
        break
      fi
      if [ -n "${FAKE_DRIVE_SAMPLED:-}" ]; then
        ! grep -qF '"error":""' "$FAKE_DRIVE_SAMPLED" 2>/dev/null || break
      elif [ -n "${FAKE_DRIVE_UNTIL_TERM:-}" ]; then
        [ -z "$termed" ] || break
      else
        break
      fi
      sleep 0.05
    done
    now=$(date -u +%Y-%m-%dT%H:%M:%S.000000Z)
    jq -n --argjson docs "$docs" --argjson m "$multiple" --arg mix "$mix_file" --arg now "$now" --arg partial "${FAKE_DRIVE_PARTIAL:-}" '{multiple: $m, mix_file: $mix,
      warmup_s: 300, duration_s: 3600, person_prefix: "opendocs", started: $now, holding_at: (if $partial == "" then $now else null end), ended: $now, documents: $docs,
      sockets: [$docs[] as $d | range($d.sockets) as $k | {doc: $d.id, caller: "opendocs-\($d.id)-\($k)", process: "dispatch-5d9c", opened: $now, closed: $now}]}' \
      >"$out/open-docs.json"
    exit 0
    ;;
  # The fake open-docs-series: series.json in -out, its target the -drive report's documents, its
  # window -from and -to (else fixed times), two readings of the drive's documents, and one Dispatch
  # process whose peak is 2 GiB of its 32 GiB limit.
  open-docs-series)
    drive="" from=2026-12-02T10:05:00Z to=2026-12-02T11:05:00Z prev=""
    for a in "$@"; do
      case $prev in
        -drive) drive=$a ;;
        -from) from=$a ;;
        -to) to=$a ;;
      esac
      prev=$a
    done
    jq --arg from "$from" --arg to "$to" '(.documents | length) as $t | {schema: 1, kind: "run", source: "cloud-logging",
      cadence_s: {memory: 15, documents: 15}, target: $t, measured: {from: $from, to: $to},
      drive: {caller_prefix: .person_prefix, seeded_at: .started, started: .started, warmup_s: .warmup_s, duration_s: .duration_s,
        sockets: (.sockets | length), lines_missing: 0},
      documents: [{at: $from, all: ($t + 2), drive: $t}, {at: $to, all: ($t + 1), drive: ($t - 1)}],
      processes: [{name: "dispatch-5d9c", first: $from, last: $to, ended: "running",
        readings: [{at: $from, working_set: 1073741824, limit: 34359738368}, {at: $to, working_set: 2147483648, limit: 34359738368}]}]}' \
      "$drive" >"$out/series.json"
    ;;
  # The fake open-docs-judge: its lines on stdout and in -out's judge.txt, and its verdict in
  # open-docs-judge.json.
  open-docs-judge)
    verdict=pass
    lines=$(printf '%s\n' "documents: the drive's documents: lowest 69 of the target 70 — $verdict" \
      'dispatch-5d9c: peak 2147483648 of 34359738368 (6.25%) at 2026-12-02T11:05:00Z' "verdict: ${verdict^^}")
    printf '%s\n' "$lines"
    if [ -n "$out" ]; then
      printf '%s\n' "$lines" >"$out/judge.txt"
      jq -n --arg v "$verdict" '{verdict: $v, clauses: []}' >"$out/open-docs-judge.json"
    fi
    ;;
esac
exit 0
LOADGEN
chmod +x "$out"
EOF

cat >"$bin/git" <<'EOF'
#!/usr/bin/env bash
# The fake git: the git store holds a commit SHA when FAKE_DIR/git-trees/SHA lists its tree's files,
# and its tree holds each listed file and each directory above one, each file empty unless
# FAKE_DIR/git-files/SHA/<path> holds its content; `cat-file -p SHA:PATH` prints a file, and
# `archive SHA PATH...` writes a tar of those files under the PATHs. `diff A B [-- PATH...]` prints
# FAKE_DIR/git-diffs/A..B, the whole patch, or none where there is no such file; with --name-only,
# the name of each of its files, or of each that a PATH names or holds. The checkout's head is
# FAKE_DIR/git-head's commit (`rev-parse HEAD^{commit}`), a commit's parents are FAKE_DIR/git-parents/SHA's
# words, `rev-list --parents -n 1 SHA` adds them to SHA, `rev-list --first-parent --min-parents=2 -n 1 SHA`
# prints the first commit with two or more parents on SHA's first-parent line, `merge-base --is-ancestor A B`
# exits 0 where A is B or one of its ancestors, 1 where not, and 128 where B is refs/remotes/origin/main and
# FAKE_DIR/git-main-ref, the commit it names, is missing, and `rev-parse SHA:PATH` gives a file its tree
# holds a blob id, its content's sha256.
printf '%s\n' "$*" >>"$FAKE_DIR/git.log"
[ "${1:-}" != -C ] || shift 2
case ${1:-} in
  rev-parse)
    obj=${!#}
    case $obj in
      'HEAD^{commit}') cat -- "$FAKE_DIR/git-head" 2>/dev/null ;;
      *:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && grep -qxF -- "$path" "$tree" || exit 1
        content=$FAKE_DIR/git-files/${obj%%:*}/$path
        if [ -f "$content" ]; then sha256sum <"$content" | cut -d' ' -f1; else printf '' | sha256sum | cut -d' ' -f1; fi
        ;;
      *) exit 1 ;;
    esac
    ;;
  merge-base)
    [ "$2" = --is-ancestor ] || {
      echo "fake git: unexpected call: $*" >&2
      exit 1
    }
    from=$4
    if [ "$from" = refs/remotes/origin/main ]; then
      from=$(cat -- "$FAKE_DIR/git-main-ref" 2>/dev/null) || {
        echo "fatal: Not a valid object name $4" >&2
        exit 128
      }
    fi
    todo=("$from")
    while ((${#todo[@]} > 0)); do
      c=${todo[0]}
      todo=("${todo[@]:1}")
      [ "$c" != "$3" ] || exit 0
      if [ -f "$FAKE_DIR/git-parents/$c" ]; then
        read -r -a more <"$FAKE_DIR/git-parents/$c"
        todo+=("${more[@]}")
      fi
    done
    exit 1
    ;;
  rev-list)
    if [ "$2" = --first-parent ]; then
      c=${!#}
      while [ -f "$FAKE_DIR/git-parents/$c" ]; do
        read -r -a more <"$FAKE_DIR/git-parents/$c"
        ((${#more[@]} < 2)) || break
        c=${more[0]}
      done
      ((${#more[@]} < 2)) || printf '%s\n' "$c"
      exit 0
    fi
    printf '%s' "${!#}"
    [ ! -f "$FAKE_DIR/git-parents/${!#}" ] || printf ' %s' "$(cat -- "$FAKE_DIR/git-parents/${!#}")"
    printf '\n'
    ;;
  cat-file)
    obj=$3
    case $2:$obj in
      -e:*'^{commit}') [ -f "$FAKE_DIR/git-trees/${obj%'^{commit}'}" ] ;;
      -e:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && { grep -qxF -- "$path" "$tree" || awk -v p="$path/" 'index($0, p) == 1 { f = 1 } END { exit !f }' "$tree"; }
        ;;
      -p:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && grep -qxF -- "$path" "$tree" || {
          echo "fatal: path '$path' does not exist in '${obj%%:*}'" >&2
          exit 128
        }
        content=$FAKE_DIR/git-files/${obj%%:*}/$path
        [ ! -f "$content" ] || cat -- "$content"
        ;;
      *) exit 1 ;;
    esac
    ;;
  archive)
    [ -f "$FAKE_DIR/git-trees/$2" ] || {
      echo "fatal: not a valid object name $2" >&2
      exit 128
    }
    d=$(mktemp -d)
    while read -r p; do
      mkdir -p "$d/${p%/*}" && : >"$d/$p"
      [ ! -f "$FAKE_DIR/git-files/$2/$p" ] || cp -- "$FAKE_DIR/git-files/$2/$p" "$d/$p"
    done <"$FAKE_DIR/git-trees/$2"
    tar -C "$d" -cf - "${@:3}"
    rc=$?
    rm -rf "$d"
    exit "$rc"
    ;;
  diff)
    shift
    names=false pair=() paths=()
    while [ $# -gt 0 ]; do
      case $1 in
        --name-only) names=true ;;
        --) shift; paths=("$@"); break ;;
        -*) ;;
        *) pair+=("$1") ;;
      esac
      shift
    done
    patch=$FAKE_DIR/git-diffs/${pair[0]}..${pair[1]}
    [ -f "$patch" ] || exit 0
    if ! "$names"; then
      cat -- "$patch"
      exit 0
    fi
    sed -n 's|^diff --git a/\([^ ]*\) b/.*$|\1|p' "$patch" | while IFS= read -r p; do
      ((${#paths[@]} > 0)) || { printf '%s\n' "$p"; continue; }
      for want in "${paths[@]}"; do
        [[ $p != "$want"* ]] || { printf '%s\n' "$p"; break; }
      done
    done
    ;;
  *)
    echo "fake git: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/uv" <<'EOF'
#!/usr/bin/env bash
case ${!#} in
  *copy_stream*) exec cat ;;
esac
EOF

cat >"$bin/dispatch" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF

cat >"$bin/hostname" <<'EOF'
#!/usr/bin/env bash
echo test-worker-0
EOF

cat >"$bin/sleep" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s %s\n' "\$PPID" "\$*" >>"\$FAKE_DIR/naps.log"
if [ "\$*" = 60 ] && [ -n "\${FAKE_SLEEP_GATE:-}" ]; then
  until [ -e "\$FAKE_SLEEP_GATE" ] || [ ! -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
fi
if [ "\$*" = "\${FAKE_SLEEP_HOLD:-}" ] && grep -qxF -- "\$*" "\$FAKE_DIR/sleep.log" 2>/dev/null; then
  while [ -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
  exit 0
fi
if [ "\$*" = 3 ] || [[ " \${FAKE_FAST_SLEEP:-none} " == *" \$* "* ]]; then
  printf '%s\n' "\$*" >>"\$FAKE_DIR/sleep.log"
  # One writer at a time (flock), and each new second published whole by a rename, so a wait that
  # reads the clock while another process's wait moves it never reads it empty or half written,
  # and two waits that move it at once lose neither's seconds.
  if [ -f "\$FAKE_DIR/clock" ] && [[ \$* =~ ^[0-9]+\$ ]]; then
    {
      flock 9
      printf '%s\n' "\$((\$(<"\$FAKE_DIR/clock") + \$*))" >"\$FAKE_DIR/clock.\$\$"
      mv -f -- "\$FAKE_DIR/clock.\$\$" "\$FAKE_DIR/clock"
    } 9>>"\$FAKE_DIR/clock.lock"
  fi
  exit 0
fi
exec $real_sleep "\$@"
EOF

real_jq=$(PATH=$real_path command -v jq)
cat >"$tmp/jq-stand-in" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s\n' "\$*" >>"\$FAKE_DIR/jq-argv.log"
if [ -n "\${FAKE_DAEMON_START_NAPS:-}" ] && [[ \${!#} == */state.json ]]; then
  case \$(tr '\0' ' ' <"/proc/\$PPID/cmdline" 2>/dev/null) in
    *" _heartbeat --namespace "*) held=heartbeat ;;
    *" _sampler --namespace "*) held=sampler ;;
    *) held="" ;;
  esac
  run_dir=\${!#}
  run_dir=\${run_dir%/state.json}
  if [ -n "\$held" ] && [ ! -e "\$run_dir/\$held.pid" ] && ! grep -qxF -- "\$held \$run_dir" "\$FAKE_DIR/daemon-start-holds" 2>/dev/null; then
    printf '%s %s\n' "\$held" "\$run_dir" >>"\$FAKE_DIR/daemon-start-holds"
    # The waiter: up from jq's parent past every process that runs the daemon's command line (the
    # daemon, and a subshell of it where the call is a command substitution).
    waiter=\$PPID
    while tr '\0' ' ' <"/proc/\$waiter/cmdline" 2>/dev/null | grep -q -- " _\$held --namespace "; do
      stat=\$(<"/proc/\$waiter/stat")
      read -r _ waiter _ <<<"\${stat##*) }"
    done
    naps() { awk -v p="\$waiter" '\$1 == p { n++ } END { print n + 0 }' "\$FAKE_DIR/naps.log" 2>/dev/null || echo 0; }
    from=\$(naps)
    released=gone
    while [ -d "/proc/\$waiter" ] && [ -d "\$FAKE_DIR" ]; do
      n=\$(naps)
      if ((n >= from + FAKE_DAEMON_START_NAPS)); then released=\$((n - from)); break; fi
      $real_sleep 0.01
    done
    [ ! -d "\$FAKE_DIR" ] || printf '%s %s %s\n' "\$held" "\$run_dir" "\$released" >>"\$FAKE_DIR/daemon-start-releases"
  fi
fi
exec $real_jq "\$@"
EOF
chmod +x "$bin"/* "$tmp/jq-stand-in"

export FAKE_DIR=$fake FAKE_NS=$ns FAKE_OPEN_DOCS_EMBEDDED=$here/../open-docs-2026-11-30.json
export FAKE_REPLAY_MANIFEST=$here/../replay-2026-10-26.json FAKE_REPLAY_RESIDUAL=$here/replay-residual.md
export LOADTEST_CLUSTER_ROOT=$tmp/root
export POD_UID=00000000-1111-2222-3333-444444444444 LEGION_ISSUE=TEST-1
export PATH="$bin:$PATH"
unset FAKE_SAMPLE FAKE_CP_GROWING FAKE_LOADGEN_FAIL FAKE_QUIET FAKE_STORED_ORDER \
  FAKE_FAST_SLEEP FAKE_TYPING_RC \
  FAKE_PG_DF_SEQ FAKE_PG_DF_DELAY FAKE_RC_UNTIL_STOP FAKE_RC_UNTIL_KILL \
  FAKE_RUNNER_EXEC_FAIL FAKE_RUNNER_EXEC_FAIL_AT_STOP FAKE_RUNNER_EXEC_FAIL_AT_KILL FAKE_RUNNER_EXEC_FAIL_AT_START \
  FAKE_SLEEP_GATE FAKE_SLEEP_GATE_SECONDS FAKE_SLEEP_GATE_FROM FAKE_SLEEP_HOLD FAKE_SAMPLER_LOOKUP_GATE \
  FAKE_IDENTITY_ANSWER FAKE_LISTENER_NO_PRINCIPAL FAKE_MINT_TOKEN FAKE_LOADGEN_NO_MINT FAKE_DAEMON_START_NAPS \
  FAKE_DRIVE_HOLD FAKE_DRIVE_SAMPLED FAKE_DRIVE_UNTIL_TERM FAKE_DRIVE_NO_HOLD FAKE_DRIVE_RC FAKE_DRIVE_LOST FAKE_DRIVE_LOST_ON FAKE_JUDGE_RC FAKE_JUDGE_INPUT_FAIL FAKE_METADATA_FAIL \
  FAKE_DRIVE_POD_WAIT_POLLS FAKE_REPLAY_NULL_DEFAULT FAKE_UV_FETCH \
  FAKE_MIGRATE FAKE_MIGRATE_IMAGE FAKE_MIGRATE_POLLS FAKE_MIGRATE_FAIL FAKE_MIGRATE_FAIL_JOBS FAKE_MIGRATE_FAIL_REASON FAKE_MIGRATE_POD_GONE FAKE_MIGRATE_KILLED FAKE_MIGRATE_LOG FAKE_NO_FINAL_METRICS_IMAGE FAKE_READYZ_MISSING FAKE_SERVER_IMAGE FAKE_RC_FAIL_JOB \
  CLUSTER_TEST_OVERRIDE CLUSTER_TEST_JQ_FAULT FAKE_KILL_REMOVES CLUSTER_TEST_REFUSE \
  FAKE_HUB_DF_DIR FAKE_HUB_DF_FAIL FAKE_HUB_PVCS FAKE_PVCS FAKE_PVCS_FILE FAKE_QUOTA_JSON FAKE_QUOTA_FORBIDDEN FAKE_RUN_OBJECTS_FAIL FAKE_EVENTS_FAIL \
  FAKE_POD_WATCH_FAIL FAKE_POD_WATCH_ERROR FAKE_SAMPLE_FILTER_REFUSE FAKE_DELIVERY_SETTINGS_FAIL \
  FAKE_CI_LANE FAKE_CI_LANE_VIEW FAKE_CI_LANE_OWNERS FAKE_CI_LANE_FAIL FAKE_CI_LANE_SERVE_READS FAKE_CI_LANE_BACKFILL_RUNS \
  FAKE_CI_BACKFILL_RC FAKE_CI_LANE_EMPTY_BY_WINDOW FAKE_CI_LANE_MODE_BY_WINDOW FAKE_CI_LANE_GUARD FAKE_FIXTUREBUCKETS_FAIL \
  FAKE_HEALTHZ_COMMIT FAKE_HEALTHZ_OUTBOX FAKE_HEALTHZ_NO_OUTBOX FAKE_ATTRIBUTION_GIVEN FAKE_ATTRIBUTION_STAGED FAKE_CI_REPAIRS LOADTEST_CLUSTER_COMMIT FAKE_DRIVE_PARTIAL FAKE_SETTINGS FAKE_SETTINGS_OMIT \
  FAKE_NO_PROBE_PROJECTS FAKE_PRIVATE_PROJECT FAKE_RANK_DEPLOYMENT FAKE_RANK_CLONE_FAILS FAKE_RANK_LOCK_LOST FAKE_RANK_LOG_LOST FAKE_LOG_PARAMETERS_KEPT FAKE_PG_LOG_SHORT FAKE_PG_SESSIONS FAKE_EXEC_RAW \
  FAKE_SCRUB_PROJECTS FAKE_SCRUB_RULES_CHANGED \
  FAKE_PRODUCTION_LISTENER FAKE_PRODUCTION_DISPATCH_LISTENER FAKE_PRODUCTION_REFUSED FAKE_SENDER_ENDED_EARLY
unset OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID
export DISPATCH_URL=http://dispatch.invalid DISPATCH_TOKEN_FILE=$fake/token
export LOADTEST_REPLAY_ISSUE=INFRA-639
echo fake-token >"$fake/token"
(
  # shellcheck source=packages/envoy/loadtest/common.sh
  source "$here/../common.sh"
  printf '%s' "$SEED_COUNTS_SQL"
) >"$fake/seed-counts.sql"

readonly commit_ok=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
mkdir -p "$fake/git-trees"
so_files=(packages/envoy/internal/dispatch/docs/storedorder.go packages/envoy/cmd/dispatch/storedorder.go)
so_registry=packages/envoy/cmd/dispatch/subcommands.go
so_opener='var subcommands = []subcommand{'
so_census=$'\t{"census", func(ctx context.Context, _ []string, env settingValues, stdout, stderr io.Writer) int {\n\t\treturn census(ctx, env.get("DATABASE_URL"), stdout, stderr)\n\t}},'
so_entry=$'\t{"stored-order", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {\n\t\treturn storedOrder(ctx, args, env.get("DATABASE_URL"), stdout)\n\t}},'
fake_tree() {
  local sha=$1 table=$2
  shift 2
  printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go "$so_registry" "$@" >"$fake/git-trees/$sha"
  mkdir -p "$fake/git-files/$sha/${so_registry%/*}"
  printf 'package main\n\n%s\n' "$table" >"$fake/git-files/$sha/$so_registry"
}
fake_tree "$commit_ok" "$(printf '%s\n' "$so_opener" "$so_census" "$so_entry" '}')" "${so_files[@]}"
readonly commit_bt=abababababababababababababababababababab
printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go packages/envoy/loadtest/browsertype/main.go >"$fake/git-trees/$commit_bt"
jq -n '{window_start: "2026-10-28T10:00:00Z", window_end: "2026-10-28T10:01:00Z"}' >"$fake/stepdir/meta.json"
echo '{"config": {"step": "fake"}}' >"$fake/stepdir/summary.json"
printf 'heap profile: fake\n# runtime.MemStats\n# HeapInuse = 1\n' >"$fake/stepdir/heap.txt"

mkdir -p "$fake/parts"
for slug in fake-replay-tar-zst-part00 fake-replay-tar-zst-part01 fake-seed-dump-part00; do
  head -c 3000 /dev/urandom >"$fake/parts/$slug"
done

manifest_entry() {
  jq -n --arg f "$1" --arg s "$2" --arg sha "$(sha256sum <"$fake/parts/$2" | cut -d' ' -f1)" --argjson b "$(stat -c %s "$fake/parts/$2")" \
    '{file: $f, slug: $s, version: 1, bytes: $b, sha256: $sha}'
}

write_manifest() {
  jq -n --argjson b0 "$(manifest_entry fake-replay.tar.zst.part00 fake-replay-tar-zst-part00)" \
    --argjson b1 "$(manifest_entry fake-replay.tar.zst.part01 fake-replay-tar-zst-part01)" \
    --argjson s0 "$(manifest_entry fake-seed.dump.part00 fake-seed-dump-part00)" \
    --arg tar "$(cat "$fake/parts/fake-replay-tar-zst-part00" "$fake/parts/fake-replay-tar-zst-part01" | sha256sum | cut -d' ' -f1)" \
    --arg dump "$(sha256sum <"$fake/parts/fake-seed-dump-part00" | cut -d' ' -f1)" \
    '{schema: 1, project: "FAKE", window: {from: "2026-10-26T22:55:00Z", to: "2026-10-26T23:34:00Z"},
      bundle: {tar_zst_sha256: $tar, parts: [$b0, $b1]},
      seed: {dump_sha256: $dump, migration: 121,
        check: {passed: true, version_size_mismatches: 0, anchors_outside_logged_block: 0}, parts: [$s0]}}' >"$1"
}
readonly seeded=$fake/replay-seeded.json
write_manifest "$seeded"

write_pods() {
  local role roles
  local filter='if $role == "" then . else .items |= map(select(.metadata.labels["dispatch-loadtest/role"] == $role)) end'
  jq -n --argjson r "${1:-0}" --arg reason "${2:-}" --arg rp "$runner_pod" '
    def c($name): {name: $name, restartCount: 0, lastState: {}};
    def pod($name; $role; $containers): {metadata: {name: $name, uid: ("uid-" + $name), labels: {"dispatch-loadtest/role": $role}},
      spec: {nodeName: "node-1", containers: [$containers[] | {name, image: "example.io/x@sha256:00", resources: {}}]},
      status: {phase: "Running", containerStatuses: $containers}};
    {items: [
      (pod("dispatch-5d9c"; "dispatch"; [{name: "envoy-dispatch", restartCount: $r,
        lastState: (if $reason == "" then {} else {terminated: {reason: $reason}} end)}, c("pprof")])
        | .metadata.labels += {"dispatch-loadtest/deployment": "dispatch", "dispatch-loadtest/api": "true"}),
      pod("postgres-0"; "postgres"; [c("postgres") + {state: {running: {startedAt: "2026-12-20T09:00:00Z"}}}]),
      pod("nats-0"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-1"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-2"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-box-7f6d"; "nats-box"; [c("nats-box")]),
      pod("listener-6b8f"; "listener"; [c("envoy-listener")]),
      pod("dispatch-listener-7d4c"; "dispatch-listener"; [c("envoy-listener")]),
      pod($rp; "runner"; [c("runner")])]}' >"$fake/pods.json"
  roles=$(jq -r '[.items[].metadata.labels["dispatch-loadtest/role"]] | unique[]' "$fake/pods.json")
  while IFS= read -r role; do
    jq --arg role "$role" "$filter" "$fake/pods.json" >"$fake/pods.role.$role.json"
  done <<<"$roles"
  jq --arg role '__missing__' "$filter" "$fake/pods.json" >"$fake/pods-empty.json"
}

split_pods() {
  jq --arg image "${1:-example.io/x@sha256:00}" '.items |= (map(select(.metadata.labels["dispatch-loadtest/role"] != "dispatch")) + [
    {name: "dispatch-a1", uid: "00000000-0000-4000-8000-000000000001", d: "dispatch", api: "true"},
    {name: "dispatch-a2", uid: "00000000-0000-4000-8000-000000000002", d: "dispatch", api: "true"},
    {name: "dispatch-worker-w1", uid: "00000000-0000-4000-8000-000000000003", d: "dispatch-worker", api: "false"}] | map(if .d then
      {metadata: {name: .name, uid: .uid, labels: {"dispatch-loadtest/role": "dispatch", "dispatch-loadtest/deployment": .d, "dispatch-loadtest/api": .api}},
       spec: {nodeName: "node-1", containers: [{name: "envoy-dispatch", image: $image, resources: {}}, {name: "pprof", image: "example.io/x@sha256:00", resources: {}}]},
       status: {phase: "Running", podIP: "10.0.0.\(.name | length)", containerStatuses: [{name: "envoy-dispatch", restartCount: 0, lastState: {}}, {name: "pprof", restartCount: 0, lastState: {}}]}}
      else . end))' "$fake/pods.json" >"$fake/pods.split.json"
  mv -- "$fake/pods.split.json" "$fake/pods.json"
  jq '.items |= map(select(.metadata.labels["dispatch-loadtest/role"] == "dispatch"))' "$fake/pods.json" >"$fake/pods.role.dispatch.json"
}

reset_fake() {
  rm -f -- "$fake/lock.json" "$fake/applied.yaml" "$fake/created.yaml" "$fake/kubectl.log" "$fake/jq-argv.log" "$fake/seeded" "$fake/runner-starts" "$fake/runner-credentials" "$fake/loadgen.log" "$fake/deleted" \
    "$fake/runner-argv.jsonl" "$fake/plan-argv.jsonl" "$fake/production-reads" \
    "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls" "$fake/rc-kill-polls" "$fake/df-seq" \
    "$fake/sleep.log" "$fake/replay-template" "$fake/pod-dump" \
    "$fake/stored-order.log" "$fake/go-dispatch.log" "$fake/go-browsertype.log" "$fake/git.log" \
    "$fake/go-dispatch-tree.log" "$fake/go-subcommands.go" "$fake/runner-exec-fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/lock-get-started" "$fake/lock-get-go" \
    "$fake/fixturebuckets.log" "$fake/fixture-marker" "$fake/applies-ok.log" "$fake/allow-batched" \
    "$fake/identity-probes" "$fake/identity-probe-times" "$fake/identity-answers" "$fake/mint-help.log" "$fake/clock" \
    "$fake"/served-* "$fake/legion-settings-runs" "$fake/legion-publishing" "$fake/delivery-settings-runs" \
    "$fake/naps.log" "$fake/daemon-start-holds" "$fake/daemon-start-releases" \
    "$fake/max-wal-sizes" "$fake/guard-runs" "$fake/rank-clone-runs" "$fake/rank-clone-done" "$fake/rank-database" "$fake/rank-deployment" "$fake/copy-full-failed" "$fake/reuse-checks" \
    "$fake/drive-job.log" "$fake/drive-credentials" "$fake/drive-term" "$fake/drive-term-at" "$fake/drive-pod-wait-polls" "$fake/drive-lost" "$fake/drive-end" \
    "$fake/pods.role.drive.json" "$fake/cgroup-merge-roles.log" \
    "$fake/pods.role.restore.json" "$fake/restore-job.log" "$fake/restore-runs" "$fake/restore-stdin" "$fake/restore-source" "$fake/restore-loaded" "$fake/run-state.json" "$fake"/snapshot* "$fake/pgdisk/run-records.tar" "$fake/pod-cpu.log" "$fake"/podlog.* "$fake"/livelog.* \
    "$fake/dispatch-delete.log" "$fake/replay-ids-move.sql" "$fake/fixture-preparation.sql" "$fake/mix-credentials-runs" \
    "$fake/pg-old-log" "$fake/jobs.yaml" "$fake/job-events.log" "$fake/term-sent" "$fake/seed-migrated" "$fake/runner-running" \
    "$fake/run-objects.json" "$fake/events.json" \
    "$fake/ci-lane" "$fake/ci-lane-reads" "$fake/ci-lane-calls" "$fake/ci-lane-evidence" "$fake/ci-backfill-runs" "$fake/ci-backfill-polled" \
    "$fake/github-fake-admin" "$fake/listener-copies" "$fake/listener-verify" "$fake/fixturebuckets-runs" "$fake/ci-lane-guarded" \
    "$fake/ci-backfill-pod.json" "$fake/ci-backfill-pod.log" "$fake/pods.role.ci-backfill.json" "$fake/git-head" "$fake/git-main-ref" \
    "$fake/ci-lane-id" "$fake/ci-repairs-reads" "$fake/copy-vectors-runs" "$fake/quits" "$fake/migrated" "$fake/hub-removed" "$fake/probe-visibility" "$fake/log-parameters-off"
  rm -rf -- "$fake"/job.migrate-* "$fake/private-log" "$fake/pg-unclean" "$fake/runner" "$fake/bundle-fixture" "$fake/drive" "$fake/restore" "$fake/rank-chart"
  write_pods
  printf '%s\n' "$runner_pod" >"$fake/runner-pods"
  echo '1600000 100000' >"$fake/cpu.max"
}

run_cluster() {
  set +e
  bash "$cluster" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

readonly clock_start=1800000000
readonly replay_fast_sleep='70 30'
cat >"$tmp/cluster-fake-clock.sh" <<EOF
source "$cluster"
now() { printf %s "\$(<"\$FAKE_DIR/clock")"; }
main "\$@"
EOF
run_cluster_fake_clock() {
  printf '%s\n' "$clock_start" >"$fake/clock"
  set +e
  bash "$tmp/cluster-fake-clock.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

no_create() {
  ! grep -qE "^-n $ns (create|apply) " "$fake/kubectl.log" 2>/dev/null
}

own_calls_mark() { wc -l <"$fake/kubectl-calls.log" 2>/dev/null || echo 0; }

own_calls_since() {
  local sid
  sid=$(sed -E 's/^.*\) //' "/proc/$$/stat" | cut -d' ' -f4)
  awk -F '\t' -v from="$1" -v g="$sid" 'NR > from && $1 == g { sub(/^[^\t]*\t/, ""); print }' \
    "$fake/kubectl-calls.log" 2>/dev/null || true
}

logged_steps() {
  local words=() w names=()
  read -ra words < <(grep -- "^$1 " "$fake/loadgen.log" | tail -n1)
  for w in "${words[@]}"; do
    if [[ $w == */steps/* ]]; then names+=("${w##*/}"); fi
  done
  printf '%s\n' "${names[*]}"
}

readonly file_store_why="the bucket's request counts hold no answer time of the day"
readonly legion_sample=$tmp/legion-sample.json
readonly mix_day='"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z"'
printf '%s\n' '{"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z", "source": "Cloud Logging, Dispatch'"'"'s container", "lines": [' \
  '"time=2026-11-30T08:00:00Z level=INFO msg=\"legion intake: whole read\" project=LGA reason=gap reasons=gap stateSeq=100 stateId=s1 stateRun=r1 bytes=40000 duration=1.2s started=2026-11-30T08:00:00Z ok=true rows=3",' \
  '"time=2026-11-30T09:00:00Z level=INFO msg=\"legion intake: whole read\" project=LGB reason=retry reasons=retry stateSeq=13 stateId=s2 stateRun=r2 bytes=20000 duration=900ms started=2026-11-30T09:00:00Z ok=true rows=3"]}' >"$legion_sample"
identity_no_record=(--identity-no-record "the test's sign-in has no record of the day")
file_store_no_record=(--file-store-no-record "$file_store_why")
other_stand_in_args=(--chat-no-record "the test's answerer has no record of the day" --gateway-no-record "the test's model gateway has no record of the day"
  --broker-no-record "the test's broker has no record of the day")
stand_in_args=("${other_stand_in_args[@]}" "${identity_no_record[@]}" "${file_store_no_record[@]}")
embed_args=(--embed-no-record "no record of production's embedding calls holds the test's day" --stub-embed-latency 250ms --stub-embed-documents-latency 100ms)
production_args=(--production-listener-namespace sessions-example --production-dispatch-namespace dispatch-example)
up_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${stand_in_args[@]}" --legion-sample "$legion_sample")
readonly session_id=0198c3a2-7d4e-7b61-9f0a-5c2e8d4b1a37
readonly replay_mix_file=$tmp/mix-2026-11-30.json
echo '{"schema": 1, "source": {"from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z"}}' >"$replay_mix_file"
readonly replay_schedule_file=$tmp/schedule-2026-11-30T22.json
jq -n '{
  schema: 1, hour: "2026-11-30T22:00:00Z",
  source: {view: "projects/example-project/locations/global/buckets/example-bucket/views/example-view", filter: "resource.type=\"k8s_container\" textPayload:\"msg=\\\"dispatch: request\\\"\" timestamp >= \"2026-11-30T22:00:00Z\" AND timestamp < \"2026-11-30T23:00:00Z\"", pages_read: 1, lines: 60, complete: true},
  counts: [range(60) | 1], total: 60, mean: 1, factors: [range(60) | 1], busiest_minute: 0
}' >"$replay_schedule_file"
readonly agents_mix_file=$tmp/mix-agents-2026-11-30T22.json
jq -n --arg s "$(sha256sum "$replay_schedule_file" | cut -d' ' -f1)" '{
  schema: 2, source: {from: "2026-11-30T04:00:00Z", to: "2026-12-01T04:00:00Z"},
  routes: [{method: "GET", route: "/api/v1/issues"}, {method: "GET", route: "/api/v1/projects/{key}/membership"},
    {method: "GET", route: "/api/v2/repositories/{owner}/{repo}/forward-merge"}],
  agents: {multiple: 12.5, registered: 2289, target: 22890, hour: "2026-11-30T22:00:00Z", schedule_sha256: $s}
}' >"$agents_mix_file"
readonly after_mix_file=$tmp/mix-agents-2026-12-02T16.json
jq '.source = {from: "2026-12-02T00:00:00Z", to: "2026-12-03T00:00:00Z"}
  | .agents |= (del(.schedule_sha256) | .chosen_by = "writes" | .judged_hour = .hour | .hour = "2026-12-02T16:00:00Z" | .multiple = 11)' \
  "$agents_mix_file" >"$after_mix_file"
readonly log_bounds='eval "real_$(declare -f runner_wait)"
runner_wait() { printf "%s\n" "wait $1 $2" >>"$FAKE_DIR/bounds"; real_runner_wait "$@"; }'
readonly mix_add_one='add GET /api/v1/priorities?full=true like GET /api/v1/priorities callers=user share=0.05'
readonly mix_add_two='add GET /api/v1/priorities?summary=true like GET /api/v1/priorities callers=user share=0.05'

mix_changes_in_argv() {
  jq -se --arg one "$mix_add_one" --arg two "$mix_add_two" --arg name "$2" '
    [ .[] | select(index($name)) | [range(0; length - 1) as $i | select(.[$i] == "-mix-change") | .[$i + 1]] ]
    | length > 0 and all(. == [$one, $two])' "$1" >/dev/null
}
readonly billing_label_key=accounting.example/session
unset LOADTEST_BILLING_LABEL_KEY OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID

pod_field() {
  local want=$1
  shift
  awk -v want="$want" '
    function flush() {
      if (kind == "Deployment" || kind == "StatefulSet" || kind == "Pod" || kind == "Job") print kind "/" name, (value == "" ? "-" : value)
      kind = name = value = ""
      n = 0
      block = -1
    }
    BEGIN { block = -1 }
    FNR == 1 { flush() }
    /^---$/ { flush(); next }
    /^[[:space:]]*(#.*)?$/ { next }
    {
      indent = match($0, /[^ ]/) - 1
      if (block >= 0) {
        if (indent > block) next
        block = -1
      }
      line = substr($0, indent + 1)
      if (line ~ /^- /) {
        while (n > 0 && (ind[n] > indent || (ind[n] == indent && key[n] == "-"))) n--
        n++; ind[n] = indent; key[n] = "-"
        indent += 2
        line = substr(line, 3)
      }
      if (!match(line, /^[^ :#][^:]*:( |$)/)) next
      k = substr(line, 1, RLENGTH)
      sub(/: ?$/, "", k)
      v = substr(line, RLENGTH + 1)
      while (n > 0 && ind[n] >= indent) n--
      n++; ind[n] = indent; key[n] = k
      path = key[1]
      for (i = 2; i <= n; i++) path = path "/" key[i]
      if (path == "kind") kind = v
      else if (path == "metadata/name") name = v
      else if (path == (kind == "Pod" ? "" : "spec/template/") want) value = v
      if (v ~ /^[|>][-+0-9]*$/) block = indent
    }
    END { flush() }' "$@"
}

pod_sessions() {
  pod_field "metadata/labels/\"$billing_label_key\""
}

pods_with() {
  local pod
  for pod in Deployment/dispatch Deployment/dispatch-listener Deployment/listener Deployment/nats-box Deployment/oidc-issuer Job/runner StatefulSet/nats StatefulSet/postgres; do
    printf '%s %s\n' "$pod" "$1"
  done
}

checker_refused() {
  no_create || fail "up created something before refusing $1"
  [ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing $1"
  [ ! -s "$fake/go-dispatch.log" ] || fail "up built envoy-dispatch before refusing $1"
  [ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after refusing $1"
}

readonly pg_size=161061273600 pg_used_high=144955146240 pg_free_high=16106127360
df_seq() {
  printf '%s\n' "$@" >"$fake/df-seq"
  rm -f -- "$fake/rc-polls" "$fake/runner-stops"
}

write_lock() {
  jq -n --arg run "$1" --arg hb "$2" --arg uid "${3:-99999999-8888-7777-6666-555555555555}" \
    '{metadata: {name: "dispatch-loadtest-lock"}, data: {"holder-pod": "other-worker-3", "holder-uid": $uid,
      issue: "OTHER-9", run: $run, started: $hb, heartbeat: $hb}}' >"$fake/lock.json"
}
readonly other_run=lt-20261028t080000-beef

session_live() {
  local stat line state sid pid found=1
  for stat in /proc/[0-9]*/stat; do
    { read -r line <"$stat"; } 2>/dev/null || continue
    read -r state _ _ sid _ <<<"${line##*) }"
    if [ "$sid" != "$1" ] || [ "$state" = Z ]; then continue; fi
    pid=${stat#/proc/}
    pid=${pid%/stat}
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
    found=0
  done
  return "$found"
}

session_gone() { ! session_live "$1"; }

copy_credentials() {
  local dt lt pw
  dt=$(jq -r '.secrets.dispatch_token // empty' "$run_dir/state.json")
  lt=$(jq -r '.secrets.listener_token // empty' "$run_dir/state.json")
  pw=$(jq -r '.secrets.pg_password // empty' "$run_dir/state.json")
  [ -n "$dt" ] && [ -n "$lt" ] && [ -n "$pw" ] || fail "$run_dir/state.json lacks a credential of the copy"
  printf '%s\n' "dispatch-token $dt" "listener-token $lt" "pg-url postgres://dispatch:$pw@postgres.$ns.svc:5432/dispatch?sslmode=disable"
}

assert_dispatch_checker() {
  checker=$(jq -c .stored_order "$run_dir/state.json")
  jq -e --arg c "$commit_ok" --arg s "$(sha256sum <"$run_dir/envoy-dispatch" | cut -d' ' -f1)" \
    '. == {dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: true, sha256: $s}' \
    <<<"$checker" >/dev/null || fail "$1 does not record the checker built from the dispatch commit and its sha256: $checker"
}

job_credentials() {
  local job=$1 naps=0 file value creds
  creds=$(copy_credentials)
  while compgen -G "$fake/runner/work/secrets/$job.*" >/dev/null; do
    ((++naps <= 200)) || fail "runner job $job's credentials are still in the runner after it ended: $(ls -ld "$fake/runner/work/secrets/$job".*)"
    sleep 0.05
  done
  while read -r file value; do
    grep -qxF -- "$job $file 600 700 $value" "$fake/runner-credentials" 2>/dev/null ||
      fail "runner job $job read no $file of mode 600, in a directory of mode 700, holding the copy's own value: $(grep "^$job " "$fake/runner-credentials" 2>/dev/null)"
  done <<<"$creds"
}

line_of() {
  local n
  n=$(grep -nF -- "$1" "$fake/kubectl.log" | cut -d: -f1 | if [ "${2:-first}" = last ]; then tail -n1; else head -n1; fi)
  [ -n "$n" ] || fail "kubectl.log has no '$1'"
  printf '%s\n' "$n"
}

doc_of() {
  awk -v k="kind: $1" -v n="  name: $2" -v i="${4:+          image: $4}" '
    function done() { if (kind && name && (i == "" || image)) last = doc }
    $0 == "---" { done(); doc = ""; kind = name = image = 0; next }
    { doc = doc $0 "\n" }
    $0 == k { kind = 1 }
    $0 == n { name = 1 }
    $0 == i { image = 1 }
    END { done(); printf "%s", last }' "${3:-$fake/applied.yaml}"
}

readonly typing_l1=10000000-0000-4000-8000-000000000001 typing_l2=10000000-0000-4000-8000-000000000002
readonly typing_l3=10000000-0000-4000-8000-000000000003
typing_event() {
  jq -nc --arg t "$1" --arg k "$2" --arg at "$3" --arg a "$4" --argjson named "${5:-false}" --argjson diff "${6:-\"@@ -1 +1 @@\"}" \
    '{id: 1, issue_key: "FAKE-1", artifact_id: $a, project: "FAKE", seq: 1, type: $t, actor: {kind: $k, id: "s-1"}, notify: false,
      created_at: $at, payload: {artifact_id: $a, name: "doc", diff: $diff, version: {named: $named, size: 10}}}'
}
write_typing_bundle() {
  local v=artifact.version t
  mkdir -p "$1"
  jq -n '{project: "FAKE", at: "2026-10-26T22:55:00Z", until: "2026-10-26T23:34:00Z", issues: [{key: "FAKE-1", number: 1, exists: true,
    created_at: "2026-10-01T00:00:00Z", artifacts: ([("doc-1", "doc-2", "doc-3", "doc-4") | {id: ., name: ., slug: ., kind: "doc"}]
      + [{id: "file-1", name: "f", slug: "f", kind: "file"}])}]}' >"$1/state.json"
  {
    typing_event "$v" session 2026-10-26T22:55:10Z doc-1
    typing_event "$v" session 2026-10-26T22:55:20.5Z doc-1
    typing_event "$v" session 2026-10-26T22:56:00+00:00 doc-1
    typing_event "$v" session 2026-10-26T22:57:00Z doc-2
    typing_event "$v" user 2026-10-26T22:57:30Z doc-2
    typing_event "$v" user 2026-10-26T22:57:31Z doc-2
    typing_event "$v" session 2026-10-26T22:58:00Z doc-2
    typing_event "$v" session 2026-10-26T22:59:00Z doc-2 true null
    typing_event "$v" session 2026-10-26T22:54:00Z doc-3
    typing_event "$v" session 2026-10-26T22:56:30Z doc-3
    typing_event "$v" session 2026-10-26T22:59:59.999Z doc-3
    for t in 23:01:00 23:02:00 23:03:00; do typing_event "$v" session "2026-10-26T${t}Z" doc-3; done
    for t in 22:55:01 22:55:02 22:55:03; do typing_event comment.created session "2026-10-26T${t}Z" doc-3; done
    for t in 22:56:01 22:56:02 22:56:03 22:56:04; do typing_event "$v" session "2026-10-26T${t}Z" doc-4; done
    for t in 22:57:01 22:57:02 22:57:03 22:57:04 22:57:05; do typing_event "$v" session "2026-10-26T${t}Z" file-1; done
    for t in 22:58:01 22:58:02 22:58:03 22:58:04 22:58:05; do typing_event "$v" session "2026-10-26T${t}Z" doc-5; done
  } >"$1/window.jsonl"
  printf '%s\n' "doc-1|$typing_l1" "doc-2|$typing_l2" "doc-3|$typing_l3" "doc-5|10000000-0000-4000-8000-000000000005" \
    "file-1|10000000-0000-4000-8000-00000000000f" >"$2"
}

readonly cluster_test_static_parts=" start-sites all-flags tree-fill-refusals "
check_part_end() {
  local label=$1 mark=$2 fake_dir=$3 check_pid=$BASHPID scan=$3/part-processes count
  marked_processes_gone term >/dev/null || true
  wait_for "the remaining processes of part $label to end (PIDs at the last poll)" marked_processes_gone wait
  if [ -s "$fake_dir/kubectl-no-ns.log" ]; then
    fail "part $label: kubectl was called without -n $ns: $(head -n 5 "$fake_dir/kubectl-no-ns.log")"
  fi
  if [[ $cluster_test_static_parts == *" $label "* ]]; then
    [ ! -s "$fake_dir/kubectl-count" ] || fail "part $label makes no kubectl call by design, yet kubectl was called"
    pass "part $label: no kubectl call, as a part that reaches none of cluster.sh's kubectl calls"
    return 0
  fi
  [ -s "$fake_dir/kubectl-count" ] || fail "part $label: no kubectl call was recorded"
  count=$(wc -c <"$fake_dir/kubectl-count")
  pass "part $label: every kubectl call of the part ($count of them, the daemons' included) carries -n $ns"
}

all_gone() {
  local pid
  for pid in "$@"; do
    if kill -0 "$pid" 2>/dev/null; then return 1; fi
  done
}

part_refusals() {
reset_fake
FAKE_BT_NO_PERSON=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype with no -person"
grep -qF -- "has no -person flag" "$tmp/out" || fail "up's refusal of a browsertype without -person does not say so: $(tail -3 "$tmp/out")"
grep -qF -- "67ac05a4" "$tmp/out" || fail "up's refusal of a browsertype without -person names no commit that has the flag: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype without -person"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype without -person"
pass "up refuses a browsertype with no -person before the lock, naming the flag and the commit that has it"

reset_fake
FAKE_BT_NO_SIGN_IN=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype that signs no person in"
grep -qF -- "signs no person in (its -help names no LOADTEST_SIGN_IN_ISSUER)" "$tmp/out" || fail "up's refusal of a browsertype that signs no person in does not say so: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype that signs no person in"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype that signs no person in"
pass "up refuses a browsertype that signs no person in before the lock, naming the environment it reads"

local bad
for bad in "--nats-image registry.example.com/hub/nats:2.15.4|up: --nats-image 'registry.example.com/hub/nats:2.15.4' is not registry/repository@sha256:<digest>" \
  "--nats-volume 64G|up: --nats-volume '64G' is not a whole number of Gi" \
  "--nats-volume 19Gi|up: --nats-volume 19Gi is below 20Gi: "; do
  reset_fake
  # shellcheck disable=SC2086 # a flag and its value
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" ${bad%%|*}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}, or its refusal does not say '${bad#*|}' (exit $RC): $(tail -n 3 "$tmp/out")"
  no_create || fail "up created something before refusing ${bad%%|*}"
  [ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing ${bad%%|*}"
done
pass "up refuses, before the lock, a --nats-image with no digest, and a --nats-volume that is no whole number of Gi or is below the hub's floor, naming each"

reset_fake
write_lock "$other_run" "$(date -u -d "@$((clock_start - 120))" +%Y-%m-%dT%H:%M:%SZ)"
run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 2)) || fail "up while the lock exists exited $RC, not 2"
grep -q 'holder pod other-worker-3' "$tmp/out" || fail "up's lock refusal does not name the holder"
grep -qE 'last heartbeat [^ ]+, 120 s ago' "$tmp/out" || fail "up's lock refusal does not give the heartbeat's age"
! grep -q stale "$tmp/out" || fail "up called a 2-minute-old heartbeat stale"
no_create || fail "up created something while the lock existed"
[ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after the lock refused it"
pass "up refuses with exit 2 while the lock exists, naming the holder and the heartbeat's age, and removes the checker it built"

}

part_path() {

ln -s -- ../jq-stand-in "$bin/jq"
hash -r

reset_fake
OMP_SESSION_ID=$session_id FAKE_UNPUBLISHED_COMMIT="$commit_ok" run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
applied=$(cat "$fake/applied.yaml" "$fake/created.yaml") || fail "up produced no manifests to check for billing"
! grep -qF -- ": \"$session_id\"" <<<"$applied" ||
  fail "up attributed spend when LOADTEST_BILLING_LABEL_KEY was unset"
candidate_digest=$(printf '%s' "https://ghcr.io/v2/cybermonklabs/legion/envoy/manifests/test-$commit_ok" | sha256sum | cut -c1-64)
grep -qF -- "ghcr.io/cybermonklabs/legion/envoy@sha256:$candidate_digest" "$fake/applied.yaml" ||
  fail "up did not use the branch candidate's digest when the production tag was absent"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
pinned=$(sed -n 's/^        image: \(.*\/library\/nats@sha256:[0-9a-f]*\)$/\1/p' "$here/manifests/nats.yaml")
{ [ -n "$pinned" ] && [ "$(jq -r .images.nats "$run_dir/state.json")" = "$pinned" ] && [ "$(grep -cxF "        image: $pinned" "$fake/applied.yaml")" = 1 ]; } ||
  fail "up with no --nats-image does not run and record manifests/nats.yaml's own hub image '$pinned': $(jq -r .images.nats "$run_dir/state.json")"
[ "$(jq -r '.data."holder-pod"' "$fake/lock.json")" = test-worker-0 ] || fail "the lock does not name this pod"
for key in holder-pod holder-uid issue run started heartbeat; do
  [ -n "$(jq -r --arg k "$key" '.data[$k] // empty' "$fake/lock.json")" ] || fail "the lock has no $key"
done
[ "$(stat -c %a "$run_dir/state.json")" = 600 ] || fail "state.json is not mode 600"
pg_password=$(jq -r .secrets.pg_password "$run_dir/state.json")
checker=$(jq -c .stored_order "$run_dir/state.json")

COPY_SECRETS=(account_token dispatch_token file_store_account listener_token pg_password push_vapid_key
  service_token sign_in_client_secret signing_key stub_broker_token stub_chat_token stub_legion_tokens)

no_credential_in_args() {
  local log name value
  for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
    [ -s "$log" ] || fail "no call wrote $log, so no_credential_in_args can see no argument in it"
  done
  while read -r name value; do
    [ -n "$value" ] || fail "$run_dir/state.json has no $name"
    for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
      ! grep -qF -- "$value" "$log" ||
        fail "a ${log##*/} call carries the copy's $name on its command line: $(grep -m1 -F -- "$value" "$log" | cut -c1-300)"
    done
  done < <(jq -r '.secrets | to_entries[]
    | if .key == "file_store_account" then "\(.key).private_key \(.value.private_key | split("\n")[1])"
      elif (.value | type) == "object" then .key as $k | .value | to_entries[] | "\($k).\(.key) \(.value)"
      else "\(.key) \(.value)" end' "$run_dir/state.json")
  for name in "${COPY_SECRETS[@]}"; do
    jq -e --arg k "$name" '.secrets | has($k)' "$run_dir/state.json" >/dev/null ||
      fail "$run_dir/state.json does not hold the copy's $name: $(jq -c '.secrets | keys' "$run_dir/state.json")"
  done
}

no_credential_in_args
pass "up writes each of the copy's secrets (${COPY_SECRETS[*]}) into state.json with no kubectl or jq call carrying one, or a string of one, as an argument"
push_vapid_key=$(jq -r .secrets.push_vapid_key "$run_dir/state.json")
[[ $push_vapid_key =~ ^[A-Za-z0-9_-]{43}$ ]] || fail "state.json holds no Web Push key of 32 bytes as unpadded base64url"
grep -qxF "  DISPATCH_PUSH_VAPID_KEY: $push_vapid_key" "$fake/applied.yaml" || fail "the run's Secret does not hold state.json's Web Push key"
pass "up makes the run's own Web Push key, 32 random bytes as unpadded base64url, and the run's Secret holds it"

applied_env() { awk -v n="$1" '$1 == "-" && $2 == "name:" && $3 == n { getline; sub(/^ *value: */, ""); print; exit }' "$fake/applied.yaml"; }
configmap_doc() { sed -n "s/^  $1: '\\(.*\\)'\$/\\1/p" "$fake/applied.yaml" | head -n1; }
issuer=http://oidc-issuer.$ns.svc:8080
! grep -q -- ' get --raw ' "$fake/kubectl.log" || fail "up still reads the cluster's own token issuer, which no pod of the copy can reach: $(grep -m1 -- ' get --raw ' "$fake/kubectl.log")"
[ "$(grep -c '^oidc-mint ' "$fake/loadgen.log")" = 1 ] || fail "up did not run loadgen oidc-mint once: $(grep '^oidc-mint' "$fake/loadgen.log")"
want="oidc-mint -issuer $(applied_env ENVOY_OIDC_ISSUER) -audience $(applied_env ENVOY_OIDC_AUDIENCE) -lifetime 168h -sub $(applied_env ENVOY_DISPATCH_PRINCIPAL)=$run_dir/tmp/account-token."
mint_line=$(grep '^oidc-mint ' "$fake/loadgen.log")
[[ $mint_line == "$want"??????" -sub system:serviceaccount:$ns:loadgen-replay=$run_dir/tmp/service-token."?????? ]] ||
  fail "oidc-mint did not mint Dispatch and replay service subjects together: $mint_line"
[[ $(jq -r .secrets.service_token "$run_dir/state.json") == *.*.* ]] || fail "up kept no replay service token"
[ "$(applied_env DISPATCH_OIDC_ISSUER)" = "$issuer" ] && [ "$(applied_env DISPATCH_OIDC_AUDIENCE)" = envoy-listener-loadtest ] ||
  fail "Dispatch does not verify the copy's service issuer and audience"
dl=$(doc_of Deployment dispatch-listener)
[ "$(applied_env ENVOY_OIDC_ISSUER)" = "$issuer" ] && grep -A1 -- '- name: ENVOY_OIDC_ISSUER$' <<<"$dl" | grep -qxF "              value: $issuer" &&
  grep -A1 -- '- name: ENVOY_DISPATCH_PRINCIPAL$' <<<"$dl" | grep -qxF "              value: system:serviceaccount:$ns:default" ||
  fail "dispatch-listener does not verify against the copy's own issuer $issuer for system:serviceaccount:$ns:default: $dl"
[ "$(applied_env ENVOY_URL)" = "http://dispatch-listener.$ns.svc:9020" ] || fail "the copy's Dispatch does not call dispatch-listener: $(applied_env ENVOY_URL)"
grep -qxF "          image: $(jq -r .images.dispatch "$run_dir/state.json")" <<<"$dl" ||
  fail "dispatch-listener does not run Dispatch's image: $(grep 'image:' <<<"$dl")"
grep -qxF "          image: $(jq -r .images.listener "$run_dir/state.json")" <<<"$(doc_of Deployment listener)" ||
  fail "listener does not run the listener's image: $(doc_of Deployment listener | grep 'image:')"
[ "$(jq -r .images.dispatch "$run_dir/state.json")" != "$(jq -r .images.listener "$run_dir/state.json")" ] || fail "the fake gives the two listeners one image, so the reads above tell them apart by nothing"
jq -e --arg i "$issuer" '.oidc_issuer == $i and .oidc_key == {kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the copy's issuer and the minted key: $(jq -c '{oidc_issuer, oidc_key}' "$run_dir/state.json")"
[ "$(jq -r .secrets.account_token "$run_dir/state.json")" = fake-jose-header.fake-mint-claims.fake-mint-signature ] ||
  fail "state.json does not keep the minted token as secrets.account_token"
[ -z "$(find "$run_dir/tmp" -name 'account-token.*')" ] || fail "up left the file loadgen oidc-mint wrote Dispatch's token to in $run_dir/tmp"
jq -e --arg i "$issuer" '. == {issuer: $i, jwks_uri: ($i + "/jwks"), response_types_supported: ["id_token"], subject_types_supported: ["public"], id_token_signing_alg_values_supported: ["ES256"]}' \
  <<<"$(configmap_doc openid-configuration)" >/dev/null || fail "the issuer's discovery document does not name $issuer: $(configmap_doc openid-configuration)"
jq -e '.keys == [{kty: "EC", crv: "P-256", alg: "ES256", use: "sig", kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}]' <<<"$(configmap_doc jwks)" >/dev/null ||
  fail "the issuer's key set is not the minted key: $(configmap_doc jwks)"
awk '/^kind: Service$/ { s = 1 } s && /^  name: oidc-issuer$/ { n = 1 } n && /port: 8080$/ { found = 1 } /^---$/ { s = n = 0 } END { exit !found }' "$fake/applied.yaml" ||
  fail "no Service oidc-issuer on port 8080, the one $issuer names"
grep -qxF '  ENVOY_ACCOUNT_TOKEN: fake-jose-header.fake-mint-claims.fake-mint-signature' "$fake/applied.yaml" ||
  fail "the run's Secret does not hold the minted token as ENVOY_ACCOUNT_TOKEN"
! grep -q serviceAccountToken "$fake/applied.yaml" || fail "a manifest still projects the cluster's ServiceAccount token, whose issuer no pod of the copy can reach"
grep -A5 -- '- name: envoy-listener-token$' "$fake/applied.yaml" | tr -d ' \n' | grep -qF -- '-name:envoy-listener-tokensecret:secretName:dispatch-credentialsitems:-key:ENVOY_ACCOUNT_TOKENpath:token' ||
  fail "Dispatch's envoy-listener-token volume is not the run's Secret's ENVOY_ACCOUNT_TOKEN as file token"
issuer_at=$(awk '{ for (i = 1; i <= NF; i++) if ($i == "Service/oidc-issuer") { print NR; exit } }' "$fake/applies-ok.log")
listener_at=$(awk '{ for (i = 1; i <= NF; i++) if ($i == "Service/listener") { print NR; exit } }' "$fake/applies-ok.log")
{ [ -n "$issuer_at" ] && [ -n "$listener_at" ] && ((issuer_at < listener_at)); } || fail "up did not apply Service oidc-issuer before Service listener"
rollout_at=$(grep -n -m1 -- 'rollout status deployment/oidc-issuer' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 -- 'scale deployment listener --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
probe_at=$(grep -n -m1 -- 'printf "Authorization: Bearer' "$fake/kubectl.log" | cut -d: -f1)
dispatch_at=$(grep -n -m1 -- 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
[ -n "$rollout_at" ] && [ -n "$scale_at" ] && ((rollout_at < scale_at)) || fail "up did not wait for the issuer's rollout before it scaled the listener"
dl_scale_at=$(awk '/scale deployment dispatch-listener --replicas 1/ { print NR; exit }' "$fake/kubectl.log")
dl_ready_at=$(awk '/rollout status deployment\/dispatch-listener / { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$dl_scale_at" ] && [ -n "$dl_ready_at" ] && ((scale_at < dl_scale_at && dl_scale_at < dl_ready_at && dl_ready_at < dispatch_at)); } ||
  fail "up did not start dispatch-listener after the listener and wait for it before Dispatch started (listener ${scale_at:-none}, dispatch-listener ${dl_scale_at:-none}, its rollout ${dl_ready_at:-none}, Dispatch ${dispatch_at:-none})"
[ -n "$probe_at" ] && [ -n "$dispatch_at" ] && ((dispatch_at < probe_at)) || fail "up did not check Dispatch's identity once Dispatch was up"
[ "$(cat "$fake/identity-probes")" = envoy-dispatch ] || fail "up did not check Dispatch's identity once, from Dispatch's container: $(cat "$fake/identity-probes" 2>/dev/null)"
grep -qF "dispatch-listener takes a send's role mark from Dispatch's token: system:serviceaccount:$ns:default, issued by $issuer" "$tmp/out" ||
  fail "up did not say dispatch-listener takes the role mark from Dispatch's token"
pass "up mints the copy's own token issuer, serves its key inside the namespace before the listener starts, points Dispatch at dispatch-listener, which runs Dispatch's image and starts after the listener and before Dispatch, gives Dispatch the minted token for dispatch-listener's issuer, principal and audience, and checks dispatch-listener takes the role mark from it"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
[ -f "$run_dir/seed.json" ] || fail "seed kept no seed.json in the run directory"
for k in artifact_versions ref_targets ref_target_versions ref_sources artifact_refs; do
  jq -e --arg k "$k" '.counts | has($k)' "$run_dir/seed.meta.json" >/dev/null ||
    fail "seed.meta.json's counts lack $k, which common.sh's SEED_COUNTS_SQL counts: $(jq -c .counts "$run_dir/seed.meta.json" 2>/dev/null)"
done
for job in seed seed-refs seed-finish; do
  start=$(grep "^$job /work/loadgen " "$fake/runner-starts") || fail "the seed started no loadgen $job in the runner"
  wants=("-pg-file /work/secrets/$job\.[0-9a-f]+/pg-url ")
  [ "$job" = seed-finish ] ||
    wants+=("-token-file /work/secrets/$job\.[0-9a-f]+/dispatch-token " "-listener-token-file /work/secrets/$job\.[0-9a-f]+/listener-token ")
  for want in "${wants[@]}"; do
    [[ "$start " =~ \ $want ]] || fail "loadgen $job is not given '$want': $start"
  done
  [ "$job" != seed-finish ] || [[ " $start " == *' -new-database '* ]] || fail "the seed's loadgen seed-finish waits for the fills of rows that a new database never held: $start"
  [ "$job" != seed-finish ] || [[ $start != *-skip-tree-fill* ]] || fail "the seed's loadgen seed-finish leaves the display tree fill unwaited: $start"
  for gone in "-token " "-listener-token " "-pg "; do
    [[ "$start " != *" $gone"* ]] || fail "loadgen $job is still given ${gone% } as a value: $start"
  done
  job_credentials "$job"
done
no_credential_in_args
pass "seed's loadgen jobs read the copy's credentials from files of mode 600 the runner writes for each job alone and removes when it ends, and no kubectl call carries one"

LOADTEST_CLUSTER_COMMIT=cccccccccccccccccccccccccccccccccccccccc run_cluster step --namespace "$ns" smoke 1 --duration 1m
((RC == 0)) || fail "step exited $RC"
for f in reset.json copy-meta.json meta.json summary.json postgres-settings.txt containers-before.tsv containers-after.tsv pg-stats-before.json pg-stats-after.json; do
  [ -f "$run_dir/steps/smoke/$f" ] || fail "the step directory has no $f"
done
[ ! -f "$run_dir/steps/smoke/step-failed.json" ] || fail "a step with no restart was marked failed"
for want in "listener	listener-6b8f	envoy-listener" "dispatch-listener	dispatch-listener-7d4c	envoy-listener"; do
  grep -qF -- "$want	" "$run_dir/steps/smoke/containers-after.tsv" || fail "containers-after.tsv holds no restarts of ${want%%	*}: $(cat "$run_dir/steps/smoke/containers-after.tsv")"
done
grep -q -- 'logs dispatch-listener-7d4c -c envoy-listener --since-time=' "$fake/kubectl.log" && [ -f "$run_dir/steps/smoke/dispatch-listener.log" ] ||
  fail "the step kept no log of dispatch-listener: $(ls "$run_dir/steps/smoke")"
reset_at=$(awk '/scale deployment dispatch-listener --replicas 0/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$reset_at" ] && awk -v r="$reset_at" 'NR > r && /scale deployment dispatch-listener --replicas 1/ { f = 1 } END { exit !f }' "$fake/kubectl.log"; } ||
  fail "the step's reset did not stop and start dispatch-listener: $(grep 'scale deployment' "$fake/kubectl.log")"
cmp -s "$fake/stepdir/heap.txt" "$run_dir/steps/smoke/heap.txt" || fail "heap.txt did not come back from the runner"
grep -q -- 'gzip -1 -c /work/steps/smoke/heap.txt' "$fake/kubectl.log" || fail "heap.txt did not come back by its own stream"
start=$(grep '^step-smoke ' "$fake/runner-starts") || fail "the step started no loadgen run in the runner"
for want in "run -allow-foreign" "-events 4 " "-sessions 400 " "-requests 60 " "-duration 1m " "-warmup 30s " "-grace 20s " \
  "-rng-seed 1 " "-copy-meta /work/meta/smoke.json" "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
[[ $start == *" -build-commit $commit_ok "* && $start == *" -harness-commit cccccccccccccccccccccccccccccccccccccccc "* ]] ||
  fail "step did not keep the harness image's revision separate from the measured server: $start"
[[ $start =~ \ -token-file\ (/work/secrets/step-smoke\.[0-9a-f]+)/dispatch-token\  ]] || fail "the step's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
job_credentials step-smoke
no_credential_in_args
jq -e '.namespace == "'"$ns"'" and .postgres.version != "" and .postgres.settings_sha256 != "" and .node_cpu_model.dispatch == "Fake CPU @ 2.00GHz" and (.pods | length) == 9' \
  "$run_dir/steps/smoke/copy-meta.json" >/dev/null || fail "copy-meta.json lacks a field: $(cat "$run_dir/steps/smoke/copy-meta.json")"
jq -e '.phase == "steps" and .reads_only == false' "$run_dir/steps/smoke/copy-meta.json" >/dev/null ||
  fail "copy-meta.json does not record the step's phase and reads_only: $(cat "$run_dir/steps/smoke/copy-meta.json")"
jq -e '.bgwriter.buffers_clean == 0' "$run_dir/steps/smoke/pg-stats-after.json" >/dev/null ||
  fail "pg-stats-after.json does not hold pg_stat_bgwriter: $(cat "$run_dir/steps/smoke/pg-stats-after.json")"
grep -qx -- "args stored-order --since 2026-10-28T10:00:00Z" "$fake/stored-order.log" ||
  fail "envoy-dispatch was not run as stored-order --since the window start: $(cat "$fake/stored-order.log" 2>/dev/null)"
grep -qxF -- "DATABASE_URL postgres://dispatch:$pg_password@postgres.$ns.svc:5432/dispatch?sslmode=disable" "$fake/stored-order.log" ||
  fail "stored-order ran without the copy's DATABASE_URL"
so_call=$(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log") || fail "no kubectl call ran stored-order in the runner"
[[ $so_call == "-n $ns exec -i $runner_pod -c runner -- sh -c "*" sh 7200 2026-10-28T10:00:00Z" ]] ||
  fail "stored-order's kubectl call is not an exec -i in the runner bounded at 7200 s since the window start, over every document: $so_call"
[ ! -e "$run_dir/steps/smoke/stored-order-typed.json" ] || fail "a step that did not type ran the typed stored-order call"
! grep -qF -- "$pg_password" <<<"$so_call" || fail "stored-order's kubectl call carries the Postgres password"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$run_dir/steps/smoke/stored-order.txt" ||
  fail "stored-order.txt does not hold the command's output: $(cat "$run_dir/steps/smoke/stored-order.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null, evidence: []}' \
  "$run_dir/steps/smoke/stored-order.json" >/dev/null || fail "a clean run's stored-order.json is wrong: $(cat "$run_dir/steps/smoke/stored-order.json" 2>/dev/null)"
grep -qF "step smoke: stored-order (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2 mismatched=0 refused=0 failed=0" "$tmp/out" ||
  fail "step smoke did not print the stored-order counts"
! grep -qF -- '\copy' "$fake/kubectl.log" || fail "a clean stored-order run exported evidence: $(grep -F -- '\copy' "$fake/kubectl.log")"
[ ! -e "$run_dir/steps/smoke/stored-order-evidence" ] || fail "a clean stored-order run wrote stored-order-evidence/"

FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare exited $RC"
LOADTEST_CLUSTER_COMMIT=cccccccccccccccccccccccccccccccccccccccc FAKE_STORED_ORDER=nosummary run_cluster replay --namespace "$ns" r16
((RC == 0)) || fail "replay r16 exited $RC"
jq -e --argjson k "$checker" '. == $k + {exit: 1, since: "2026-10-28T10:00:00Z", documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null, evidence: []}' \
  "$run_dir/steps/r16/stored-order.json" >/dev/null || fail "a stored-order run with no summary line does not record null counts: $(cat "$run_dir/steps/r16/stored-order.json" 2>/dev/null)"
grep -qF 'stored-order: open database: failed to connect' "$run_dir/steps/r16/stored-order.txt" || fail "stored-order.txt does not hold the command's standard error"
[ "$(grep -c -- "^-n $ns cp $run_dir/envoy-dispatch $runner_pod:/work/envoy-dispatch " "$fake/kubectl.log")" = 1 ] ||
  fail "envoy-dispatch was copied into the runner again although the runner held it since up"
! grep -rlF -- "$pg_password" "$run_dir"/steps/*/stored-order.txt "$run_dir"/steps/*/stored-order.json || fail "a stored-order file holds the Postgres password"
start=$(grep '^replay-r16 ' "$fake/runner-starts") || fail "replay r16 started no loadgen run in the runner"
[[ $start == *" -build-commit $commit_ok "* && $start == *" -harness-commit cccccccccccccccccccccccccccccccccccccccc "* ]] ||
  fail "replay did not keep the harness image's revision separate from the measured server: $start"
for want in "env LOADTEST_ROOT=/work/root LOADTEST_GOMAXPROCS=16 /work/loadgen run -allow-foreign -source replay " \
  "-events 0 -requests 0 -replay-inputs /work/bundle -replay-rate 1 -replay-from 0 -replay-to 39m -rng-seed 1 -warmup 30s " \
  "-copy-meta /work/meta/r16.json" "-pprof http://dispatch-pprof.$ns.svc:6061" "-metrics http://dispatch.$ns.svc:8766" \
  "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
[[ $start =~ \ -token-file\ (/work/secrets/replay-r16\.[0-9a-f]+)/dispatch-token\  ]] || fail "replay r16's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
job_credentials replay-r16
job_credentials replay-checksum
grep -qE -- "sh /work/secrets/replay-checksum\.[0-9a-f]+ /work/loadgen replay-checksum -allow-foreign -url http://dispatch\.$ns\.svc:8766 -token-file /work/secrets/replay-checksum\.[0-9a-f]+/dispatch-token " "$fake/kubectl.log" ||
  fail "no loadgen replay-checksum was given its credentials' files: $(grep -F 'replay-checksum' "$fake/kubectl.log" | tail -n1)"
no_credential_in_args
pass "replay and replay-checksum read the copy's credentials from files the runner writes for each and removes when it ends, and no kubectl or jq call of up, seed, step, replay-prepare or replay carries one"

run_cluster collect --namespace "$ns" --upload-issue TEST-1
((RC == 0)) || fail "collect exited $RC"
! grep -qF -- "$pg_password" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md holds the Postgres password"

jq -e --arg session "$session_id" 'has("billing_label_key") and .billing_label_key == null and .session == $session' \
  "$run_dir/state.json" >/dev/null || fail "up did not record that billing was off"
(umask 077 && jq 'del(.billing_label_key)' "$run_dir/state.json" >"$tmp/legacy-state.json") &&
  mv -- "$tmp/legacy-state.json" "$run_dir/state.json"
mark=$(wc -l <"$fake/kubectl.log")
for billing in omitted empty; do
  if [[ $billing == omitted ]]; then
    run_cluster db-size --namespace "$ns" 16 60Gi
  else
    LOADTEST_BILLING_LABEL_KEY= run_cluster db-size --namespace "$ns" 16 60Gi
  fi
  [[ $RC == 1 ]] && grep -qF 'already attributes spend and requires LOADTEST_BILLING_LABEL_KEY' "$tmp/out" ||
    fail "db-size did not refuse a legacy attributed run with an $billing key"
done
awk -v start="$mark" 'NR > start && $3 ~ /^(scale|apply)$/ { changed = 1 } END { exit changed }' "$fake/kubectl.log" ||
  fail "db-size changed the copy while refusing to drop legacy attribution"
mark=$(wc -l <"$fake/applied.yaml")
LOADTEST_BILLING_LABEL_KEY=$billing_label_key OMP_SESSION_ID=other-session run_cluster db-size --namespace "$ns" 16 60Gi
((RC == 0)) || fail "db-size could not use the deployment key for a legacy run"
applied=$(sed -n "$((mark + 1)),\$p" "$fake/applied.yaml")
[ "$(pod_sessions <<<"$applied")" = "StatefulSet/postgres \"$session_id\"" ] ||
  fail "db-size did not keep the legacy run's originating session"
pass "db-size requires a deployment key for an older attributed run and reuses its originating session"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC"
}
part_typing() {


reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-typing
write_typing_bundle "$fake/bundle-fixture" "$fake/replay-ids"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC == 0)) || fail "up --browsertype-commit exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
assert_dispatch_checker "the typing run's state.json"
jq -e --arg c "$commit_bt" --arg s "$(sha256sum <"$run_dir/browsertype" | cut -d' ' -f1)" '.browsertype == {commit: $c, sha256: $s}' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the browsertype commit and binary's sha256: $(jq -c .browsertype "$run_dir/state.json")"
grep -qx -- "-C $(cd -- "$here/../../../.." && pwd) archive $commit_bt packages/envoy" "$fake/git.log" ||
  fail "up did not git archive packages/envoy of $commit_bt: $(cat "$fake/git.log")"
grep -qxE -- "GOWORK=off CGO_ENABLED=0 go build -buildvcs=false -o $LOADTEST_CLUSTER_ROOT/\.checker\.[^/]+/browsertype \./loadtest/browsertype" "$fake/go-browsertype.log" ||
  fail "up did not build a static browsertype with build_at_commit before the lock: $(cat "$fake/go-browsertype.log" 2>/dev/null)"
[ -x "$run_dir/browsertype" ] || fail "up did not move browsertype into $run_dir"
{ [ -s "$fake/go-dispatch.log" ] && [ -x "$run_dir/envoy-dispatch" ]; } || fail "up --browsertype-commit did not build the stored-order checker too"
[ -z "$(find "$run_dir" -maxdepth 1 -name '.build-src.*')" ] || fail "up left a build's scratch source in the run directory"
[ "$(grep -c -- "^-n $ns cp $run_dir/browsertype $runner_pod:/work/browsertype " "$fake/kubectl.log")" = 1 ] || fail "up did not copy browsertype into the runner"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
jq -n '{projects: ["LGA"], issues: [3, 1, 5, 2, 4 | {key: "LGA-\(.)", project: "LGA", artifact_id: "20000000-0000-4000-8000-00000000000\(.)"}]}' >"$run_dir/seed.json"
for c in "--typing-rate 0|--typing-rate '0' is not a number" "--typing-peers x|--typing-peers 'x' is not a whole number" \
  "--typing-docs 0|--typing-docs '0' is not a whole number"; do
  read -ra words <<<"${c%%|*}"
  run_cluster step --namespace "$ns" bad 1 --typing "${words[@]}"
  { ((RC != 0)) && grep -qF -- "${c#*|}" "$tmp/out"; } || fail "step accepted --typing ${c%%|*}"
  [ ! -e "$run_dir/steps/bad" ] || fail "step --typing ${c%%|*} made its step directory"
done

FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing 10 --duration 1m --typing --typing-docs 3 --typing-peers 3 --typing-rate 2.5
((RC == 0)) || fail "step --typing exited $RC"
tdir=$run_dir/steps/10x-typing
want_docs=$(printf '20000000-0000-4000-8000-00000000000%s\n' 4 3 2)
grep -qxF -- "plan-docs -json -seed $run_dir/seed.json -sessions 400 -top 3 -events 40 -warmup 30s -duration 1m -rng-seed 1" "$fake/loadgen.log" ||
  fail "the step did not choose its typing documents with loadgen plan-docs over its own flags: $(grep '^plan-docs' "$fake/loadgen.log")"
[ "$(cat "$fake/runner/work/typing/10x-typing.docs")" = "$want_docs" ] ||
  fail "the step's typing documents are not the 3 plan-docs plans the most versions for: $(cat "$fake/runner/work/typing/10x-typing.docs" 2>/dev/null)"
! grep -q 'WARNING: step 10x-typing:' "$tmp/out" ||
  fail "a step whose 3rd typed document has 30 planned versions warned: $(grep 'WARNING: step 10x-typing:' "$tmp/out")"
grep -qxF -- "typing-10x-typing /work/browsertype -url http://dispatch.$ns.svc:8766 -identity-header X-Dispatch-User -person browsertype -artifacts-file /work/typing/10x-typing.docs -peers 3 -rate 2.5 -duration 10610s -seed 1 -protect Revision token" \
  "$fake/runner-starts" || fail "browsertype did not start with the step's flags: $(grep '^typing-' "$fake/runner-starts")"
bt_start=$(grep -F 'typing-10x-typing /work/browsertype ' "$fake/runner-starts")
{ [[ $bt_start != *-token-file* ]] && [[ $bt_start != *-session* ]]; } ||
  fail "browsertype still starts with the agent token's flags: $bt_start"
[[ $bt_start == *" -person browsertype "* ]] || fail "browsertype's start line names no -person: $bt_start"
# shellcheck disable=SC2016 # the runner script an older cluster.sh wrote the token with
! grep -qF 'cat >"$1/token"' "$fake/kubectl.log" ||
  fail "a kubectl call of the typing path wrote a token into the runner: $(grep -F 'cat >"$1/token"' "$fake/kubectl.log" | tail -n1)"
[ ! -e "$fake/runner/work/typing/token" ] ||
  fail "the typing path left a token in the runner: $(cat "$fake/runner/work/typing/token")"
grep -E 'browsertype|/work/typing|sh typing-' "$fake/kubectl.log" >"$tmp/typing-calls" || fail "kubectl.log holds no browsertype call"
! grep -qF -- "$dispatch_token" "$tmp/typing-calls" || fail "a browsertype kubectl call carries the agent token on its command line"
job_credentials step-10x-typing
! grep -q '^typing-' "$fake/runner-credentials" ||
  fail "a browsertype job was given the copy's credentials: $(grep '^typing-' "$fake/runner-credentials")"
! grep -rqF -- "$dispatch_token" "$tdir" || fail "a file under the step directory holds the agent token: $(grep -rlF -- "$dispatch_token" "$tdir")"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "step --typing printed the agent token"
docs_at=$(line_of "$runner_pod:/work/typing/10x-typing.docs") bt_at=$(line_of 'sh typing-10x-typing /work/browsertype ') lg_at=$(line_of ' sh step-10x-typing ')
so_at=$(line_of '/work/envoy-dispatch stored-order' last) kill_at=$(line_of 'kill -TERM' last)
grep -n -- 'kill -TERM' "$fake/kubectl.log" | tail -n1 | grep -qF 'sh typing-10x-typing' || fail "the SIGTERM did not go to typing-10x-typing"
((docs_at < bt_at && bt_at < lg_at && lg_at < so_at && so_at < kill_at)) ||
  fail "the order is not the document list, browsertype, loadgen, stored-order, SIGTERM (kubectl.log lines $docs_at, $bt_at, $lg_at, $so_at, $kill_at)"
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log")
[ "${#so_calls[@]}" = 2 ] ||
  fail "a typing step ran ${#so_calls[@]} stored-order commands, not the typed documents' and then every document's: $(printf '%s\n' "${so_calls[@]}")"
mapfile -t want_docs_a <<<"$want_docs"
typed_args=$(printf -- ' --artifact %s' "${want_docs_a[@]}")
[[ ${so_calls[0]} == *" sh 7200 2026-10-28T10:00:00Z$typed_args" ]] ||
  fail "the first stored-order call is not the typed documents' within the bound: ${so_calls[0]}"
{ [[ ${so_calls[1]} =~ \ sh\ ([0-9]+)\ 2026-10-28T10:00:00Z$ ]] && ((BASH_REMATCH[1] > 0 && BASH_REMATCH[1] <= 7200)); } ||
  fail "the second stored-order call is not the run over every document within what is left of the bound: ${so_calls[1]}"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$tdir/stored-order-typed.txt" ||
  fail "stored-order-typed.txt does not hold the typed call's output: $(cat "$tdir/stored-order-typed.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null}' \
  "$tdir/stored-order-typed.json" >/dev/null || fail "the typed call's stored-order-typed.json is wrong: $(cat "$tdir/stored-order-typed.json" 2>/dev/null)"
grep -qF 'step 10x-typing: stored-order over the 3 typed documents (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2' "$tmp/out" ||
  fail "the typed stored-order call printed no line of its own"
grep -qx 'artifact=a peer=1 sent=38 skipped=0 errors=0 error=""' "$tdir/browsertype.txt" || fail "browsertype.txt does not hold browsertype's output"
jq -e --arg c "$commit_bt" --argjson d "$(jq -Rn '[inputs]' <<<"$want_docs")" \
  --argjson p "$(jq -nc --args '{($ARGS.positional[0]): 60, ($ARGS.positional[1]): 40, ($ARGS.positional[2]): 30}' "${want_docs_a[@]}")" \
  '. == {commit: $c, docs: $d, planned_versions: $p, peers: 3, rate: 2.5, exit: 0, sent: 78, skipped: 1, errors: 0}' "$tdir/browsertype.json" >/dev/null ||
  fail "browsertype.json is wrong: $(cat "$tdir/browsertype.json")"
grep -qF 'step 10x-typing: browsertype exit 0: sent=78 skipped=1 errors=0' "$tmp/out" || fail "step --typing did not print browsertype's sums"
[ ! -f "$tdir/step-failed.json" ] || fail "a typing step was marked failed: $(cat "$tdir/step-failed.json")"

FAKE_TYPING_RC=1 FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing-err 10 --duration 1m --typing
((RC == 0)) || fail "step --typing with a peer error exited $RC"
grep -qF 'WARNING: step 10x-typing-err: typed document number 20 has 0 planned versions, under the 10 versions INFRA-707'"'"'s acceptance 2 needs of every typed document (loadgen plan-docs named 5 documents of --typing-docs 20); the step runs on' "$tmp/out" ||
  fail "a step whose 20th typed document has no planned version did not warn: $(grep WARNING "$tmp/out")"
grep -q '^typing-10x-typing-err .* -peers 2 -rate 5 ' "$fake/runner-starts" || fail "step --typing's defaults are not 2 peers at 5 keystrokes/s"
jq -e '.exit == 1 and .errors == 1 and .sent == 78 and (.docs | length) == 5 and (.planned_versions | length) == 5
  and .planned_versions["20000000-0000-4000-8000-000000000005"] == 7' "$run_dir/steps/10x-typing-err/browsertype.json" >/dev/null ||
  fail "browsertype.json with a peer error is wrong: $(cat "$run_dir/steps/10x-typing-err/browsertype.json")"

FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare for the typing replay exited $RC"
run_cluster replay --namespace "$ns" r16-typing --to 5m --typing --typing-docs 2
((RC == 0)) || fail "replay --typing exited $RC"
grep -qF -- "-d dispatch -v ON_ERROR_STOP=1 -At -c select logged_id, local_id from public.loadtest_replay_ids where kind = 'artifact'" "$fake/kubectl.log" ||
  fail "replay --typing did not read public.loadtest_replay_ids from database dispatch"
jq -e --arg a "$typing_l1" --arg b "$typing_l2" '.docs == [$a, $b] and .exit == 0 and .planned_versions == null' "$run_dir/steps/r16-typing/browsertype.json" >/dev/null ||
  fail "replay --typing did not type into the 2 documents the window writes most, with no planned versions: $(cat "$run_dir/steps/r16-typing/browsertype.json")"
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log" | tail -n2)
[[ ${so_calls[0]} == *" --artifact $typing_l1 --artifact $typing_l2" && ${so_calls[1]} != *--artifact* ]] ||
  fail "replay --typing did not run the typed documents' stored-order call first: $(printf '%s\n' "${so_calls[@]}")"
bt_at=$(line_of 'sh typing-r16-typing /work/browsertype ') lg_at=$(line_of ' sh replay-r16-typing ') kill_at=$(line_of 'kill -TERM' last)
so_at=$(line_of '/work/envoy-dispatch stored-order' last)
((bt_at < lg_at && lg_at < so_at && so_at < kill_at)) || fail "replay --typing's order is not browsertype, loadgen, stored-order, SIGTERM"

run_cluster step --namespace "$ns" plain 1 --duration 1m
((RC == 0)) || fail "step plain exited $RC"
{ [ ! -e "$run_dir/steps/plain/browsertype.json" ] && ! grep -q '^typing-plain ' "$fake/runner-starts"; } || fail "a step without --typing ran browsertype"
run_cluster collect --namespace "$ns"
((RC == 0)) || fail "collect of the typing run exited $RC"
grep -qF "built from commit $commit_bt" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md does not name the browsertype commit"
sed -n '/^| --- /,$p' "$run_dir/STORED-ORDER.md" | tail -n +2 | awk -F' [|] ' '{ print $1 " " $(NF - 6) " " $NF }' >"$tmp/typing-column"
printf '%s\n' '| 10x-typing 2 78 |' '| 10x-typing-err 2 78 |' '| r16-typing 2 78 |' '| plain none none |' | diff -u - "$tmp/typing-column" >&2 ||
  fail "STORED-ORDER.md's typed documents and typing columns are not each step's typed count and sent updates, or none"
[ "$(logged_steps 'curves -out')" = plain ] || fail "collect's curves took a typing step: '$(logged_steps 'curves -out')'"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the typing run exited $RC"
pass "up --browsertype-commit builds browsertype; step and replay --typing start it before loadgen as people (-identity-header, -person, no token anywhere), type into the documents their own writes plan the most versions for, stop it after the stored-order commands, and record browsertype.txt and browsertype.json; a peer error is no step failure; collect's STORED-ORDER.md has the typed and typing columns and its curves leave typing steps out"
}

part_open_docs() {


local run job dispatch_token mark odir create_line delete_line copy_at start want
export FAKE_FAST_SLEEP="1 10"
job_doc() { awk '/^# drive\.yaml:/ { doc = ""; on = 1 } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml"; }
job_at() { awk -v w="$1" '$1 == w { v = $2 } END { print v }' "$fake/drive-job.log" 2>/dev/null; }
od_line() {
  local n
  n=$(awk -v m="$1" -v p="$2" 'NR > m && index($0, p) { n = NR } END { if (n) print n }' "$fake/kubectl.log")
  [ -n "$n" ] || fail "kubectl.log has no '$2' after line $1"
  printf '%s\n' "$n"
}
# shellcheck disable=SC2329 # wait_for calls it by name
no_drive_secrets() { ! compgen -G "$fake/drive/work/secrets/drive.*" >/dev/null; }

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-open-docs
LOADTEST_BILLING_LABEL_KEY=$billing_label_key OMP_SESSION_ID=$session_id DISPATCH_SESSION_ID=other-session \
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-memory 21Gi --attribute-spend
((RC == 0)) || fail "up --dispatch-memory 21Gi exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
applied=$(cat "$fake/applied.yaml" "$fake/created.yaml") || fail "up produced no manifests to check for billing"
[ "$(pod_sessions <<<"$applied" | LC_ALL=C sort)" = "$(pods_with "\"$session_id\"")" ] ||
  fail "up did not label each pod template and the bare runner with the selected session"
jq -e --arg key "$billing_label_key" --arg session "$session_id" \
  '.billing_label_key == $key and .session == $session' "$run_dir/state.json" >/dev/null ||
  fail "up did not record the billing key and originating session"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$run"
  mapfile -t values < <(manifest_values)
  job=$(render_manifest "$here/manifests/drive.yaml" "${values[@]}" DRIVE_DEADLINE=5400) || fail "drive.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$job" || fail "drive.yaml keeps a placeholder once rendered: $job"
  for want in 'apiVersion: batch/v1' 'kind: Job' '  name: drive' "  namespace: $ns" '  backoffLimit: 0' '  activeDeadlineSeconds: 5400' \
    '      restartPolicy: Never' '      automountServiceAccountToken: false' '      enableServiceLinks: false' \
    "          image: $(state .images.runner)" '          command: [sleep, "5400"]' '              mountPath: /work' '          emptyDir:'; do
    grep -qxF -- "$want" <<<"$job" || fail "drive.yaml renders no line '$want': $job"
  done
  for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
    "\"$billing_label_key\": \"$session_id\""; do
    [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "drive.yaml does not label both the Job and its pod with '$want': $job"
  done
  { [ "$(grep -cxF '              cpu: "4"' <<<"$job")" = 2 ] && [ "$(grep -cxF '              memory: 8Gi' <<<"$job")" = 2 ] &&
    [ "$(grep -cxF '              ephemeral-storage: 5Gi' <<<"$job")" = 2 ]; } ||
    fail "drive.yaml's container does not request and limit 4 CPU, 8Gi and 5Gi of ephemeral storage: $job"
  for bad in 0 9x; do
    refusal=$( (render_manifest "$here/manifests/drive.yaml" "${values[@]}" "DRIVE_DEADLINE=$bad") 2>&1) &&
      fail "drive.yaml rendered a deadline of '$bad'"
    [[ $refusal == *"DRIVE_DEADLINE value '$bad' is not a valid drive_deadline"* ]] ||
      fail "the refusal of a deadline of '$bad' does not name it: $refusal"
  done
)
pass "drive.yaml renders a batch/v1 Job of the run's labels on the Job and its pod, the runner's image, backoffLimit 0, the deadline as activeDeadlineSeconds and its container's sleep, 4 CPU / 8Gi request = limit and /work an emptyDir; a deadline of another shape is refused"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")

cp -- "$run_dir/state.json" "$tmp/attributed-state.json"
(umask 077 && jq 'del(.billing_label_key)' "$run_dir/state.json" >"$tmp/legacy-drive-state.json") &&
  mv -- "$tmp/legacy-drive-state.json" "$run_dir/state.json"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster open-docs --namespace "$ns" od-missing-key --multiple 2
[[ $RC == 1 ]] && grep -qF 'already attributes spend and requires LOADTEST_BILLING_LABEL_KEY' "$tmp/out" ||
  fail "open-docs did not require a deployment key for the legacy run"
awk -v start="$mark" 'NR > start && $3 ~ /^(apply|create|delete|scale)$/ { changed = 1 } END { exit changed }' "$fake/kubectl.log" ||
  fail "open-docs changed the copy before refusing to drop legacy attribution"
[ ! -e "$run_dir/steps/od-missing-key" ] || fail "open-docs started the step before validating billing"
mv -- "$tmp/attributed-state.json" "$run_dir/state.json"
pass "open-docs refuses a missing legacy billing key before resetting the copy"

mark=$(wc -l <"$fake/kubectl.log")
odir=$run_dir/steps/od-pass
OMP_SESSION_ID=other-session LOADTEST_BILLING_LABEL_KEY=other.example/session FAKE_DRIVE_SAMPLED=$odir/drive-cgroup.jsonl \
  run_cluster open-docs --namespace "$ns" od-pass --multiple 2 --warmup 1m --duration 2m --updates-per-minute 0.5
((RC == 0)) || fail "open-docs od-pass exited $RC"
[ ! -e "$odir/step-failed.json" ] || fail "a drive that ended on its own left a step failure: $(cat "$odir/step-failed.json")"
job=$(job_doc)
for want in 'kind: Job' '  activeDeadlineSeconds: 1980' '          command: [sleep, "1980"]'; do
  grep -qxF -- "$want" <<<"$job" || fail "open-docs created no Job of the drive's deadline (1m + 2m + 30 min) with '$want': $job"
done
for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
  "\"$billing_label_key\": \"$session_id\""; do
  [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "the drive's Job and its pod do not both carry '$want': $job"
done
[ "$(pod_sessions <<<"$job")" = "Job/drive \"$session_id\"" ] ||
  fail "open-docs did not label the drive's pod with the originating session"
create_line=$(job_at create) delete_line=$(job_at delete)
((mark < create_line && create_line < delete_line)) || fail "open-docs did not create the drive's Job and then delete it (kubectl.log lines $create_line, $delete_line)"
grep -qxF -- "-n $ns cp $run_dir/loadgen drive-x7k2p:/work/loadgen -c drive" "$fake/kubectl.log" ||
  fail "open-docs did not copy the run's loadgen into the drive's pod"
! grep -qF 'drive-x7k2p:/work/open-docs-' "$fake/kubectl.log" ||
  fail "open-docs copied a reading file into the drive's pod: $(grep -F 'drive-x7k2p:/work/open-docs-' "$fake/kubectl.log")"
start=$(awk -v m="$mark" 'NR > m && index($0, " exec -i drive-x7k2p -c drive -- sh -c ") && index($0, "/work/loadgen open-docs ")' "$fake/kubectl.log" | tail -n1)
want=" sh (/work/secrets/drive\\.[0-9a-f]{16}) /work/loadgen open-docs -url http://dispatch\\.$ns\\.svc:8766 -multiple 2 -project LGD -token-file (/work/secrets/drive\\.[0-9a-f]{16})/dispatch-token -warmup 1m -duration 2m -updates-per-minute 0\\.5 -out /work/out$"
{ [[ $start =~ $want ]] && [ "${BASH_REMATCH[1]}" = "${BASH_REMATCH[2]}" ]; } ||
  fail "open-docs did not start loadgen open-docs of the reading it carries (no -mix) in the drive's pod, on an exec given its standard input, with the drive's flags and its token's file in the directory that start claims: $start"
grep -qxF -- "600 700 $dispatch_token" "$fake/drive-credentials" ||
  fail "the drive did not read the copy's Dispatch agent token from a file of mode 600 in a directory of mode 700: $(cat "$fake/drive-credentials" 2>/dev/null)"
! grep -qF -- "$dispatch_token" "$fake/kubectl.log" || fail "a kubectl call carries the copy's Dispatch agent token as an argument: $(grep -F -- "$dispatch_token" "$fake/kubectl.log" | head -n1)"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "open-docs printed the copy's Dispatch agent token"
! grep -rqF -- "$dispatch_token" "$odir" || fail "a file of the step directory holds the copy's Dispatch agent token: $(grep -rlF -- "$dispatch_token" "$odir")"
wait_for "the drive's token directory to be removed once the drive ended" no_drive_secrets
cmp -s -- "$fake/drive/work/out/open-docs.json" "$odir/open-docs.json" || fail "open-docs did not copy the drive's report back"
grep -qx 'open-docs: holding 70 documents, 98 sockets' "$odir/open-docs.log" || fail "open-docs did not copy the drive's log back: $(cat "$odir/open-docs.log" 2>/dev/null)"
copy_at=$(od_line "$mark" "exec drive-x7k2p -c drive -- cat /work/out/open-docs.json")
((copy_at < delete_line)) || fail "the drive's report was read (kubectl.log line $copy_at) after its Job was deleted (line $delete_line)"
pass "open-docs creates the drive's Job with the run's labels and the session, copies loadgen and no reading file into its pod, gives it the token on an exec's standard input (a file of mode 600 in a directory of mode 700, removed once the drive ends) and never as an argument, starts loadgen open-docs of the reading it carries with the drive's flags, and copies the report and log back before it deletes the Job"

mark=$(own_calls_mark)
CLUSTER_TEST_JQ_FAULT='"NAMESPACE=' run_cluster_override "$jq_fault" open-docs --namespace "$ns" od-values --multiple 1 --warmup 1m --duration 2m
{ ((RC != 0)) && grep -qF "reading state.json's values for the drive's Job" "$tmp/out" && grep -qF 'failed, so it was not created' "$tmp/out"; } ||
  fail "open-docs whose read of state.json's values for the drive's Job failed did not stop naming the read: exit $RC: $(tail -n 3 "$tmp/out")"
! own_calls_since "$mark" | grep -qE -- "^-n $ns create " || fail "open-docs created the drive's Job after its read of state.json's values failed"
pass "drive_create creates no Job, and says why, where its read of state.json's values fails"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the drive's run exited $RC"
unset FAKE_FAST_SLEEP
}
part_open_docs_beside() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-open-docs-beside
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(tail -n 3 "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(tail -n 3 "$tmp/out")"
FAKE_DRIVE_PARTIAL=1 FAKE_DRIVE_UNTIL_TERM=1 run_cluster_override 'DRIVE_BESIDE_WARMUP=1s DRIVE_HOLD_MARGIN_SECONDS=2' \
  step --namespace "$ns" odp 1 --duration 1m --open-docs 1
((RC == 0)) || fail "a step beside a drive that held part of its documents at the warm-up's end exited $RC: $(tail -n 5 "$tmp/out")"
grep -qE "^[a-z-]*.sh: open-docs odp: at the warm-up's end it held 1 of [1-9][0-9]* documents, 1 of [1-9][0-9]* sockets; the load starts, and open-docs-judge judges the documents it held\$" "$tmp/out" ||
  fail "the step did not say it starts its load beside the part of the documents the drive held: $(grep -F 'open-docs odp' "$tmp/out")"
{ grep -q '^step-odp ' "$fake/runner-starts" && [ ! -e "$run_dir/steps/odp/step-failed.json" ]; } ||
  fail "the step sent no load, or was marked failed, beside a drive that held part of its documents: $(cat "$run_dir/steps/odp/step-failed.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the step beside the drive exited $RC: $(cat "$tmp/out")"
pass "a step with --open-docs starts its load beside a drive that synced part of its sockets by the warm-up's end, saying how much it held, and leaves open-docs-judge to judge the documents it held"
}
part_units() {

for case_ in fail shape; do
  reset_fake
  if [ "$case_" = fail ]; then
    FAKE_LOADGEN_FAIL=oidc-mint run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint failed, so the copy has no token issuer for its listener"
  else
    FAKE_MINT_TOKEN=not-a-token run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint answered no P-256 key id, point and token of the shapes the copy's issuer serves"
    ! grep -qF not-a-token "$tmp/out" || fail "up's refusal of the minted token repeats it"
  fi
  ((RC == 1)) || fail "up with a mint that $case_ exited $RC, not 1"
  grep -qF "$want" "$tmp/out" || fail "up's refusal of a mint that $case_ does not say: $want"
  ! grep -q "^-n $ns apply " "$fake/kubectl.log" && [ ! -s "$fake/applied.yaml" ] || fail "up applied a manifest after a mint that $case_"
  mint_run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
  [ -d "$mint_run_dir/tmp" ] && [ -z "$(find "$mint_run_dir/tmp" -name 'account-token.*')" ] ||
    fail "up left the file for Dispatch's minted token in $mint_run_dir/tmp after a mint that $case_"
  run_cluster down --namespace "$ns"
  ((RC == 0)) || fail "down after the up whose mint $case_ exited $RC"
done
pass "up stops before any manifest when loadgen oidc-mint fails or answers a token of another shape, leaving no answer file"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns RUN=lt-20261028t120000-abcd CMD=down STATE=$tmp/held-state.json ready=false
  snapshot_read() { printf '{"status": {"readyToUse": %s}}\n' "$ready"; }
  echo '{"steps": {"load": {"ended_at": "2026-12-29T00:00:00Z"}}, "snapshot": {"name": "copy-a"}}' >"$STATE"
  [ -z "$(held_copy_stays "")" ] || fail "down keeps a run whose copy is not finished"
  echo '{"steps": {"copy": {"ended_at": "2026-12-29T00:00:00Z"}}, "snapshot": {"name": "copy-a", "ready": true}}' >"$STATE"
  [[ $(held_copy_stays "") == "the snapshot copy-a of the finished copy of run $RUN is not ready to use, "* ]] || fail "down removes a finished copy whose snapshot is not ready: $(held_copy_stays "")"
  [ -z "$(held_copy_stays --discard-copy)" ] || fail "down --discard-copy keeps the copy"
  ready=true
  [ -z "$(held_copy_stays "")" ] || fail "down keeps a finished copy whose snapshot is ready"
)
pass "down keeps a finished copy until its snapshot is ready to use, or --discard-copy says that it may go"


(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  digest=sha256:$(printf '%064d' 7)
  values=(NAMESPACE=loadtest RUN_ID=lt-20261028t120000-abcd STORAGE_CLASS=premium-rwo DISPATCH_NAME=dispatch DISPATCH_ROLE=dispatch DISPATCH_BUILD= "DISPATCH_COMMAND=[/usr/local/bin/envoy-dispatch]"
    "OIDC_ISSUER=http://oidc-issuer.$ns.svc:8080"
    "ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest" "LISTENER_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest"
    "PG_IMAGE=mirror.gcr.io/library/postgres@$digest" "PG_EXTENSIONS_IMAGE=ghcr.io/cybermonklabs/legion/ci@$digest" "SOCAT_IMAGE=mirror.gcr.io/alpine/socat@$digest"
    "RUNNER_IMAGE=mirror.gcr.io/library/debian@$digest" "NATS_IMAGE=registry.example.com/hub/nats@$digest")
  mapfile -t -O "${#values[@]}" values < <(pg_tier 16 60 | jq -r '"PG_TIER=\(.tier)", "PG_CPU=\(.cpu)", "PG_MEMORY=\(.memory)",
    (.settings | del(.max_wal_size) | to_entries[] | "PG_\(.key | ascii_upcase)=\(.value)")')
  values+=(PG_VOLUME=100Gi PG_DATA_SNAPSHOT= NATS_CLAIM=114Gi DISPATCH_MEMORY=32Gi RUNNER_CPU=8 RUNNER_MEMORY=16Gi LISTENER_CPU=2 LISTENER_MEMORY=3Gi DISPATCH_LISTENER_CPU=500m DISPATCH_LISTENER_MEMORY=1Gi "PG_PASSWORD=$(random_hex 24)" "DISPATCH_TOKEN=$(random_hex 32)" "LISTENER_TOKEN=$(random_hex 32)" "SIGNING_KEY=$(random_hex 32)"
    "PUSH_VAPID_KEY=$(printf 'v%.0s' {1..43})"
    "STUB_CHAT_KEY=$(random_hex 32)" "SIGN_IN_CLIENT_SECRET=$(random_hex 32)" SIGN_IN_ISSUER_IP=10.96.0.77 "STUB_BROKER_KEY=$(random_hex 32)" LEGION_STATE_TOKEN_URLS=
    "ACCOUNT_JWT=fake-jose-header.fake-claims.fake-signature" "OIDC_KEY_ID=$(printf 'k%.0s' {1..43})"
    "OIDC_KEY_X=$(printf 'x%.0s' {1..43})" "OIDC_KEY_Y=$(printf 'y%.0s' {1..43})"
    "DSN_HOST=postgres.loadtest.svc" DSN_PORT=5432 DSN_LOGIN_SECRET=postgres-credentials DSN_SSLMODE=disable
    DSN_INSTANCE=postgres DSN_DBNAME=dispatch DATABASE_URL_KEY=DATABASE_URL PG_COMPUTE_CLASS=dispatch-scratch-db
    DISPATCH_SERVICE=dispatch DISPATCH_API=true DISPATCH_ROLES= DISPATCH_LOG= DISPATCH_CPU=16 DISPATCH_REPLICAS=0 DISPATCH_MIGRATE_STEP= DISPATCH_FINAL_METRICS_LOG=1 DISPATCH_OUTBOX_LANE_WINDOW= DISPATCH_ACCESS_ACCOUNTS= DISPATCH_VERSION_PASS= ENVOY_SERVICE=dispatch-listener
    DISPATCH_LISTENER_REPLICAS=0 GRACE_SECONDS=35 PRESTOP_SECONDS=5 MIGRATE_NAME=migrate-dispatch MIGRATE_DEADLINE=1800 RUNNER_DEADLINE=43200)
  mapfile -t -O "${#values[@]}" values < <(probe_values /healthz)
  local deadlines=() dcmd
  for dcmd in prepare derive shape tenfold all up replay-mix restore; do deadlines+=("$(CMD=$dcmd JOB_DEADLINE_SECONDS=172800 job_pod_deadline "$RUNNER_DEADLINE_SECONDS")"); done
  deadlines+=("$(CMD=tenfold JOB_DEADLINE_SECONDS="" job_pod_deadline "$RUNNER_DEADLINE_SECONDS")")
  [ "${deadlines[*]}" = "172800 172800 172800 172800 172800 172800 43200 43200 43200" ] ||
    fail "the pods' deadlines of prepare, derive, shape, tenfold, all, up, replay-mix and restore in a Job of 172800 s, and of tenfold in none, are not the Job's for the commands that make the runner or a whole fill and 12 hours for the others: ${deadlines[*]}"
  grep -qx '  activeDeadlineSeconds: 172800' <(render_manifest "$MANIFESTS/runner.yaml" "${values[@]/#RUNNER_DEADLINE=43200/RUNNER_DEADLINE=172800}" OMP_SESSION=) ||
    fail "runner.yaml does not render the run's deadline as the runner Job's activeDeadlineSeconds"
  for setting in "${POOL_SETTINGS[@]}"; do
    values+=("$setting=")
  done
  out=$(render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" OMP_SESSION=)
  [ "$(grep -cx '              ephemeral-storage: 10Gi' <<<"$out")" = 2 ] && grep -qx '            sizeLimit: 8Gi' <<<"$out" ||
    fail "runner.yaml does not size /work at 8Gi within 10Gi of ephemeral storage: $(grep -n 'sizeLimit\|ephemeral-storage' <<<"$out")"
  manifests=(secrets.yaml.tmpl postgres.yaml nats.yaml oidc-issuer.yaml listener.yaml dispatch-listener.yaml dispatch.yaml runner.yaml stub-identity.yaml session-list.yaml)
  values+=("OMP_SESSION=$session_id")
  for m in "${manifests[@]}"; do
    out=$(render_manifest "$MANIFESTS/$m" "${values[@]}") || fail "$m did not render"
    ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$out" || fail "$m keeps a placeholder once rendered"
    if grep -E '^[[:space:]]*image:' <<<"$out" | grep -vqE '@sha256:[0-9a-f]{64}$'; then
      fail "$m names an image not by digest"
    fi
  done
  probe_of() {
    awk -v p="          $1:" '$0 == p { f = 1; next } f && !/^            / { exit } f { sub(/^ +/, ""); printf "%s%s", sep, $0; sep = "; " }'
  }
  probes_are() {
    local what=$1 text=$2 probe want
    shift 2
    while (($# > 0)); do
      probe=$1 want=$2
      shift 2
      [ "$(probe_of "$probe" <<<"$text")" = "$want" ] || fail "$what's $probe is not production's '$want': $(probe_of "$probe" <<<"$text")"
    done
  }
  probes_are listener "$(render_manifest "$MANIFESTS/listener.yaml" "${values[@]}")" \
    livenessProbe 'exec:; command: [curl, -sS, --max-time, "8", -o, /dev/null, http://127.0.0.1:9020/healthz]; periodSeconds: 10; timeoutSeconds: 10; failureThreshold: 6' \
    readinessProbe 'exec:; command: [curl, -sS, --fail, --max-time, "6", -o, /dev/null, http://127.0.0.1:9020/readyz]; periodSeconds: 10; timeoutSeconds: 8; failureThreshold: 3' \
    startupProbe 'exec:; command: [curl, --disable, -sS, --fail, --max-time, "5", -o, /dev/null, http://127.0.0.1:9020/readyz]; periodSeconds: 10; timeoutSeconds: 6; failureThreshold: 60'
  probes_are dispatch-listener "$(render_manifest "$MANIFESTS/dispatch-listener.yaml" "${values[@]}")" \
    livenessProbe 'exec:; command: [curl, -sS, -o, /dev/null, --max-time, "8", http://127.0.0.1:9020/livez]; periodSeconds: 10; timeoutSeconds: 9; failureThreshold: 3' \
    readinessProbe 'exec:; command: [curl, -fsS, http://127.0.0.1:9020/healthz]; periodSeconds: 5; timeoutSeconds: 6; failureThreshold: 2' \
    startupProbe 'exec:; command: [curl, -sS, -o, /dev/null, --max-time, "8", http://127.0.0.1:9020/livez]; periodSeconds: 5; timeoutSeconds: 9; failureThreshold: 60'
  local live='exec:; command: [curl, -sS, -o, /dev/null, --max-time, "8", http://127.0.0.1:8766/livez]; periodSeconds: 10; timeoutSeconds: 9; failureThreshold: 3' probe
  mapfile -t probe < <(probe_values /readyz)
  probes_are "a Dispatch that carries the migrate step" "$(render_manifest "$MANIFESTS/dispatch.yaml" "${probe[@]}" "${values[@]}")" livenessProbe "$live" \
    readinessProbe 'exec:; command: [curl, -fsS, http://127.0.0.1:8766/readyz]; initialDelaySeconds: 2; periodSeconds: 5; timeoutSeconds: 2; failureThreshold: 3' \
    startupProbe 'exec:; command: [curl, -fsS, http://127.0.0.1:8766/livez]; periodSeconds: 2; timeoutSeconds: 2; failureThreshold: 30'
  probes_are "an older Dispatch, which migrates at boot," "$(render_manifest "$MANIFESTS/dispatch.yaml" "${values[@]}")" livenessProbe "$live" \
    readinessProbe 'exec:; command: [curl, -fsS, http://127.0.0.1:8766/healthz]; initialDelaySeconds: 5; periodSeconds: 10; timeoutSeconds: 3; failureThreshold: 3' \
    startupProbe 'exec:; command: [curl, -sS, -o, /dev/null, --max-time, "8", http://127.0.0.1:8766/livez]; periodSeconds: 10; timeoutSeconds: 9; failureThreshold: 180'
  out=$(render_manifest "$MANIFESTS/nats.yaml" "${values[@]}") || fail "nats.yaml did not render"
  { [ "$(grep -cxF "        image: registry.example.com/hub/nats@$digest" <<<"$out")" = 1 ] && [ "$(grep -c '^        image: .*/library/nats@' <<<"$out")" = 0 ] &&
    [ "$(grep -cE '^        image: .*/(nats-server-config-reloader|nats-box)@' <<<"$out")" = 2 ]; } ||
    fail "nats.yaml does not run NATS_IMAGE in its nats container alone: $(grep 'image:' <<<"$out")"
  local value
  for setting in "${POOL_SETTINGS[@]}" DISPATCH_ROLES; do
    value=7
    [ "$setting" != DISPATCH_ROLES ] || value=api,rooms
    out=$(render_manifest "$MANIFESTS/dispatch.yaml" "$setting=$value" "${values[@]}") || fail "dispatch.yaml did not render with $setting=$value"
    grep -qxF "            - {name: $setting, value: \"$value\"}" <<<"$out" || fail "dispatch.yaml renders no env line of $setting, which up sets"
    out=$(render_manifest "$MANIFESTS/dispatch-migrate.yaml" "$setting=$value" "${values[@]}") ||
      fail "dispatch-migrate.yaml did not render with $setting=$value"
    ! grep -qF "{name: $setting," <<<"$out" || fail "dispatch-migrate.yaml renders the Deployment's $setting into the migrate Job"
    for m in dispatch.yaml dispatch-migrate.yaml; do
      out=$(render_manifest "$MANIFESTS/$m" "${values[@]}") || fail "$m did not render"
      ! grep -qF "{name: $setting," <<<"$out" || fail "$m renders $setting for a run that sets none"
    done
  done
  for m in dispatch.yaml dispatch-migrate.yaml; do
    out=$(render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782" \
      "${values[@]}") || fail "$m did not render with the Legion bindings"
    grep -qxF "            - {name: DISPATCH_LEGION_STATE_TOKEN_URLS, value: \"LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782\"}" <<<"$out" ||
      fail "$m renders no binding of each project's bearer to the Legion stand-in"
    out=$(render_manifest "$MANIFESTS/$m" "${values[@]}") || fail "$m did not render"
    ! grep -qF DISPATCH_LEGION_STATE_TOKEN_URLS <<<"$out" || fail "$m renders Legion bindings for a run that binds none"
    ! (render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://legion.legion.svc:13370" \
      "${values[@]}") >/dev/null 2>&1 || fail "$m rendered a Legion bearer bound to a URL other than the stand-in's"
  done
  for m in dispatch.yaml dispatch-migrate.yaml; do
    out=$(render_manifest "$MANIFESTS/$m" ENVOY_SERVICE=session-list "${values[@]}") || fail "$m did not render with the session list's Service"
    grep -A1 -- '- name: ENVOY_URL$' <<<"$out" | grep -qxF '              value: http://session-list.loadtest.svc:9020' ||
      fail "$m does not call the session list's Service as its listener: $(grep -A1 ENVOY_URL <<<"$out")"
  done
  local mw_why="the test's worker has no record of the day"
  out=$(render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-latency=1s" "STUB_MERGE_WINDOW_NO_RECORD=$mw_why" "${values[@]}") ||
    fail "stub-merge-window.yaml did not render at its fallback"
  [ "$(grep -A4 -x '          args:' <<<"$out")" = "$(printf '          args:\n            - stub-merge-window\n            - -listen=:8780\n            - "-latency=1s"\n            - "-no-record=%s"' "$mw_why")" ] ||
    fail "stub-merge-window.yaml does not run the stand-in at its fallback with the no-record words: $(grep -A4 'args:' <<<"$out")"
  out=$(render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-sample=$STUB_MERGE_WINDOW_SAMPLE_PATH" "STUB_MERGE_WINDOW_NO_RECORD=" "${values[@]}") ||
    fail "stub-merge-window.yaml did not render with its sample"
  [ "$(grep -A4 -x '          args:' <<<"$out")" = "$(printf '          args:\n            - stub-merge-window\n            - -listen=:8780\n            - "-sample=%s"\n          volumeMounts:' "$STUB_MERGE_WINDOW_SAMPLE_PATH")" ] ||
    fail "stub-merge-window.yaml does not run the stand-in on its sample alone: $(grep -A4 'args:' <<<"$out")"
  ! (render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-sample=/tmp/sample.json" "STUB_MERGE_WINDOW_NO_RECORD=" "${values[@]}") >/dev/null 2>&1 ||
    fail "stub-merge-window.yaml rendered the stand-in with a sample outside its mounted file"
  ! (render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-latency=1s" 'STUB_MERGE_WINDOW_NO_RECORD=a "quoted" why' "${values[@]}") >/dev/null 2>&1 ||
    fail "stub-merge-window.yaml rendered no-record words holding a quote"
  grep -q 'shared_buffers=20480MB' <(render_manifest "$MANIFESTS/postgres.yaml" "${values[@]}") ||
    fail "postgres.yaml does not carry db-custom-16-61440's shared_buffers"
  grep -qx '        cloud.google.com/compute-class: "dispatch-scratch-db"' <(render_manifest "$MANIFESTS/postgres.yaml" "${values[@]}") ||
    fail "postgres.yaml does not select the ComputeClass dispatch-scratch-db"
  ! grep -q 'cloud.google.com/compute-class' <(render_manifest "$MANIFESTS/postgres.yaml" PG_COMPUTE_CLASS= "${values[@]}") ||
    fail "postgres.yaml selects a ComputeClass for a run that names none"
  pg=$(render_manifest "$MANIFESTS/postgres.yaml" "${values[@]}") || fail "postgres.yaml did not render"
  # shellcheck disable=SC2016
  for want in "          image: mirror.gcr.io/library/postgres@$digest" "          image: ghcr.io/cybermonklabs/legion/ci@$digest" \
    '            - dynamic_library_path=/ext/lib:$libdir' '            - extension_control_path=/ext/share:$system' \
    '            - shared_preload_libraries=pg_stat_statements,pg_textsearch'; do
    grep -qxF -- "$want" <<<"$pg" || fail "postgres.yaml does not carry '$want': the server runs PG_IMAGE and loads the extensions PG_EXTENSIONS_IMAGE copies"
  done
  for want in '            - pg_stat_statements.track_utility=off' '            - track_functions=pl'; do
    grep -qxF -- "$want" <<<"$pg" || fail "postgres.yaml does not carry '$want': the run's statements are read under production's track_utility off, and its trigger functions' calls and time need track_functions pl"
  done
  grep -A3 '^          readinessProbe:$' <<<"$pg" | grep -xF '              command: [pg_isready, -U, dispatch, -d, postgres, -h, 127.0.0.1]' >/dev/null ||
    fail "postgres.yaml's readiness probe does not ask for the database postgres: while a clone copies dispatch nobody can connect to dispatch, and a probe of it takes the pod out of its Service"
  [ "$(grep -cxF '              mountPath: /ext' <<<"$pg")" = 2 ] || fail "postgres.yaml does not mount the extensions volume in the init container and the server"
  evictable=$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | grep -v ' "false"$' || true)
  [ "$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | wc -l)" -ge 12 ] ||
    fail "the safe-to-evict census read fewer pods than the manifests make: $(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | tr '\n' ' ')"
  [ -z "$evictable" ] || fail "a pod the manifests make does not carry cluster-autoscaler.kubernetes.io/safe-to-evict: \"false\": $(tr '\n' ' ' <<<"$evictable")"
  out=$(render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 \
    DUMP_BUCKET=example-dump-bucket DUMP_CLAIM= DUMP_PREFIX=dumps/2026-12-19T03:00:00Z DUMP_STAGE_GIB=500 "${values[@]}") || fail "restore.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$out" || fail "restore.yaml keeps a placeholder once rendered"
  for want in 'serviceAccountName: dispatch-copy-restore' 'driver: gcsfuse.csi.storage.gke.io' \
    'bucketName: example-dump-bucket' 'mountOptions: "implicit-dirs,only-dir=dumps/2026-12-19T03:00:00Z"' \
    'gke-gcsfuse/volumes: "true"' "image: mirror.gcr.io/library/postgres@$digest" 'activeDeadlineSeconds: 86400' 'storage: 500Gi'; do
    grep -qF -- "$want" <<<"$out" || fail "restore.yaml does not carry '$want'"
  done
  [ "$(grep -c 'readOnly: true' <<<"$out")" = 2 ] || fail "restore.yaml does not mount the dump read-only, in the pod and the CSI volume"
  out=$(render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 \
    DUMP_BUCKET= DUMP_CLAIM=small-dump DUMP_PREFIX=dumps/2026-12-19T03:00:00Z DUMP_STAGE_GIB=500 "${values[@]}") || fail "restore.yaml did not render from a claim"
  { grep -qF 'persistentVolumeClaim: {claimName: small-dump, readOnly: true}' <<<"$out" && ! grep -qF 'csi:' <<<"$out"; } ||
    fail "restore.yaml from a claim does not mount that claim alone: $(grep -A4 'name: dump' <<<"$out")"
  [ "$(grep -cx '        dispatch-loadtest/role: restore' <<<"$out")" = 1 ] || fail "the restore Job's pod template carries no role label restore"
  ! (render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 \
    DUMP_BUCKET=example-dump-bucket DUMP_CLAIM= DUMP_PREFIX=dumps/a,uid=0 DUMP_STAGE_GIB=500 "${values[@]}") >/dev/null 2>&1 ||
    fail "restore.yaml took a DUMP_PREFIX holding a comma, which would add a mount option"
  attributed=("${values[@]}" "BILLING_LABEL_KEY=$billing_label_key")
  render_all() {
    local m
    for m in "${manifests[@]}"; do
      render_manifest "$MANIFESTS/$m" "$@" || return 1
      printf -- '---\n'
    done
  }
  rendered=$(render_all "${attributed[@]}") || fail "the manifests did not render with a billing key and session"
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with "\"$session_id\"")" ] ||
    fail "the pod templates do not all carry the billing label: $(pod_sessions <<<"$rendered")"
  [ "$(grep -cF -- ": \"$session_id\"" <<<"$rendered")" = 8 ] ||
    fail "the billing label is on an object that is no pod: $(grep -nF -- ": \"$session_id\"" <<<"$rendered")"
  for billing in omitted empty; do
    input=("${values[@]}")
    if [[ $billing == empty ]]; then input+=(BILLING_LABEL_KEY=); fi
    rendered=$(render_all "${input[@]}") || fail "the manifests did not render with an $billing billing key"
    [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with -)" ] &&
      ! grep -qF -- ": \"$session_id\"" <<<"$rendered" ||
      fail "a manifest got a billing label with an $billing key"
  done
  grep -qxF '        "123": "123"' <(render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" BILLING_LABEL_KEY=123 OMP_SESSION=123) ||
    fail "runner.yaml does not write a billing key or value of digits in double quotes"
  (render_manifest "$MANIFESTS/runner.yaml" "${attributed[@]}" "OMP_SESSION=$(printf 'a%.0s' {1..63})") >/dev/null 2>&1 ||
    fail "render refused a session of 63 characters, the most a label value holds"
  for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
    refusal=$( (render_manifest "$MANIFESTS/runner.yaml" "${attributed[@]}" "OMP_SESSION=$bad") 2>&1) &&
      fail "render accepted the session '$bad', which is no label value"
    [[ $refusal == *"OMP_SESSION value '$bad' is not a valid label_value"* ]] ||
      fail "render's refusal of the session '$bad' does not name it: $refusal"
  done
  if (render_manifest "$MANIFESTS/runner.yaml" "${attributed[@]}" RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim) 2>/dev/null; then
    fail "render accepted an image given by tag"
  fi
  if (render_manifest "$MANIFESTS/runner.yaml" NAMESPACE=loadtest) 2>/dev/null; then
    fail "render accepted a manifest with placeholders left"
  fi
  if (render_manifest "$MANIFESTS/dispatch-listener.yaml" "${attributed[@]}" \
    OIDC_ISSUER=https://container.googleapis.com/v1/projects/example-project/locations/us-west1/clusters/example) 2>/dev/null; then
    fail "render accepted a listener issuer outside the namespace"
  fi
  refusal=$( (render_manifest "$MANIFESTS/dispatch-listener.yaml" "${attributed[@]}" OIDC_ISSUER=http://oidc-issuer.kube-system.svc:8080) 2>&1) &&
    fail "render accepted another namespace's issuer, http://oidc-issuer.kube-system.svc:8080"
  [[ $refusal == *"OIDC_ISSUER value 'http://oidc-issuer.kube-system.svc:8080' is not a valid issuer"* ]] ||
    fail "render's refusal of another namespace's issuer does not name it: $refusal"
  if (render_manifest "$MANIFESTS/oidc-issuer.yaml" "${attributed[@]}" "OIDC_KEY_X=x'y") 2>/dev/null; then
    fail "render accepted a key coordinate that is not 43 base64url characters"
  fi
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${attributed[@]}" 'ACCOUNT_JWT=a.b.c|x') 2>&1) &&
    fail "render accepted an account token that is not three base64url segments"
  [[ $refusal == *"ACCOUNT_JWT value '<redacted>' is not a valid jwt"* && $refusal != *'a.b.c|x'* ]] ||
    fail "render's refusal of an account token does not name it redacted: $refusal"
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${values[@]}" 'GITHUB_APP_PEM_B64=cHJpdmF0ZWtleQ|x') 2>&1) &&
    fail "render accepted an App key that is not base64 of 100 characters or more"
  [[ $refusal == *"GITHUB_APP_PEM_B64 value '<redacted>' is not a valid pem_b64"* && $refusal != *'cHJpdmF0ZWtleQ'* ]] ||
    fail "render's refusal of an App key does not name it redacted: $refusal"
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${values[@]}" 'PUSH_VAPID_KEY=c2lnbmluZ2tleQ|x') 2>&1) &&
    fail "render accepted a Web Push key that is not 43 base64url characters"
  [[ $refusal == *"PUSH_VAPID_KEY value '<redacted>' is not a valid vapid_key"* && $refusal != *'c2lnbmluZ2tleQ'* ]] ||
    fail "render's refusal of a Web Push key does not name it redacted: $refusal"
)
pass "every manifest renders with no placeholder left and every image by digest; a tag, a missing value, an issuer outside the namespace or of another namespace, a key or token of another shape and a session that is no label value are refused, the token and the keys redacted; the eight pods carry the configured billing label in double quotes and no other object does, and omitting or emptying the key leaves no billing label"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-badsession
for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
  OMP_SESSION_ID=$bad DISPATCH_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  ((RC != 0)) || fail "up accepted OMP_SESSION_ID '$bad', which is no Kubernetes label value"
  grep -qF "up: OMP_SESSION_ID '$bad' is not a Kubernetes label value (at most 63 characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit)" "$tmp/out" ||
    fail "up's refusal of OMP_SESSION_ID '$bad' does not name the variable and the rule: $(cat "$tmp/out")"
  checker_refused "OMP_SESSION_ID '$bad'"
done
pass "up refuses a session that is no Kubernetes label value, naming its variable, before anything is created or built"

for billing in omitted empty; do
  reset_fake
  if [[ $billing == omitted ]]; then
    unset LOADTEST_BILLING_LABEL_KEY
  else
    export LOADTEST_BILLING_LABEL_KEY=
  fi
  OMP_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --attribute-spend
  [[ $RC == 1 ]] && grep -qF -- '--attribute-spend requires a nonempty LOADTEST_BILLING_LABEL_KEY' "$tmp/out" ||
    fail "up did not refuse required attribution with an $billing key"
  checker_refused "required attribution with an $billing key"
done
unset LOADTEST_BILLING_LABEL_KEY
for bad in 'Bad.example/session' 'accounting..example/session' 'accounting.example/two/slashes' \
  'accounting.example/-starts-with-punctuation' "accounting.example/$(printf 'a%.0s' {1..64})" \
  'dispatch-loadtest/run' 'app.kubernetes.io/part-of' 'helm.sh/chart'; do
  reset_fake
  OMP_SESSION_ID=$session_id LOADTEST_BILLING_LABEL_KEY=$bad run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  [[ $RC == 1 ]] && grep -qF -- "LOADTEST_BILLING_LABEL_KEY '$bad' is not an available Kubernetes label key" "$tmp/out" ||
    fail "up did not refuse invalid or reserved billing key '$bad'"
  checker_refused "billing key '$bad'"
done
reset_fake
LOADTEST_BILLING_LABEL_KEY=$billing_label_key run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
[[ $RC == 1 ]] && grep -qF -- 'LOADTEST_BILLING_LABEL_KEY requires a session' "$tmp/out" ||
  fail "up did not refuse a configured billing key without a session"
checker_refused "a billing key without a session"
pass "up refuses missing billing inputs when attribution is requested and refuses invalid or reserved billing keys"


command -v dash >/dev/null ||
  fail "(g2) needs dash, the runner image's sh, to run the runner's credential scripts as the runner does; install dash (Debian and Ubuntu: apt-get install dash)"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  secrets_root=$tmp/secrets-work/secrets
  creds=$'agent-token\nlistener-token\npostgres://dispatch:pw@postgres/dispatch'
  endpoints seed
  first=$JOB_SECRETS
  endpoints seed
  [[ $first == /work/secrets/seed.* && $JOB_SECRETS == /work/secrets/seed.* && $first != "$JOB_SECRETS" ]] ||
    fail "two starts of the job seed were given the directories $first and $JOB_SECRETS, not one of their own each"
  mkdir -p "$secrets_root/seed.taken"
  printf 'keep\n' >"$secrets_root/seed.taken/dispatch-token"
  rc=0
  # shellcheck disable=SC2016 # expanded by dash
  dash -c 'secrets=$1; '"$RUNNER_CREDENTIALS"'; echo started' sh "$secrets_root/seed.taken" <<<"$creds" >"$tmp/claim.out" 2>&1 || rc=$?
  ((rc == 1)) || fail "a start given a directory that is there ended with $rc, not 1"
  [ "$(cat "$secrets_root/seed.taken/dispatch-token")" = keep ] || fail "a start wrote into a directory another start holds"
  ! grep -q started "$tmp/claim.out" || fail "a start whose claim failed went on to start its job"
  # shellcheck disable=SC2317 # wait_for calls it by name
  credentials_written() {
    [ -f "$1/pg-url" ] && return 0
    kill -0 "$2" 2>/dev/null || wait_impossible="the shell (pid $2) ended before it wrote $1/pg-url"
    return 1
  }
  # shellcheck disable=SC2016 # expanded by dash, and by the job's sh
  for case in foreground:TERM foreground:HUP foreground:INT detached:TERM detached:HUP detached:INT; do
    wrapper=${case%:*} sig=${case#*:}
    dir=$secrets_root/job-$wrapper-$sig
    start_cmd=(dash)
    case $wrapper in
      foreground)
        script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; '"$RUNNER_SECRETS_CLEANUP"'"$@"'
        start_cmd=(env --default-signal=INT dash)
        ;;
      detached) script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; trap - HUP INT TERM; '"$RUNNER_SECRETS_CLEANUP"'"$@" & wait $!' ;;
    esac
    gate=$tmp/gate-$wrapper-$sig
    mkfifo "$gate"
    exec {gate_fd}<>"$gate"
    "${start_cmd[@]}" -c "$script" sh "$dir" \
      sh -c 'read -r _ <"$1"; if [ -d "$2" ]; then echo kept; else echo gone; fi >"$3"' job "$gate" "$dir" "$dir.job" \
      <<<"$creds" &
    pid=$!
    wait_for "the $wrapper shell to write its job's credentials into $dir" credentials_written "$dir" "$pid"
    [ "$(perm_bits "$dir")" = 700 ] && [ "$(stat -c %a "$dir/pg-url")" = 600 ] ||
      fail "the $wrapper shell's directory is mode $(perm_bits "$dir") and its pg-url $(stat -c %a "$dir/pg-url"), not 700 and 600"
    kill -"$sig" "$pid"
    printf 'go\n' >&"$gate_fd"
    exec {gate_fd}>&-
    rc=0
    wait "$pid" || rc=$?
    if [ "$case" = detached:INT ]; then
      ((rc == 0)) || fail "the detached shell given an INT ended with $rc, not its job's 0: the INT ended it"
      [ "$(cat "$dir.job" 2>/dev/null)" = kept ] ||
        fail "the detached shell's job, let go after the INT, found its credentials '$(cat "$dir.job" 2>/dev/null)', not kept: the INT removed them while the job ran"
    else
      ((rc == 143)) || fail "the $wrapper shell ended with $rc on a $sig, not 143"
    fi
    [ ! -e "$dir" ] || fail "the $wrapper shell left its job's credentials in $dir after a $sig"
  done
)
pass "two starts of one runner job name get directories of their own, a start never writes into or removes one it did not claim, and the shell that waits on a job removes its directory on a TERM or a HUP, and a foreground one on an INT, while an INT leaves a detached one running until its job ends"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-orphan FAKE_FAST_SLEEP=60
FAKE_SLEEP_GATE=$fake/root-orphan.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
orphan_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
orphan_hb=$(<"$orphan_dir/heartbeat.pid")
kill -0 "$orphan_hb" 2>/dev/null ||
  fail "the heartbeat up started (pid $orphan_hb) is not running, though the gate holds it in its first period: $(cat "$orphan_dir/logs/heartbeat.log")"
: >"$fake/root-orphan.gate"
for ((i = 0; i < 50; i++)); do
  kill -0 "$orphan_hb" 2>/dev/null || break
  sleep 0.1
done
orphan_alive=no
kill -0 "$orphan_hb" 2>/dev/null && orphan_alive=yes
[ "$orphan_alive" = no ] ||
  fail "the heartbeat daemon (pid $orphan_hb) still runs 5 s after the last command of its run ended: it renews the lock for ever, so the lock never goes stale and the copy is never reclaimed"
orphan_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
wait_for "the heartbeat (pid $orphan_hb) and every process of its session to end after up has returned" \
  session_gone "$orphan_hb"
orphan_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
run_cluster down --namespace "$ns"
[ "$orphan_patches_after" = "$orphan_patches" ] ||
  fail "the lock was patched $((orphan_patches_after - orphan_patches)) more times after the last command of the run ended: an abandoned run keeps its lock fresh"
unset FAKE_FAST_SLEEP
pass "the heartbeat stops once no command of its run is alive, so an abandoned run's lock goes stale"

}

part_daemons() {

(
  set +m
  setsid "$real_sleep" 60 </dev/null >/dev/null 2>&1 &
  other_sampler=$! other_owner=$BASHPID
  trap 'if [ "$BASHPID" = "$other_owner" ]; then kill "$other_sampler" 2>/dev/null || true; wait "$other_sampler" 2>/dev/null || true; fi' EXIT
  for boundary_end in heartbeat term drive; do
    (
      reset_fake
      # shellcheck disable=SC2030 # Each boundary owns a subshell-local fake environment.
      export LOADTEST_CLUSTER_ROOT=$tmp/root-sampler-boundary-$boundary_end FAKE_FAST_SLEEP=60
      boundary_run="lt-20261225t000000-abcd"
      boundary_dir=$LOADTEST_CLUSTER_ROOT/$boundary_run
      export FAKE_SAMPLER_LOOKUP_GATE=$fake/sampler-boundary-$boundary_end FAKE_SLEEP_GATE=$fake/sampler-boundary-$boundary_end.sleep
      mkdir -p "$boundary_dir/tmp" "$boundary_dir/logs"
      printf '{"namespace":"%s"}\n' "$ns" >"$boundary_dir/state.json"
      set +m
      if [ "$boundary_end" = drive ]; then
        # shellcheck disable=SC2016 # The child shell expands its positional parameters.
        setsid bash -c 'source "$1"
          NS=$2
          set_run "$3"
          DRIVE_DIR=$RUN_DIR
          drive_sample_start
          while [ ! -e "$FAKE_SLEEP_GATE" ]; do read -r -t 0.1 || :; done <>"$FAKE_DIR/sample-hold"
          drive_sample_stop' bash "$cluster" "$ns" "$boundary_run" \
          </dev/null >"$boundary_dir/logs/sampler.log" 2>&1 &
      else
        # shellcheck disable=SC2016 # The child shell expands its positional parameters.
        setsid bash -c 'source "$1"; SAMPLE_ROLES=(dispatch postgres); main _sampler --namespace "$2" --run "$3"' \
          bash "$cluster" "$ns" "$boundary_run" </dev/null >"$boundary_dir/logs/sampler.log" 2>&1 &
      fi
      boundary_pid=$!
      # shellcheck disable=SC2329 # wait_for invokes its named predicate.
      boundary_ready() { compgen -G "$FAKE_SAMPLER_LOOKUP_GATE.*.ready" >/dev/null; }
      wait_for "the sampler's pod lookup to be in flight before $boundary_end shutdown" boundary_ready
      if [ "$boundary_end" = term ]; then
        kill -TERM "$boundary_pid"
      else
        : >"$FAKE_SLEEP_GATE"
      fi
      for ((i = 0; i < 100; i++)); do
        session_gone "$boundary_pid" >/dev/null && break
        "$real_sleep" 0.05
      done
      session_gone "$boundary_pid" >/dev/null ||
        fail "$boundary_end shutdown left the sampler's in-flight pod lookup or role loop running: $(session_live "$boundary_pid")"
      [ ! -e "$boundary_dir/sampler.pid" ] ||
        fail "$boundary_end shutdown left the sampler's pidfile after an in-flight pod lookup"
    )
  done
  kill -0 "$other_sampler" 2>/dev/null ||
    fail "stopping a sampler also stopped another session"
)
pass "heartbeat loss, TERM and drive shutdown end their sampler's role loops with pod lookups in flight"

reset_fake
# shellcheck disable=SC2031 # This export replaces the subshell-local fake environment.
export LOADTEST_CLUSTER_ROOT=$tmp/root-sampler-stop FAKE_FAST_SLEEP=60
FAKE_SLEEP_GATE=$fake/root-sampler-stop.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
sampler_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
sampler_pid=$(<"$sampler_dir/sampler.pid")
kill -0 "$sampler_pid" 2>/dev/null ||
  fail "the sampler up started (pid $sampler_pid) is not running, though the gate holds it in its first period: $(cat "$sampler_dir/logs/sampler.log")"
: >"$fake/root-sampler-stop.gate"
sampler_alive=yes
for ((i = 0; i < 200; i++)); do
  kill -0 "$sampler_pid" 2>/dev/null || {
    sampler_alive=no
    break
  }
  sleep 0.1
done
[ "$sampler_alive" = no ] ||
  fail "the sampler daemon (pid $sampler_pid) still runs 20 s after the last command of its run ended and its heartbeat stopped: its eight kubectl execs stay open and it appends an error line of each to cgroup.jsonl every 5 s for ever"
sampler_lines=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
wait_for "the sampler (pid $sampler_pid) and every role loop and kubectl exec of its session to end after the heartbeat stops" \
  session_gone "$sampler_pid"
sampler_lines_after=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
[ ! -f "$sampler_dir/sampler.pid" ] || fail "the sampler that stopped left its pidfile $sampler_dir/sampler.pid"
run_cluster down --namespace "$ns"
[ "$sampler_lines_after" = "$sampler_lines" ] ||
  fail "cgroup.jsonl grew by $((sampler_lines_after - sampler_lines)) lines while the sampler's session was ending: a role loop of it still sampled"
unset FAKE_FAST_SLEEP
pass "the sampler stops once no heartbeat of its run is alive, with the kubectl exec of every role loop, and removes its pidfile"

(
  race_dir=$tmp/stop-race race_run=lt-20261128t000000-race
  mkdir -p "$race_dir"
  (
    set +m
    setsid bash -c 'trap "exit 0" TERM; while :; do "$0" 0.1; done' "$real_sleep" \
      _heartbeat --namespace "$ns" --run "$race_run" </dev/null >/dev/null 2>&1 &
    printf '%s\n' "$!" >"$race_dir/heartbeat.pid"
  )
  race_hb=$(<"$race_dir/heartbeat.pid")
  race_named() { tr '\0' ' ' <"/proc/$1/cmdline" 2>/dev/null | grep -qF -- "_heartbeat --namespace $ns --run $race_run"; }
  wait_for "the stand-in heartbeat (pid $race_hb) to carry the heartbeat's command line" race_named "$race_hb"
  race_rc=0
  bash -c 'source "$1"
    NS=$2 RUN=$3 RUN_DIR=$4
    cat() {
      command cat "$@" || return
      [ "$*" != "-- $RUN_DIR/heartbeat.pid" ] || rm -f -- "$RUN_DIR/heartbeat.pid"
    }
    stop_daemon heartbeat' bash "$cluster" "$ns" "$race_run" "$race_dir" >"$tmp/stop-race.out" 2>&1 || race_rc=$?
  ((race_rc == 0)) || fail "stop_daemon exited $race_rc when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -s "$tmp/stop-race.out" ] || fail "stop_daemon wrote output when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -e "$race_dir/heartbeat.pid" ] || fail "the pidfile $race_dir/heartbeat.pid is back after stop_daemon"
  wait_for "the stand-in heartbeat (pid $race_hb), which stop_daemon's one read of its pidfile named, to end after its TERM" \
    all_gone "$race_hb"
)
pass "stop_daemon stops the daemon that its one read of the pidfile names, writes nothing and exits 0 when the daemon's pidfile goes right after that read"

}
part_waits() {

# shellcheck disable=SC2317 # timer_now runs where cluster.sh's waits call it, by name
keep_timer_readings() {
  timer_readings=$1
  : >"$timer_readings"
  timer_now() {
    if [ -f "$FAKE_DIR/clock" ]; then NOW=$(<"$FAKE_DIR/clock"); else NOW=$EPOCHSECONDS; fi
    printf '%s %s\n' "$*" "$NOW" >>"$timer_readings"
  }
}

timer_lags() {
  awk -v p="$1 " 'index($0, p) == 1 { d = $0; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d); print $NF - d }' \
    "$timer_readings"
}

ends_at_bound() {
  timer_lags "$1" | awk -v b="$2" '
    { lag[NR] = $1 }
    END {
      ok = NR > 0 && lag[NR] >= b
      for (i = 1; i < NR; i++) if (lag[i] >= b) ok = 0
      if (!ok) { for (i = 1; i <= NR; i++) printf "%s ", lag[i]; exit 1 }
    }'
}

armed_after() {
  awk -v at="$1 " -v next_="$2 " -v s="$3" '
    index($0, at) == 1 { t = $NF; armed = ""; seen = 1; next }
    seen && armed == "" && index($0, next_) == 1 { armed = $0 }
    END {
      d = armed; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d)
      if (!seen || armed == "" || d + 0 != t + s) { printf "%s at %s, then %s", at, t, armed; exit 1 }
    }' "$timer_readings"
}

stop_watchdog() {
  rm -f -- "$fake/stop-late"
  stop_guard=""
  [ -n "$proof_deadline_ms" ] || return 0
  (
    left=$(((LEGION_PROOF_DEADLINE_MS - $(proof_now_ms) + 999) / 1000))
    ((left > 0)) || left=0
    "$real_sleep" "$left" &
    nap=$!
    trap 'kill "$nap" 2>/dev/null; exit 0' TERM
    wait "$nap"
    kill -KILL "$1" 2>/dev/null || true
    : >"$fake/stop-late"
  ) &
  stop_guard=$!
}
stop_watchdog_end() {
  [ -n "$stop_guard" ] || return 0
  kill "$stop_guard" 2>/dev/null || true
  wait "$stop_guard" 2>/dev/null || true
}
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-unreach
FAKE_SLEEP_GATE=$fake/root-unreach.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
unreach_run=$(jq -r .data.run "$fake/lock.json")
unreach_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgterm
unreach_read_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgread
unreach_fail=$fake/runner-exec-fail
unreach_out=$tmp/unreachable.out
unreach_print=$tmp/unreachable.print
unreach_rc=$tmp/unreachable.rc
unreach_stop=$tmp/unreachable-stop.out
unreach_step=$tmp/unreachable-step.out
stop_tries() { grep -c -- "exec $runner_pod -c runner -- sh -c pid=" "$fake/kubectl.log" || true; }
kill_tries() { grep -c -- 'kill -KILL' "$fake/kubectl.log" || true; }
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  keep_timer_readings "$tmp/timer-unreach"
  NS=$ns
  set_run "$unreach_run"
  mkdir -p "$RUN_DIR/logs" "$unreach_dir"
  self=$BASHPID
  self_start=$(proc_start "$self")
  printf '%s\n' "$clock_start" >"$fake/clock"
  export FAKE_FAST_SLEEP="2 15"
  RUNNER_STOP_GRACE_SECONDS=3
  (
    # The runner's first process reaps no child, and neither does the sleep each start becomes here,
    # so a shell that ends stays a zombie, as it does in the runner.
    runner_exec() {
      dash -c "${3//\/work/$fake/runner/work}"$'\n'"exec $real_sleep 600" "${@:4}" &
      starter=$!
    }
    # shellcheck disable=SC2317 # wait_for calls it by name
    job_started() { [ -s "$job_file.pid" ] && [[ $(tr '\0' ' ' <"/proc/$starter/cmdline") == "$real_sleep "* ]]; }
    for job in step-lives step-ended step-orphan; do
      job_file=$fake/runner/work/logs/$job
      command=("$real_sleep" 600)
      [ "$job" != step-ended ] || command=(true)
      runner_start "$job" "${command[@]}"
      wait_for "the start of the runner job $job" job_started
      [ "$job" != step-ended ] || wait_for "$job's exit status" test -s "$job_file.rc"
      [ "$job" != step-orphan ] || kill -KILL "$(cut -d' ' -f4 "/proc/$(<"$job_file.pid")/stat")"
      rm -f -- "$fake/runner-stops" "$fake/rc-polls"
      rc=0
      FAKE_RC_UNTIL_STOP=1 runner_wait "$job" 30 "$RUN_DIR/logs" >"$unreach_print" 2>"$unreach_out" || rc=$?
      if [ "$job" = step-orphan ]; then
        { ((rc != 0)) && [ ! -s "$unreach_print" ] && grep -qF "job $job: the shell that records its exit status in the runner pod $RUNNER_POD is gone" "$unreach_out" &&
          [ "$(grep -c "^wait $job poll" "$tmp/timer-unreach")" = 0 ]; } ||
          fail "a wait on a job whose shell was killed before it recorded a status did not end at its first poll with an error naming the job (exit $rc, printed '$(cat "$unreach_print")'): $(cat "$unreach_out")"
      else
        { ((rc == 0)) && [ "$(cat "$unreach_print")" = timeout ]; } ||
          fail "a wait took $job, whose shell runs or recorded a status, for one that can record none (exit $rc): $(cat "$unreach_out")"
      fi
    done
  )
  (
    stop_root=$tmp/copy-stop
    mkdir -p "$stop_root/work"
    cat >"$stop_root/work/loadgen" <<'LOADGEN'
#!/bin/sh
deaf=${0%/*}/deaf
trap '[ -e "$deaf" ] && : >"$deaf.told" || { "$REAL_SLEEP" 0.5; : >"$0.ended"; exit 9; }' TERM
printf '%s\n' "$$" >"$0.pid"
while :; do "$REAL_SLEEP" 0.05; done
LOADGEN
    chmod +x "$stop_root/work/loadgen"
    export REAL_SLEEP=$real_sleep DSN_USER=u DSN_PASSWORD=p DSN_HOST=h DSN_PORT=1 DSN_SSLMODE=disable
    # shellcheck disable=SC2034,SC2016 # copy_script reads it, and $f is the runner's sh variable
    COPY_TARGET='-dsn-file "$f"'
    RUNNER_STOP_GRACE_SECONDS=45
    # shellcheck disable=SC2317 # cluster.sh's functions call these by name
    {
      in_runner() {
        local word words=()
        while [ "$1" != -- ]; do shift; done
        shift
        for word; do
          [ "$word" != sh ] || word=dash
          words+=("${word//\/work/$stop_root/work}")
        done
        "${words[@]}"
      }
      runner_exec() { in_runner -- "$@"; }
      kube() { in_runner "$@"; }
      kube_for() { in_runner "$@"; }
      kube_read() { in_runner "$@"; }
      copy_is_ours() { :; }
      runner_ended() { return 1; }
      sleep() { "$real_sleep" 0.1; }
      timer_now() {
        NOW=0
        [ ! -s "$stop_root/work/loadgen.pid" ] || NOW=100
        case $1 in
          *' sent') signals=$((signals + 1)) ;;
          *) ((signals != 1)) || [ ! -e "$stop_root/work/deaf.told" ] || NOW=200 ;;
        esac
      }
    }
    for how in TERM KILL; do
      rm -f -- "$stop_root/work/loadgen.pid" "$stop_root/work/loadgen.ended"
      [ "$how" = TERM ] || : >"$stop_root/work/deaf"
      rc=0 signals=0
      (copy_detached copy-multiply 50 "the multiply (loadgen copy)" "$(copy_script copy-multiply dispatch "" "")") >"$unreach_out" 2>&1 || rc=$?
      loadgen=$(<"$stop_root/work/loadgen.pid")
      left="" stat=""
      [ ! -e "/proc/$loadgen/stat" ] || read -r stat <"/proc/$loadgen/stat"
      case ${stat##*) } in "" | Z*) ;; *) left=" loadgen" ;; esac
      kill -KILL "$loadgen" 2>/dev/null || true
      status=$(<"$stop_root/work/logs/copy-multiply.rc")
      if [ "$how" = TERM ]; then
        want=9
        [ -e "$stop_root/work/loadgen.ended" ] || left+=" an-unfinished-stop"
        [ -z "$(compgen -G "$stop_root/work/dsn.*")" ] || left+=" the-password's-file"
      else
        want=137
      fi
      { ((rc != 0)) && [ "$status" = "$want" ] && [ -z "$left" ]; } ||
        fail "a copy job past its limit, ended by SIG$how, exited $rc, recorded status $status, not $want, and left:${left:- nothing}: $(cat "$unreach_out")"
    done
  )
  pass "a copy job past its limit ends with its loadgen, whose status is recorded, and leaves no file with the password"
  rm -f -- "$fake/rc-polls"
  export FAKE_RUNNER_EXEC_FAIL=$unreach_fail
  rm -f -- "$fake/runner-stops" "$fake/runner-kills"
  : >"$unreach_fail"
  rc=0
  (FAKE_RUNNER_ENDED="Failed OOMKilled" runner_wait step-dead 7200 "$RUN_DIR/logs" >"$unreach_print" 2>"$unreach_out") || rc=$?
  { ((rc != 0)) && [ ! -s "$unreach_print" ] && grep -qF 'has ended (Failed OOMKilled)' "$unreach_out" && [ "$(grep -c '^wait step-dead poll' "$tmp/timer-unreach")" = 0 ]; } ||
    fail "a wait of 2 hours on a runner pod killed for its memory did not end at its first poll, naming why (exit $rc): $(cat "$unreach_out")"
  (
    rc=0
    runner_wait step-unreach 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait past its deadline had not ended at the CI step's deadline while every exec of the runner pod failed: it polls for an exit status nothing can record, and its step never returns"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no TERM reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  armed=$(armed_after "wait step-unreach start" "wait step-unreach poll" 0) ||
    fail "that wait did not take its deadline, 0 s, as when its TERM fell due, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-unreach unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its TERM at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the TERM fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "that wait recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls"
  export FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL_AT_STOP=1
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-termed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose TERM was the last exec the runner pod answered had not ended at the CI step's deadline: it polls for an exit status the SIGKILL it cannot send would have made"
  grep -qx 'step-termed' "$fake/runner-stops" ||
    fail "that wait sent no TERM at its deadline, so this case never reached the pod going away: $(cat "$unreach_out")"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no SIGKILL reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  armed=$(armed_after "wait step-termed sent" "wait step-termed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not take the SIGKILL as due $RUNNER_STOP_GRACE_SECONDS s after its TERM left, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-termed unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its SIGKILL at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the SIGKILL fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one attempt its second grace leaves room for: $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_STOP FAKE_RUNNER_EXEC_FAIL_AT_STOP
  RUNNER_STOP_GRACE_SECONDS=45
  export FAKE_RC_UNTIL_KILL=1 FAKE_RUNNER_EXEC_FAIL_AT_KILL=1
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-kill-polls"
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-killed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose SIGKILL was the last exec the runner pod answered had not ended at the CI step's deadline: it polls on for an exit status no read of that pod can bring back"
  grep -qx 'step-killed' "$fake/runner-kills" ||
    fail "that wait sent no SIGKILL, so this case never reached the pod going away with it: $(cat "$unreach_out")"
  armed=$(armed_after "wait step-killed sent" "wait step-killed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give the killed job $RUNNER_STOP_GRACE_SECONDS s after its SIGKILL to record an exit status, by its own clock: $armed"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although it read no exit status after the SIGKILL it sent: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  lags=$(ends_at_bound "wait step-killed poll signal=none" 0) ||
    fail "that wait did not end at its first reading at or past a grace after its SIGKILL (seconds past it at each poll, by its own clock: $lags): it ended inside the grace, bounding nothing, or polled on past it: $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one a job that ignored the TERM gets: $(cat "$unreach_out")"
  grep -qF 'no exit status was read from the runner pod' "$unreach_out" ||
    fail "that wait's note does not say that no exit status was read from the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_KILL FAKE_RUNNER_EXEC_FAIL_AT_KILL
  rm -f -- "$unreach_fail" "$fake/clock"
  export FAKE_PG_DF_SEQ=$fake/df-seq FAKE_RC_UNTIL_STOP=1
  df_seq "$pg_size $pg_used_high $pg_free_high"
  rm -f -- "$fake/runner-stops" "$unreach_dir/step-failed.json"
  : >"$unreach_fail"
  stops=$(stop_tries)
  : >"$fake/sleep.log"
  export FAKE_FAST_SLEEP="2 30" FAKE_SLEEP_HOLD=30
  pg_disk_watch pgterm "$unreach_dir" step-pgterm "$unreach_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgterm
  watcher=$PG_DISK_WATCHER
  until [ -f "$unreach_dir/step-failed.json" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$unreach_dir/step-failed.json" ] ||
    fail "the watcher ended before it recorded the step failed, so no TERM of this case lands after an act that failed: $(cat "$unreach_out")"
  PG_DISK_STOP_SECONDS=5
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent between the watcher's failed act and its next nap: $(cat "$unreach_stop")"
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM between its failed act and its next nap was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$unreach_dir/step-failed.json" >/dev/null 2>&1 ||
    fail "the watcher recorded $(jq -r '[.reasons[] | select(.kind == "pg_disk")] | length' "$unreach_dir/step-failed.json" 2>/dev/null) pg_disk failure(s), not the one it records however many polls the stop takes: $(cat "$unreach_dir/step-failed.json" 2>/dev/null)"
  [ "$(($(stop_tries) - stops))" = 1 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kills of its job, not the one act it made before the TERM: it acted again after it"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  unset FAKE_SLEEP_HOLD
  export FAKE_PG_DF_DELAY=60 FAKE_FAST_SLEEP="2 30"
  rm -f -- "$unreach_fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/runner-stops" "$fake/runner-kills"
  df_seq "$pg_size $pg_used_high $pg_free_high"
  mkdir -p "$unreach_read_dir"
  TYPING=1
  stops=$(stop_tries)
  pg_disk_watch pgread "$unreach_read_dir" step-pgread "$unreach_read_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgread
  watcher=$PG_DISK_WATCHER
  until [ -f "$fake/pg-df-started" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$fake/pg-df-started" ] ||
    fail "the watcher ended before its read of the volume began, so no TERM of this case lands inside one: $(cat "$unreach_out")"
  kill -TERM "$watcher"
  : >"$fake/pg-df-go"
  PG_DISK_STOP_SECONDS=30
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent while the watcher was inside its read of the volume: $(cat "$unreach_stop")"
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM that landed inside its read of the volume was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  [ ! -f "$unreach_read_dir/step-failed.json" ] ||
    fail "the watcher recorded the step failed although its TERM landed inside the volume read it would have acted on: $(cat "$unreach_read_dir/step-failed.json")"
  [ "$(($(stop_tries) - stops))" = 0 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kill(s) of a job although its TERM landed inside its volume read: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher stopped the step's loadgen run or its browser typing after a TERM that landed inside its volume read: $(cat "$fake/runner-stops")"
  [ ! -f "$unreach_read_dir/browsertype.txt" ] ||
    fail "the watcher stopped the step's browser typing after a TERM that landed inside its volume read"
  unset FAKE_PG_DF_DELAY
)
rm -f -- "$unreach_fail"
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -TERM -- "-$unreach_hb" 2>/dev/null || true
until ! kill -0 "$unreach_hb" 2>/dev/null; do sleep 0.05; done
cat >"$tmp/step-bounded.sh" <<EOF
source "$cluster"
RUNNER_RUN_SLACK_SECONDS=9
RUNNER_STOP_GRACE_SECONDS=3
timer_now() { NOW=\$(<"\$FAKE_DIR/clock"); printf '%s %s\n' "\$*" "\$NOW" >>"$tmp/timer-step"; }
main "\$@"
EOF
rm -f -- "$tmp/timer-step"
rm -f -- "$fake/runner-starts" "$fake/runner-stops" "$fake/rc-polls"
printf '%s\n' "$clock_start" >"$fake/clock"
FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL=$unreach_fail FAKE_RUNNER_EXEC_FAIL_AT_START=1 FAKE_FAST_SLEEP="1 15 60" \
  FAKE_SLEEP_GATE=$fake/root-unreach-step.gate \
  bash "$tmp/step-bounded.sh" step --namespace "$ns" unreach 1 --duration 1s >"$unreach_step" 2>&1 &
unreach_pid=$!
until grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null || ! kill -0 "$unreach_pid" 2>/dev/null; do sleep 0.05; done
grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null ||
  fail "the step command ended before it started its loadgen run, so no runner pod of it went away: $(cat "$unreach_step")"
stop_watchdog "$unreach_pid"
unreach_step_rc=0
wait "$unreach_pid" 2>/dev/null || unreach_step_rc=$?
stop_watchdog_end
rm -f -- "$fake/clock"
[ ! -f "$fake/stop-late" ] ||
  fail "the step command had not ended at the CI step's deadline, with a runner pod that answers no exec: it waits for an exit status nothing can record, and its heartbeat renews the lock while no load runs: $(cat "$unreach_step")"
((unreach_step_rc != 0)) ||
  fail "the step command exited 0 although its runner job was never stopped and gave no exit status: $(cat "$unreach_step")"
timer_readings=$tmp/timer-step
lags=$(ends_at_bound "wait step-unreach unsent" 3) ||
  fail "the step's wait did not give up on its TERM at its first reading 3 s or more past when it fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_step")"
grep -q '^stop unreach term ' "$timer_readings" ||
  fail "the step's EXIT trap read no clock of pg_disk_watch_stop, so it stopped no disk watcher: $(cat "$unreach_step")"
lags=$(timer_lags "stop unreach poll" | tr '\n' ' ')
! timer_lags "stop unreach poll" | awk '$1 >= 0 { found = 1 } END { exit !found }' ||
  fail "the stop of the step's disk watcher reached its deadline (seconds past it at each reading of its own clock: $lags), so the watcher did not leave on its TERM: $(cat "$unreach_step")"
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -0 "$unreach_hb" 2>/dev/null ||
  fail "the heartbeat the step started (pid $unreach_hb) is not running, though the gate holds it in its first period: $(cat "$LOADTEST_CLUSTER_ROOT/$unreach_run/logs/heartbeat.log")"
unreach_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
: >"$fake/root-unreach-step.gate"
wait_for "the heartbeat the step started (pid $unreach_hb) and every process of its session to end, the step command having ended" \
  session_gone "$unreach_hb"
unreach_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
[ "$unreach_patches_after" = "$unreach_patches" ] ||
  fail "the lock was patched $((unreach_patches_after - unreach_patches)) more times after the step command ended: the copy's lock never ages, so no other worker may take it"
rm -f -- "$unreach_fail"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "a runner pod that ended by itself ends a wait at its first poll, naming why, as does a job whose shell ended with no status recorded, naming the job, and a runner pod that stops answering exec bounds the wait past its deadline, after its TERM, after the SIGKILL it could not send and after the SIGKILL the pod took before it went, each end naming the runner pod and giving no exit status, so the step command ends and its heartbeat stops renewing the lock, while a TERM between the disk watcher's failed act and its next nap leaves it without a second act, and one inside its read of the volume leaves it without acting at all"

ln -s -- ../jq-stand-in "$bin/jq"
hash -r
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-slowstart
readonly start_naps=100 start_spare=20
FAKE_FAST_SLEEP=0.1 FAKE_DAEMON_START_NAPS=$start_naps FAKE_SLEEP_GATE=$fake/root-slowstart.gate \
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) ||
  fail "up gave up on a daemon whose start was held for $start_naps of start_daemon's naps, though it was still starting: $(cat "$tmp/out")"
slow_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
for daemon in heartbeat sampler; do
  grep -qxF -- "$daemon $slow_dir" "$fake/daemon-start-holds" 2>/dev/null ||
    fail "the fake jq held no start of the $daemon daemon of $slow_dir, so this case proved nothing of up's wait for it: $(cat "$fake/daemon-start-holds" 2>/dev/null)"
  released=$(awk -v d="$daemon" -v r="$slow_dir" '$1 == d && $2 == r { print $3 }' "$fake/daemon-start-releases" 2>/dev/null)
  [[ $released =~ ^[0-9]+$ ]] && ((released >= start_naps)) ||
    fail "the fake jq let the $daemon daemon's start go after '${released:-nothing}', not after $start_naps of start_daemon's naps: the hold did not hold"
  kill -0 "$(cat -- "$slow_dir/$daemon.pid" 2>/dev/null)" 2>/dev/null ||
    fail "the $daemon daemon up waited for is not running: $(cat "$slow_dir/logs/$daemon.log" 2>/dev/null)"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"

naps_by() { awk -v p="$1" '$1 == p { n++ } END { print n + 0 }' "$fake/naps.log" 2>/dev/null || echo 0; }
proc_live() {
  local stat
  read -r stat 2>/dev/null <"/proc/$1/stat" || return 1
  stat=${stat##*) }
  [ "${stat%% *}" != Z ]
}
live_child() {
  local kid
  for kid in $(cat /proc/"$1"/task/*/children 2>/dev/null); do
    proc_live "$kid" && tr '\0' ' ' 2>/dev/null <"/proc/$kid/cmdline" | grep -qF -- "$2" && return 0
  done
  return 1
}
pidfile_live() {
  local pid
  pid=$(cat -- "$1" 2>/dev/null) && [[ $pid =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null
}
judged_start() {
  local pid=$1 from="" rc=0
  shift
  while proc_live "$pid"; do
    if [ -z "$from" ] && "$@"; then from=$(naps_by "$pid"); fi
    if [ -n "$from" ] && (($(naps_by "$pid") - from > start_spare)); then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      return 124
    fi
    sleep 0.05
  done
  wait "$pid" || rc=$?
  return "$rc"
}
readonly dead_run=lt-20261122t000000-dead
mkdir -p "$LOADTEST_CLUSTER_ROOT/$dead_run/logs"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$dead_run"
  FAKE_FAST_SLEEP=0.1 start_daemon heartbeat
) 2>"$tmp/dead-start.err" &
dead_start=$!
dead_daemon_ended() {
  grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" 2>/dev/null &&
    ! live_child "$dead_start" "_heartbeat --namespace $ns --run $dead_run"
}
dead_rc=0
judged_start "$dead_start" dead_daemon_ended || dead_rc=$?
((dead_rc != 124)) ||
  fail "start_daemon napped $start_spare more times after its daemon had ended without writing its pidfile: its wait does not end on the daemon's end: $(cat "$tmp/dead-start.err")"
((dead_rc != 0)) || fail "start_daemon returned 0 for a daemon that ended without writing its pidfile"
grep -qF "the heartbeat daemon ended before this command saw its pidfile name it running" "$tmp/dead-start.err" ||
  fail "start_daemon's refusal of a daemon that ended does not name its end: $(cat "$tmp/dead-start.err")"
! grep -q 'No such file' "$tmp/dead-start.err" ||
  fail "start_daemon's check of a daemon that had gone printed the shell's error for its /proc entry: $(cat "$tmp/dead-start.err")"
grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" ||
  fail "the daemon did not end where this case ends it, at use_run's refusal of a run with no state.json: $(cat "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log")"
readonly monitor_run=lt-20261122t000000-0b0e
monitor_dir=$LOADTEST_CLUSTER_ROOT/$monitor_run
mkdir -p "$monitor_dir/logs"
jq -n --arg ns "$ns" '{namespace: $ns}' >"$monitor_dir/state.json"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091 # followed under shellcheck -x
  source "$cluster"
  NS=$ns
  set_run "$monitor_run"
  set -m
  FAKE_FAST_SLEEP=0.1 FAKE_SLEEP_GATE=$fake/root-slowstart.gate start_daemon heartbeat
) 2>"$tmp/monitor-start.err" &
monitor_start=$!
monitor_rc=0
judged_start "$monitor_start" pidfile_live "$monitor_dir/heartbeat.pid" || monitor_rc=$?
((monitor_rc != 124)) ||
  fail "start_daemon with job control on napped $start_spare more times after its daemon had written its pidfile and was running: $(cat "$tmp/monitor-start.err")"
((monitor_rc == 0)) ||
  fail "start_daemon with job control on refused a daemon it had started: $(cat "$tmp/monitor-start.err")"
monitor_hb=$(cat -- "$monitor_dir/heartbeat.pid" 2>/dev/null) && kill -0 "$monitor_hb" 2>/dev/null ||
  fail "the heartbeat start_daemon started with job control on is not running: $(cat "$monitor_dir/logs/heartbeat.log" 2>/dev/null)"
kill -TERM -- "-$monitor_hb" 2>/dev/null || true
pass "up waits for each daemon until it writes its pidfile, however many naps its start is held for, start_daemon ends non-zero, naming the daemon's end, once a daemon has ended without writing it, and a shell with job control on starts a daemon that lives"
rm -- "$bin/jq"
hash -r

}

part_rollout() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_old=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee members_mix=$tmp/mix-members.json
local access="            - {name: DISPATCH_ACCESS_ACCOUNTS, value: \"system:serviceaccount:$ns:loadgen-replay\"}" version_pass='            - {name: DISPATCH_VERSION_PASS, value: "off"}'

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-rollout
jq '.routes = [{method: "GET", route: "/api/v1/projects/{key}/membership"}]' "$replay_mix_file" >"$members_mix"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --mix "$members_mix"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
grep -qxF -- "$access" <<<"$(doc_of Deployment dispatch)" ||
  fail "up --mix, whose mix holds the membership route, did not name the replay's service account in DISPATCH_ACCESS_ACCOUNTS: $(grep -F ACCESS_ACCOUNTS "$fake/applied.yaml")"
awk '/^    type: RollingUpdate$/ { ru = 1 } /^      maxSurge: 1$/ { ms = 1 } /^      maxUnavailable: 0$/ { mu = 1 }
  END { exit !(ru && ms && mu) }' <<<"$(doc_of Deployment dispatch)" ||
  fail "up's dispatch Deployment is not RollingUpdate maxSurge 1 maxUnavailable 0"

base=$(wc -l <"$fake/kubectl.log")
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout exited $RC: $(cat "$tmp/out")"
new_image=$(jq -r .images.dispatch "$run_dir/state.json")
[ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_roll" ] ||
  fail "rollout did not record the new dispatch commit: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $new_image" <<<"$dep" && grep -qx '  replicas: 1' <<<"$dep"; } ||
  fail "rollout did not apply dispatch at its one replica with the image $new_image: $dep"
grep -qxF -- "$access" <<<"$dep" || fail "rollout dropped DISPATCH_ACCESS_ACCOUNTS: $dep"
grep -qxF -- "$version_pass" <<<"$dep" || fail "the Deployment of a build whose settings list DISPATCH_VERSION_PASS does not set it off: $dep"
set_at=$(awk -v b="$base" 'NR > b && / apply --server-side / { n = NR } END { print n }' "$fake/kubectl.log")
status_at=$(awk -v s="${set_at:-0}" 'NR > s && /rollout status deployment\/dispatch / { print NR; exit }' "$fake/kubectl.log")
[ -n "$set_at" ] && [ -n "$status_at" ] ||
  fail "rollout did not wait for the Deployment to finish rolling after it applied the image"
! grep -q -- 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" ||
  fail "rollout scaled Dispatch to 0, which drops its replica and the clone's connections"
dep=$(doc_of Deployment dispatch-listener)
{ grep -qxF "          image: $new_image" <<<"$dep" && grep -qx '  replicas: 1' <<<"$dep"; } ||
  fail "rollout did not apply dispatch-listener at its one replica with Dispatch's new image $new_image: $dep"
dl_status_at=$(awk -v b="$base" 'NR > b && /rollout status deployment\/dispatch-listener / { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$dl_status_at" ] && ((dl_status_at < set_at)); } ||
  fail "rollout did not wait for dispatch-listener before it rolled Dispatch (dispatch-listener's rollout ${dl_status_at:-none}, Dispatch's apply $set_at)"
grep -qxF "          image: $(jq -r .images.listener "$run_dir/state.json")" <<<"$(doc_of Deployment listener)" ||
  fail "rollout changed the listener's image: $(doc_of Deployment listener | grep 'image:')"
[ -z "$(find "$run_dir/logs" -name 'rollout-*' 2>/dev/null)" ] || fail "rollout wrote a reset log"
! grep -qiE 'create database|drop database' "$fake/kubectl.log" || fail "rollout reset the copy's database"
grep -qF "Dispatch rolled to $new_image (commit $commit_roll)" "$tmp/out" ||
  fail "rollout did not report the roll: $(cat "$tmp/out")"
pass "rollout keeps the replicas and the database: it applies Dispatch's render with the new image at its replicas and waits for the RollingUpdate, with no scale to zero and no reset"

FAKE_MIGRATE=carries FAKE_SETTINGS_OMIT="DISPATCH_ACCESS_ACCOUNTS DISPATCH_VERSION_PASS" run_cluster rollout --namespace "$ns" --to-commit "$commit_old"
((RC == 0)) || fail "rollout to a build with neither DISPATCH_ACCESS_ACCOUNTS nor DISPATCH_VERSION_PASS exited $RC: $(cat "$tmp/out")"
new_image=$(jq -r .images.dispatch "$run_dir/state.json")
for dep in "$(doc_of Job migrate-dispatch "$fake/jobs.yaml" "$new_image")" "$(doc_of Deployment dispatch "" "$new_image")"; do
  { [ -n "$dep" ] && ! grep -qE 'DISPATCH_(ACCESS_ACCOUNTS|VERSION_PASS)' <<<"$dep"; } ||
    fail "the migrate Job or the Deployment of $new_image, whose settings list no DISPATCH_ACCESS_ACCOUNTS and no DISPATCH_VERSION_PASS, sets one or was not applied: $dep"
done
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=replay-mix NS=$ns
  set_run "$run"
  # shellcheck disable=SC2329 # access_accounts_give calls it by name
  dispatch_roll() { echo "$1" >>"$tmp/access-rolls"; }
  state_set 'del(.access_accounts) | .stub_embed_job = "stub-embed-seed" | .settings_table = ["DISPATCH_ACCESS_ACCOUNTS"]'
  access_accounts_give seeded "$replay_mix_file"
  [ ! -e "$tmp/access-rolls" ] || fail "a mix with no membership route rolled Dispatch"
  access_accounts_give seeded "$members_mix"
  access_accounts_give seeded "$members_mix"
  [ "$(cat "$tmp/access-rolls" 2>/dev/null)" = 0 ] ||
    fail "a mix that holds the membership route did not roll Dispatch once beside a stub embedder that already runs: $(cat "$tmp/access-rolls" 2>/dev/null)"
)
pass "where a mix holds the membership route, up --mix and rollout render DISPATCH_ACCESS_ACCOUNTS with the replay's service account, a build that lists no such setting gets it in neither its migrate Job nor its Deployment, and a replay-mix that finds the stub embedder running rolls Dispatch to it once; a build gets DISPATCH_VERSION_PASS=off where its settings list it, and no such line where they do not"
}

part_runner_job() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-job
LOADTEST_JOB_DEADLINE_SECONDS=172800 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run

grep -qx 'apiVersion: batch/v1' "$fake/created.yaml" || fail "the runner manifest is not batch/v1: $(cat "$fake/created.yaml")"
grep -qx 'kind: Job' "$fake/created.yaml" || fail "the runner manifest is not a Job"
grep -qE '^  name: runner$' "$fake/created.yaml" || fail "the runner Job is not named runner"
grep -qE '^  backoffLimit: 0$' "$fake/created.yaml" || fail "the runner Job has no backoffLimit 0"
grep -qE '^ +restartPolicy: Never$' "$fake/created.yaml" || fail "the runner Job's pod has no restartPolicy Never"
grep -qE '^ +activeDeadlineSeconds: 172800$' "$fake/created.yaml" || fail "up in a run-job Job of 172800 s did not give the runner Job that activeDeadlineSeconds: $(grep -E 'activeDeadlineSeconds' "$fake/created.yaml")"
[ "$(jq -r .runner_deadline_seconds "$run_dir/state.json")" = 172800 ] || fail "state.json does not keep the runner's deadline of the run-job Job (172800)"
! grep -qE '^ +ttlSecondsAfterFinished:' "$fake/created.yaml" || fail "the runner Job sets ttlSecondsAfterFinished, so its pod would go before down deletes it"
! grep -qE '^ +serviceAccountName:' "$fake/created.yaml" || fail "the runner Job names a serviceAccountName"
grep -qE '^ +automountServiceAccountToken: false$' "$fake/created.yaml" || fail "the runner Job's pod does not keep automountServiceAccountToken false"

grep -qF -- "wait --for=jsonpath={.status.ready}=1 job/runner" "$fake/kubectl.log" ||
  fail "up did not wait for a ready pod of the runner Job"
grep -qF -- "get pod -l job-name=runner --field-selector status.phase=Running -o jsonpath=" "$fake/kubectl.log" ||
  fail "up did not read the name of the runner Job's running pod"
[ "$(jq -r '.runner_pod // ""' "$run_dir/state.json")" = "$runner_pod" ] ||
  fail "up did not record the runner Job's pod in state.json: $(jq -c .runner_pod "$run_dir/state.json")"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
run_cluster step --namespace "$ns" smoke 1 --duration 1m
((RC == 0)) || fail "step exited $RC: $(cat "$tmp/out")"
grep -q -- "exec $runner_pod -c runner" "$fake/kubectl.log" ||
  fail "no exec of the part named the resolved runner pod $runner_pod"
grep -q -- "cp $run_dir/loadgen $runner_pod:/work/loadgen" "$fake/kubectl.log" ||
  fail "no cp of the part named the resolved runner pod $runner_pod"
! grep -qE -- "exec (-i )?runner -c runner" "$fake/kubectl.log" ||
  fail "a call named the runner pod by the old literal: $(grep -nE -- 'exec (-i )?runner -c runner' "$fake/kubectl.log" | head -n1)"
! grep -qE -- 'cp [^ ]+ runner:/work' "$fake/kubectl.log" ||
  fail "a cp named the runner pod by the old literal: $(grep -nE -- 'cp [^ ]+ runner:/work' "$fake/kubectl.log" | head -n1)"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
grep -qE -- "delete jobs -l dispatch-loadtest/run=$run .*--cascade=foreground" "$fake/kubectl.log" ||
  fail "down did not delete the runner Job with --cascade=foreground: $(grep -- 'delete jobs' "$fake/kubectl.log" || echo none)"
[ ! -f "$fake/lock.json" ] || fail "down left the lock"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-two
printf '%s\n%s\n' "$runner_pod" runner-abc12 >"$fake/runner-pods"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up accepted a runner Job with two pods"
{ grep -qF "$runner_pod" "$tmp/out" && grep -qF runner-abc12 "$tmp/out"; } ||
  fail "up's refusal of a two-pod runner Job does not name both pods: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
pass "the runner is a Job of one pod: up applies a batch/v1 Job with backoffLimit 0, restartPolicy Never, activeDeadlineSeconds 43200 and no ttlSecondsAfterFinished, resolves and records its one generated pod, every exec and cp names that pod, down deletes the Job with --cascade=foreground, and a Job of two pods makes up refuse naming both"
}

part_runner_memory() {

local run_dir runner bad old size sizes_re='^(DISPATCH_)?LISTENER_(CPU|MEMORY)='
listener_is() {
  local doc
  doc=$(doc_of Deployment "$1")
  { [ "$(grep -cE '^ +cpu: ' <<<"$doc")" = 2 ] && [ "$(grep -cxF "              cpu: \"$2\"" <<<"$doc")" = 2 ] &&
    [ "$(grep -cE '^ +memory: ' <<<"$doc")" = 2 ] && [ "$(grep -cxF "              memory: $3" <<<"$doc")" = 2 ]; } ||
    fail "up does not request and limit $2 CPU and $3 for $1: $(grep -E '^ +(cpu|memory): ' <<<"$doc" | tr -s ' ' | tr '\n' ' ')"
}
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-memory
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
runner=$(doc_of Job runner "$fake/created.yaml")
{ [ "$(grep -cE '^ +memory: ' <<<"$runner")" = 2 ] && [ "$(grep -cxF '              memory: 16Gi' <<<"$runner")" = 2 ]; } ||
  fail "up with no --runner-memory does not request and limit 16Gi for the runner: $runner"
[ "$(jq -r .runner_memory "$run_dir/state.json")" = 16Gi ] ||
  fail "state.json does not keep the runner's default memory, 16Gi: $(jq -c .runner_memory "$run_dir/state.json")"
[ "$(grep -cxF '              cpu: "8"' <<<"$runner")" = 2 ] ||
  fail "up with no --runner-cpu does not request and limit 8 CPUs for the runner: $runner"
[ "$(jq -r .runner_cpu "$run_dir/state.json")" = 8 ] ||
  fail "state.json does not keep the runner's default CPUs, 8: $(jq -c .runner_cpu "$run_dir/state.json")"
listener_is listener 2 3Gi
listener_is dispatch-listener 500m 1Gi
grep -qF $'listener\trequests and limits: cpu 2, memory 3Gi; dispatch-listener: cpu 500m, memory 1Gi' "$tmp/out" ||
  fail "up does not print the listeners' sizes with the others: $(grep -F 'requests' "$tmp/out")"
old=$tmp/runner-memory-old-state.json
jq 'del(.runner_memory, .runner_cpu, .listener_cpu, .listener_memory, .dispatch_listener_cpu, .dispatch_listener_memory)' "$run_dir/state.json" >"$old"
# shellcheck disable=SC2030,SC2031 # STATE is cluster.sh's, set in this subshell alone
[ "$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  STATE=$old
  manifest_values | grep -E "$sizes_re" | sort | paste -sd' '
)" = "DISPATCH_LISTENER_CPU=500m DISPATCH_LISTENER_MEMORY=1Gi LISTENER_CPU=2 LISTENER_MEMORY=3Gi" ] ||
  fail "a state.json that records no size of the listeners does not render them at production's"
# shellcheck disable=SC2030,SC2031 # STATE is cluster.sh's, set in this subshell alone
[ "$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  STATE=$old
  manifest_values | grep -E '^RUNNER_(CPU|MEMORY)=' | sort | paste -sd' '
)" = "RUNNER_CPU=8 RUNNER_MEMORY=16Gi" ] || fail "a state.json that records no runner_cpu and no runner_memory does not render the runner at 8 CPUs and 16Gi"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-memory-given
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --runner-memory 40Gi --runner-cpu 16 \
  --listener-cpu 4 --listener-memory 6Gi --dispatch-listener-cpu 1500m --dispatch-listener-memory 2Gi
((RC == 0)) || fail "up --runner-memory 40Gi --runner-cpu 16 exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
runner=$(doc_of Job runner "$fake/created.yaml")
{ [ "$(grep -cE '^ +memory: ' <<<"$runner")" = 2 ] && [ "$(grep -cxF '              memory: 40Gi' <<<"$runner")" = 2 ]; } ||
  fail "up --runner-memory 40Gi does not request and limit 40Gi for the runner: $runner"
[ "$(jq -r .runner_memory "$run_dir/state.json")" = 40Gi ] ||
  fail "state.json does not keep --runner-memory 40Gi: $(jq -c .runner_memory "$run_dir/state.json")"
{ [ "$(grep -cE '^ +cpu: ' <<<"$runner")" = 2 ] && [ "$(grep -cxF '              cpu: "16"' <<<"$runner")" = 2 ]; } ||
  fail "up --runner-cpu 16 does not request and limit 16 CPUs for the runner: $runner"
[ "$(jq -r .runner_cpu "$run_dir/state.json")" = 16 ] ||
  fail "state.json does not keep --runner-cpu 16: $(jq -c .runner_cpu "$run_dir/state.json")"
# shellcheck disable=SC2030,SC2031 # STATE is cluster.sh's, set in this subshell alone
[ "$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  STATE=$run_dir/state.json
  manifest_values | grep -E '^RUNNER_(CPU|MEMORY)=' | sort | paste -sd' '
)" = "RUNNER_CPU=16 RUNNER_MEMORY=40Gi" ] || fail "a later render of the run does not take the runner's CPUs and memory from state.json"
listener_is listener 4 6Gi
listener_is dispatch-listener 1500m 2Gi
# shellcheck disable=SC2030,SC2031 # STATE is cluster.sh's, set in this subshell alone
[ "$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  STATE=$run_dir/state.json
  manifest_values | grep -E "$sizes_re" | sort | paste -sd' '
)" = "DISPATCH_LISTENER_CPU=1500m DISPATCH_LISTENER_MEMORY=2Gi LISTENER_CPU=4 LISTENER_MEMORY=6Gi" ] ||
  fail "a later render of the run does not take the listeners' sizes from state.json"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2030,SC2031,SC2034 # cluster.sh's, set in this subshell alone
  STATE=$run_dir/state.json OPT=([listener-cpu]=4 [listener-memory]=6Gi [dispatch-listener-cpu]=1500m [dispatch-listener-memory]=2Gi)
  ! held_bus_differs || fail "a take-over with the sizes its copy's listeners have would start them again"
  OPT[dispatch-listener-memory]=3Gi
  held_bus_differs || fail "a take-over with another --dispatch-listener-memory would keep the listeners its first Job started"
  OPT=()
  held_bus_differs || fail "a take-over at production's sizes would keep listeners of other sizes"
)
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"

for bad in 0Gi 97Gi 16 16G 16Mi 1.5Gi 016Gi; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-memory-$bad
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --runner-memory "$bad"
  { ((RC != 0)) && grep -qF -- "up: --runner-memory '$bad' is not a whole number of Gi from 1 to 96" "$tmp/out"; } ||
    fail "up took --runner-memory $bad, or refused it without naming it and the bound: exit $RC: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing --runner-memory $bad"
done
for bad in 0 100 7500m 1.5 08; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-cpu-$bad
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --runner-cpu "$bad"
  { ((RC != 0)) && grep -qF -- "up: --runner-cpu '$bad' is not a whole number of CPUs from 1 to 99" "$tmp/out"; } ||
    fail "up took --runner-cpu $bad, or refused it without naming it and the bound: exit $RC: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing --runner-cpu $bad"
done
for bad in "listener-cpu 0|whole cores from 1 to 99 or millicores" "dispatch-listener-cpu 1.5|whole cores from 1 to 99 or millicores" \
  "listener-memory 3072Mi|a whole number of Gi from 1 to 96" "dispatch-listener-memory 0Gi|a whole number of Gi from 1 to 96"; do
  size=${bad%%|*}
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-listener-size-${size% *}
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "--${size% *}" "${size#* }"
  { ((RC != 0)) && grep -qF -- "up: --${size% *} '${size#* }' is not ${bad#*|}" "$tmp/out"; } ||
    fail "up took --$size, or refused it without naming it and the bound: exit $RC: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing --$size"
done
pass "up requests and limits listener at --listener-cpu and --listener-memory, 2 and 3Gi by default, and dispatch-listener at --dispatch-listener-cpu and --dispatch-listener-memory, 500m and 1Gi by default, prints them, keeps them in state.json for every later render (production's where a state.json records none), starts them again in a take-over that names others, and refuses a size of another form by name before anything is created"
pass "up requests and limits the runner's CPUs at --runner-cpu, 8 by default, and its memory at --runner-memory, 16Gi by default, keeps both in state.json for every later render (8 and 16Gi where a state.json records none), and refuses a CPU count that is no whole number from 1 to 99 and a memory that is no whole number of Gi from 1 to 96 by name before anything is created"
}

readonly cloudsql_secret=scratch1 cloudsql_prod_addr=10.0.0.9 cloudsql_prefix=loadtest-clone-
readonly cloudsql_host=10.9.9.9 cloudsql_instance=loadtest-clone-1
readonly cloudsql_pw='p@ss w/ord'"'"'!'
cloudsql_args=(--database cloudsql --db-host "$cloudsql_host" --db-instance "$cloudsql_instance" --db-login-secret "$cloudsql_secret"
  --prod-address "$cloudsql_prod_addr" --instance-prefix "$cloudsql_prefix")
readonly -a dsn_sentinel_env=("DSN_HOST=$cloudsql_host" DSN_PORT=5432 DSN_USER=copyuser "DSN_PASSWORD=$cloudsql_pw"
  DSN_SSLMODE=require "DSN_INSTANCE=$cloudsql_instance")

part_cloudsql_up() {

local secret_refs
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-up
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --database cloudsql --db-host "$cloudsql_prod_addr" \
  --db-instance "$cloudsql_instance" --db-login-secret "$cloudsql_secret" --prod-address "$cloudsql_prod_addr" --instance-prefix "$cloudsql_prefix"
{ ((RC != 0)) && grep -qF -- "--db-host $cloudsql_prod_addr is production's address" "$tmp/out"; } ||
  fail "up took production's address as --db-host: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --db-host "$cloudsql_host"
{ ((RC != 0)) && grep -qF -- "--db-host is only for --database cloudsql" "$tmp/out"; } ||
  fail "up on the pod took --db-host: $(cat "$tmp/out")"
no_create || fail "up created something before refusing the database's flags"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql with a passing guard exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run

[ -z "$(doc_of StatefulSet postgres)" ] || fail "up --database cloudsql applied the Postgres StatefulSet"
[ -s "$fake/guard-runs" ] || fail "up --database cloudsql ran no target guard in the runner"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "the guard call is not loadgen copy -check-target -target cloudsql: $(cat "$fake/guard-runs")"
grep -q -- "-prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix" "$fake/guard-runs" ||
  fail "the guard call names no -prod-address and -instance-prefix: $(cat "$fake/guard-runs")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF -- '-instance "$DSN_INSTANCE"' "$fake/guard-runs" || fail "the guard call does not take the instance from the runner's env: $(cat "$fake/guard-runs")"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "up --database cloudsql scaled Dispatch above 0: $(grep -- 'scale deployment dispatch' "$fake/kubectl.log")"

grep -qxF '  replicas: 0' <<<"$(doc_of Deployment dispatch)" ||
  fail "up did not apply the Dispatch Deployment at 0 replicas"
grep -q 'command: \[/bin/sh, -ec\]' "$fake/applied.yaml" || fail "the Dispatch container does not compose DATABASE_URL in its own command"
grep -q 'exec /usr/local/bin/envoy-dispatch' "$fake/applied.yaml" || fail "the Dispatch command does not exec envoy-dispatch after composing the DSN"
grep -A1 -- '- name: DSN_HOST' "$fake/applied.yaml" | grep -qF "value: \"$cloudsql_host\"" || fail "the Dispatch Deployment does not take the database's host as a value"
for key in user password; do
  grep -qE "key: $key$" "$fake/applied.yaml" || fail "the Dispatch Deployment has no secretKeyRef for key $key"
done
[ "$(grep -c -- "name: $cloudsql_secret$" "$fake/applied.yaml")" -ge 2 ] ||
  fail "the Dispatch Deployment's login env do not both read the Secret $cloudsql_secret"
secret_refs=$(awk '{ indent = match($0, /[^ ]/) - 1 }
  ref && indent <= ref_indent { ref = 0 }
  ref && $1 == "name:" { gsub(/"/, "", $2); print $2 }
  /^ *(- )?(secretKeyRef|secretRef):$/ { ref = 1; ref_indent = indent }
  $1 == "secretName:" { gsub(/"/, "", $2); print $2 }' "$fake/applied.yaml" "$fake/created.yaml")
grep -qxF -- "$cloudsql_secret" <<<"$secret_refs" || fail "the manifests' Secret references do not name the login Secret $cloudsql_secret, so their reading is broken: $secret_refs"
! grep -q '^dispatch-copy-' <<<"$secret_refs" || fail "a manifest still reads an INFRA-7289 Secret dispatch-copy-*: $(grep '^dispatch-copy-' <<<"$secret_refs" | sort -u | tr '\n' ' ')"
grep -A1 -- '- name: DSN_INSTANCE' "$fake/created.yaml" | grep -qF "value: \"$cloudsql_instance\"" || fail "the runner Job does not carry the instance"
grep -A1 -- '- name: DSN_SSLMODE' "$fake/created.yaml" | grep -qF 'value: require' || fail "the runner Job does not carry sslmode require"
[ "$(jq -r .database "$run_dir/state.json")" = cloudsql ] || fail "state.json does not record database cloudsql"
[ "$(jq -r '[.cloudsql.host, .cloudsql.port, .cloudsql.instance, .cloudsql.login_secret] | join(" ")' "$run_dir/state.json")" = "$cloudsql_host 5432 $cloudsql_instance $cloudsql_secret" ] ||
  fail "state.json does not record the database: $(jq -c .cloudsql "$run_dir/state.json")"
! grep -qF -- "$cloudsql_pw" "$run_dir/state.json" || fail "state.json holds the Secret's password"
! grep -qF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" 2>/dev/null ||
  fail "a recorded kubectl command line holds the Secret's password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the cloudsql run exited $RC: $(cat "$tmp/out")"
pass "up --database cloudsql names the database by address and login: it refuses production's address, applies no Postgres StatefulSet, runs the target guard in the runner, applies Dispatch at 0 replicas with the login Secret's secretKeyRefs and a command that composes DATABASE_URL, and holds no part of the Secret's password on any command line"
}

part_github_fake_up() {

fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
local costs=$tmp/github-fake-graphql-costs.json empty_costs=$tmp/github-fake-graphql-costs-empty.json
local big_costs=$tmp/github-fake-graphql-costs-big.json bad_costs
printf '[]\n' >"$costs"
: >"$empty_costs"
head -c 1048577 /dev/zero >"$big_costs"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-refused
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake 5 --github-fake-image "$fake_image"
{ ((RC != 0)) && grep -q -- "--github-fake '5' is not sample or 0" "$tmp/out"; } || fail "up took --github-fake 5: exit $RC"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake sample
{ ((RC != 0)) && grep -q -- "--github-fake-image <ref@sha256> is required" "$tmp/out"; } || fail "up took --github-fake with no --github-fake-image: exit $RC"
[ ! -f "$fake/applied.yaml" ] || ! grep -q '^kind:' "$fake/applied.yaml" || fail "a refused up applied a manifest"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake-graphql-costs "$costs"
{ ((RC != 0)) && grep -qF -- '--github-fake-graphql-costs' "$tmp/out" && grep -qF -- '--github-fake sample|0' "$tmp/out"; } ||
  fail "up took --github-fake-graphql-costs without --github-fake: exit $RC: $(cat "$tmp/out")"
no_create || fail "up created something before refusing GraphQL costs without the GitHub fake"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --mix "$agents_mix_file"
{ ((RC != 0)) && grep -F -- '--github-fake' "$tmp/out" | grep -qF forward-merge && no_create; } ||
  fail "up took a --mix that holds the forward-merge route with no --github-fake, or created something first: exit $RC: $(tail -n 3 "$tmp/out")"
for bad_costs in "$tmp/no-such-graphql-costs.json" "$tmp" "$empty_costs" "$big_costs"; do
  reset_fake
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake sample --github-fake-image "$fake_image" \
    --github-fake-graphql-costs "$bad_costs" --merge-window-no-record "the test's merge window worker has no record of the day"
  { ((RC != 0)) && grep -qF -- '--github-fake-graphql-costs' "$tmp/out" && grep -qF -- "$bad_costs" "$tmp/out"; } ||
    fail "up took GraphQL costs from '$bad_costs', or did not name the refused file: exit $RC: $(cat "$tmp/out")"
  if [ "$bad_costs" = "$big_costs" ]; then
    grep -qF '1 MiB (1048576-byte) limit' "$tmp/out" || fail "up's oversize GraphQL cost refusal did not state the ConfigMap limit: $(cat "$tmp/out")"
  fi
  no_create || fail "up created something before refusing GraphQL costs from '$bad_costs'"
  [ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing GraphQL costs from '$bad_costs'"
done

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-up
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake sample --github-fake-image "$fake_image" \
  --merge-window-no-record "the test's merge window worker has no record of the day"
((RC == 0)) || fail "up --github-fake sample exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
dispatch=$(doc_of Deployment dispatch)
grep -A1 -- '- name: DISPATCH_GITHUB_API_BASE' <<<"$dispatch" | grep -q "value: http://github-fake.$ns.svc:9022" ||
  fail "the copy's Dispatch names no DISPATCH_GITHUB_API_BASE of the fake's Service"
for key in DISPATCH_APP_CLIENT_ID DISPATCH_APP_PEM_B64; do
  grep -q "key: $key$" <<<"$dispatch" || fail "the copy's Dispatch reads no $key from the run's Secret"
done
! grep -qE 'name: DISPATCH_DEV_SIGNIN$' "$fake/applied.yaml" || fail "the copy's Dispatch sets DISPATCH_DEV_SIGNIN"
pem=$(awk '$1 == "DISPATCH_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
base64 -d <<<"$pem" | openssl pkey -noout -text 2>/dev/null | grep -q 'Private-Key: (2048 bit' ||
  fail "the run's Secret holds no 2048-bit RSA key as DISPATCH_APP_PEM_B64"
[ "$(jq -r '.github_fake.latency + " " + .github_fake.image' "$run_dir/state.json")" = "sample $fake_image" ] ||
  fail "state.json does not record the fake: $(jq -c .github_fake "$run_dir/state.json")"
listener=$(doc_of Deployment listener)
for want in 'name: ENVOY_WEBHOOKS' 'value: github' 'name: ENVOY_CI_VERIFY' 'name: ENVOY_CI_LANE' 'key: ENVOY_GITHUB_WEBHOOK_SECRET' 'name: ENVOY_MERGE_WINDOW_APP_ID'; do
  grep -qF -- "$want" <<<"$listener" || fail "the copy's listener under --github-fake lacks '$want': $(grep -n 'ENVOY_' <<<"$listener")"
done
grep -A1 -- '- name: ENVOY_CI_VERIFY' <<<"$listener" | grep -qF 'value: "on"' || fail "the copy's listener does not run ENVOY_CI_VERIFY=on"
hook=$(jq -r '.secrets.github_webhook_secret' "$run_dir/state.json")
[[ $hook =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no throwaway webhook secret: '$hook'"
grep -qxF "  ENVOY_GITHUB_WEBHOOK_SECRET: $hook" "$fake/applied.yaml" || fail "the listener's Secret does not hold state.json's webhook secret"
! grep -qF -- "$hook" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the webhook secret is on a recorded command line or in the output"
! grep -qF -- "$pem" "$fake/kubectl.log" "$fake/kubectl-calls.log" 2>/dev/null || fail "a recorded kubectl command line holds the App key"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the github-fake run exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-none
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up with no fake exited $RC: $(cat "$tmp/out")"
! grep -qE '(name|key): (DISPATCH_GITHUB_API_BASE|DISPATCH_APP_|DISPATCH_VERDICT_APP_ID|DISPATCH_MERGE_WINDOW_|DISPATCH_MERGE_BOT_|ENVOY_WEBHOOKS|ENVOY_GITHUB_WEBHOOK_SECRET|ENVOY_CI_VERIFY)|^  ENVOY_GITHUB_WEBHOOK_SECRET:' "$fake/applied.yaml" ||
  fail "a run that names no fake applied a GitHub App, a base, a merge window or a GitHub route, which run only with the fake"
run_cluster down --namespace "$ns"
pass "up --github-fake sample names the fake's Service as the copy's DISPATCH_GITHUB_API_BASE with a throwaway 2048-bit App key from the run's Secret and no DISPATCH_DEV_SIGNIN, gives the copy's listener production's GitHub route with ENVOY_CI_VERIFY=on and a throwaway webhook secret kept in the listener's Secret and state.json, records the fake in state.json, keeps the key and the secret off every command line, refuses a bad delay and a missing image, and a run with no fake gets none of them"
}

part_cloudsql_broker() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-broker
FAKE_GUARD=broker run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 1)) || fail "up --database cloudsql with a guard that refuses broker exited $RC, not 1: $(cat "$tmp/out")"
[ -s "$fake/guard-runs" ] || fail "up ran no target guard in the runner"
grep -qF 'broker' "$tmp/out" || fail "up's refusal does not name broker: $(cat "$tmp/out")"
grep -qF 'the copy target guard refused' "$tmp/out" || fail "up does not say the target guard refused: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused cloudsql up exited $RC: $(cat "$tmp/out")"
pass "the guard refuses a clone that still holds broker: up --database cloudsql exits 1 and prints the guard's refusal naming broker"
}

part_cloudsql_no_dispatch() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-nodispatch
FAKE_GUARD=broker run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 1)) || fail "up --database cloudsql with a refusing guard exited $RC, not 1: $(cat "$tmp/out")"
[ -z "$(doc_of StatefulSet postgres)" ] || fail "a refused target applied the Postgres StatefulSet"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "a refused target scaled Dispatch above 0: $(grep -- 'scale deployment dispatch' "$fake/kubectl.log")"
! grep -q -- 'scale deployment/dispatch' "$fake/kubectl.log" ||
  fail "a refused target scaled deployment/dispatch: $(grep -- 'scale deployment' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused cloudsql up exited $RC: $(cat "$tmp/out")"
pass "a refused target never starts Dispatch: with a refusing guard no kubectl call scales Dispatch above 0 and no Postgres StatefulSet is applied"
}

readonly copy_recovery=2026-12-01T04:00:00Z copy_build_start=2026-12-01T05:00:00Z
# shellcheck disable=SC2054 # ACME,BETA is one --private-projects flag value, not two elements
copy_args=(--multiple 10 --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start "$copy_build_start")
readonly -a pod_dsn_env=("DSN_HOST=postgres.$ns.svc" DSN_PORT=5432 DSN_USER=dispatch "DSN_PASSWORD=$cloudsql_pw"
  DSN_SSLMODE=disable DSN_INSTANCE=postgres)
readonly restore_bucket=example-dump-bucket restore_prefix=dumps/2026-12-19T03:00:00Z/
readonly restore_snapshot=2026-12-19T03:00:00.123456Z restore_start=2026-12-19T10:00:00Z

part_copy() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
rm -f "$fake/guard-runs"

run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA
{ ((RC != 0)) && grep -qF -- '--recovery-point <RFC3339 UTC> is required' "$tmp/out"; } ||
  fail "copy accepted a missing --recovery-point on a database no restore loaded: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA --recovery-point not-a-date
{ ((RC != 0)) && grep -qF -- "--recovery-point 'not-a-date' is not an RFC3339" "$tmp/out"; } ||
  fail "copy accepted a malformed --recovery-point: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF -- '--build-start <RFC3339 UTC> is required' "$tmp/out"; } ||
  fail "copy accepted a missing --build-start on a database outside the pod: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start not-a-date
{ ((RC != 0)) && grep -qF -- "--build-start 'not-a-date' is not an RFC3339" "$tmp/out"; } ||
  fail "copy accepted a malformed --build-start: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start "$copy_build_start" \
  --baseline-comments 268870 --baseline-asks 13293
{ ((RC != 0)) && grep -qF -- '--baseline-documents <n> is required' "$tmp/out"; } ||
  fail "copy chose a multiple with no --baseline-documents: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 0 --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start "$copy_build_start"
{ ((RC != 0)) && grep -qF -- "--multiple '0' is not a whole number >= 1" "$tmp/out"; } ||
  fail "copy took --multiple 0: $(cat "$tmp/out")"
runner_starts=$(cat "$fake/runner-starts" 2>/dev/null || true)
for accept in '*' session_titles session_titles.title, 'session_titles.title;id' a.b.c.d; do
  run_cluster copy --namespace "$ns" "${copy_args[@]}" --title-check-accept "$accept"
  { ((RC != 0)) && grep -qF -- "--title-check-accept '$accept' is not a comma-separated list of table.column or schema.table.column" "$tmp/out"; } ||
    fail "copy took --title-check-accept '$accept': $(cat "$tmp/out")"
done
run_cluster copy --namespace "$ns" "${copy_args[@]}" --index-allowance 12
{ ((RC != 0)) && grep -qF -- "--index-allowance '12' is not a duration" "$tmp/out"; } || fail "copy took --index-allowance 12 (exit $RC): $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" "${copy_args[@]}" --migrate-image ghcr.io/example/envoy:latest
{ ((RC != 0)) && grep -qF -- "--migrate-image 'ghcr.io/example/envoy:latest' is not an image reference with its sha256 digest" "$tmp/out"; } ||
  fail "copy took --migrate-image ghcr.io/example/envoy:latest (exit $RC): $(cat "$tmp/out")"
[ "$(cat "$fake/runner-starts" 2>/dev/null || true)" = "$runner_starts" ] ||
  fail "a refused --title-check-accept or --index-allowance started a runner step: $(cat "$fake/runner-starts")"
[ ! -s "$fake/guard-runs" ] || fail "a refused copy ran a target guard"

rm -f "$fake/applied.yaml"
run_cluster copy --namespace "$ns" "${copy_args[@]}" --title-check-accept session_titles.title,loadtest_restore.source.record --index-allowance 12h
((RC == 0)) || fail "copy exited $RC: $(cat "$tmp/out")"

[ "$(grep -c -- 'copy -check-target -target cloudsql' "$fake/guard-runs")" = 2 ] ||
  fail "copy did not run exactly two target guards: $(cat "$fake/guard-runs")"
[ "$(grep -c 'DSN_DBNAME=dispatch_rank' "$fake/guard-runs")" = 1 ] || fail "copy ran no guard on the ranking copy dispatch_rank: $(cat "$fake/guard-runs")"
grep -q '/work/loadgen copy -make-rank-copy -target cloudsql' "$fake/runner-starts" ||
  fail "copy did not make the ranking copy with loadgen copy -make-rank-copy: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -q '/work/loadgen copy -drop-rank-copy -target cloudsql' "$fake/runner-starts" ||
  fail "copy did not drop the ranking copy with loadgen copy -drop-rank-copy: $(grep -- /work/loadgen "$fake/runner-starts")"
[ -n "$(doc_of Deployment dispatch-rank)" ] || fail "copy applied no ranking Deployment dispatch-rank"
for n in dispatch-rank dispatch-rank-pprof; do
  [ -n "$(doc_of Service "$n")" ] || fail "the ranking render has no Service $n"
done
grep -qE 'dispatch-loadtest/role: dispatch-rank$' "$fake/applied.yaml" || fail "the ranking render's role label is not dispatch-rank"
grep -q 'dbname=dispatch_rank sslmode=require' "$fake/applied.yaml" || fail "the ranking render does not read the database dispatch_rank"
grep -qxF '            - {name: DISPATCH_ROLES, value: "api,rooms"}' <<<"$(doc_of Deployment dispatch-rank)" ||
  fail "dispatch-rank of layout all does not run api,rooms alone: $(doc_of Deployment dispatch-rank | grep DISPATCH_ROLES || echo 'no DISPATCH_ROLES')"
grep -qE 'scale deployment dispatch-rank --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the ranking Dispatch to 1"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy did not rank the source once: $(cat "$fake/rank-clone-runs" 2>/dev/null)"
grep -q -- '-server http://dispatch-rank.loadtest-test.svc:8766' "$fake/rank-clone-runs" || fail "the source's ranking does not go through the dispatch-rank server: $(cat "$fake/rank-clone-runs")"
grep -q 'DSN_DBNAME=dispatch_rank' "$fake/rank-clone-runs" || fail "the source's ranking does not read dispatch_rank: $(cat "$fake/rank-clone-runs")"
grep -q -- '-out /work/copy' "$fake/rank-clone-runs" || fail "the source's ranking does not write /work/copy: $(cat "$fake/rank-clone-runs")"
grep -qE 'scale deployment dispatch-rank --replicas 0' "$fake/kubectl.log" || fail "copy did not scale dispatch-rank to 0"
for n in deployment/dispatch-rank service/dispatch-rank service/dispatch-rank-pprof; do
  grep -qxF "$n" "$fake/deleted" || fail "copy did not delete $n, which the ranking render made: $(paste -sd' ' "$fake/deleted")"
done
[ "$(grep -oE '^copy-[a-z-]+ setsid sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)" = copy-rank-make,copy-rank-drop,copy-multiply,copy-probe,copy-seed-finish,copy-rank-copy ] ||
  fail "copy's runner jobs did not run in order: $(grep -oE '^copy-[a-z-]+ setsid sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -recovery-point $copy_recovery -build-start $copy_build_start( |$)" "$fake/runner-starts" ||
  fail "the multiply call lacks -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -recovery-point and -build-start: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -qE "/work/loadgen copy -target cloudsql .* -build-start $copy_build_start -title-check-accept session_titles\.title,loadtest_restore\.source\.record -index-allowance 12h -server-commit [0-9a-f]{40}( |$)" "$fake/runner-starts" ||
  fail "the multiply call does not carry -title-check-accept session_titles.title,loadtest_restore.source.record -index-allowance 12h and -server-commit after -build-start: $(grep -- /work/loadgen "$fake/runner-starts")"
[ "$(grep -c -- '-title-check-accept' "$fake/runner-starts")" = 1 ] ||
  fail "a call other than the multiply carries -title-check-accept: $(grep -- -title-check-accept "$fake/runner-starts")"
grep -qxF 'cluster.sh: copy: multiplying the copy (-multiple 10, private projects: 2)' "$tmp/out" ||
  fail "copy did not log how many private projects the multiply scrubs: $(grep -F 'multiplying the copy' "$tmp/out")"
! grep -qE 'ACME|BETA' "$tmp/out" || fail "copy printed a private project's key to its log: $(grep -E 'ACME|BETA' "$tmp/out")"
! grep -q -- '-max-multiple' "$fake/runner-starts" || fail "a run whose claim up sized for no multiple passed -max-multiple"
grep -qE '/work/loadgen copy -probe-projects .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the probe call is not loadgen copy -probe-projects through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
! grep -E '/work/loadgen seed-finish .* -new-database' "$fake/runner-starts" ||
  fail "copy's seed-finish marks fills done on a copy, whose rows can be older than their triggers"
grep -qE '/work/loadgen seed-finish -pg-file .* -skip-tree-fill' "$fake/runner-starts" ||
  fail "the seed-finish call is not loadgen seed-finish -pg-file -skip-tree-fill, which leaves the display tree fill to the run's wait: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -qE '/work/loadgen copy -rank -rank-side copy .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the copy ranking is not loadgen copy -rank -rank-side copy through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the copy's Dispatch to 1"
[ "$(grep -c -- "-recovery-point $copy_recovery -build-start $copy_build_start" "$fake/runner-starts")" = 1 ] ||
  fail "a call other than the multiply carries -recovery-point or -build-start: $(grep -- /work/loadgen "$fake/runner-starts")"
[ "$(jq -r '"\(.copy.snapshot) \(.copy.build_start) \(.copy.multiple)"' "$run_dir/state.json")" = "$copy_recovery $copy_build_start 10" ] ||
  fail "state.json does not record the source's snapshot, its build's start and the multiple: $(jq -c .copy "$run_dir/state.json")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$fake/guard-runs" "$fake/rank-clone-runs" ||
  fail "a recorded command line holds the database's password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the copy run exited $RC: $(cat "$tmp/out")"
pass "cluster.sh copy runs its steps in order on the fakes -- the guards on dispatch and dispatch_rank, the ranking copy made, the source's ranking through dispatch-rank, the ranking copy dropped, the multiply, the probe projects and seed-finish through the copy's Dispatch, and the copy's ranking -- each loadgen copy call's flags are right, --title-check-accept reaching the multiply's alone, a missing or malformed flag, --title-check-accept's among them, is refused by name before any step, and no command line holds the database's password"
}

part_copy_broker() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-broker
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
rm -f "$fake/applied.yaml"
FAKE_RANK_GUARD=broker run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 1)) || fail "copy with a ranking copy that holds broker exited $RC, not 1: $(cat "$tmp/out")"
grep -qF broker "$tmp/out" || fail "copy's refusal does not name broker: $(cat "$tmp/out")"
grep -qF "the copy target guard refused the database dispatch_rank" "$tmp/out" || fail "copy does not say the ranking copy's guard refused: $(cat "$tmp/out")"
! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null || fail "copy applied the ranking Dispatch although the ranking copy's guard refused"
! grep -qE 'scale deployment dispatch(-rank)? --replicas [1-9]' "$fake/kubectl.log" ||
  fail "copy scaled a Dispatch above 0 although the ranking copy's guard refused: $(grep 'scale deployment' "$fake/kubectl.log")"
[ ! -s "$fake/rank-clone-runs" ] || fail "copy ranked the source although the ranking copy's guard refused"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused copy exited $RC: $(cat "$tmp/out")"
pass "copy refuses a ranking copy that still holds broker: it exits 1 naming broker, applies no dispatch-rank and scales no Dispatch above 0"
}

# migrate_stop_problems JOB CLASS TEXT: how the command's stop on the failed migrate Job JOB does not
# name the class CLASS, its exit status, its end and its log, prints the error's text TEXT, or how the
# Job's log and state.json do not keep that text.
migrate_stop_problems() {
  local job=$1 class=$2 text=$3 dir
  dir=$(printf '%s' "$LOADTEST_CLUSTER_ROOT"/lt-*)
  grep -F "the migrate step failed: the Job $job of " "$tmp/out" |
    grep -qE " failed: class $class, exit 1, ended at 2026-12-20T10:00:00Z, in step [-a-z0-9]+; its log is $dir/logs/$job.log\$" ||
    printf 'the stop does not name the Job %s, class %s, exit 1, its end, its step and its log\n' "$job" "$class"
  ! grep -qF -- "$text" "$tmp/out" "$dir/logs/$job.log" "$dir/state.json" || printf 'the output, the log or state.json holds the error text\n'
  jq -e --arg j "$job" '.migrate_jobs[$j].error | test("^migrate attempt 1: ended [-0-9T:.]+Z, exit 1, step [-a-z0-9]+( \\(SQLSTATE [0-9A-Z]{5}\\))?$")' "$dir/state.json" >/dev/null ||
    printf 'state.json does not keep the result: %s\n' "$(jq -c --arg j "$job" '.migrate_jobs[$j].error' "$dir/state.json")"
}

# A stage's bytes of the fake Postgres pod's private log.
readonly pg_stage_lines='2026-12-20 10:00:00.000 UTC [70] LOG:  duration: 1500.000 ms  statement: commit
2026-12-20 10:00:01.000 UTC [71] LOG:  duration: 2500.000 ms  statement: select 1'
readonly at_limit_result=', exit 1, step decisions-phase-1 (SQLSTATE 57014), object-read-limit'
# fallback_problems NAME LINE IMAGE: how the copy, past the line LINE of kubectl.log, did not run the
# migrate step of the Deployment NAME in its server's image, on that Job's failure in IMAGE, then in
# the server's image again, and only then start the server.
fallback_problems() {
  local name=$1 mark=$2 image=$3 server failed fallback again scale job want
  server=$(jq -r .images.dispatch "$run_dir/state.json")
  failed=$(job_event poll "migrate-$name" "$mark" Failed)
  fallback=$(job_event poll "migrate-image-$name" "$mark" Complete)
  again=$(job_event poll "migrate-again-$name" "$mark" Complete)
  scale=$(kube_after "$mark" "scale deployment $name --replicas 1")
  { [ -n "$failed" ] && [ -n "$fallback" ] && [ -n "$again" ] && [ -n "$scale" ] && ((failed < fallback && fallback < again && again < scale)); } ||
    printf 'the order is not %s in the server image (failed %s), in --migrate-image (complete %s), in the server image (complete %s), then its start (scale %s)\n' \
      "$name" "${failed:-none}" "${fallback:-none}" "${again:-none}" "${scale:-none}"
  for job in "migrate-$name" "migrate-image-$name" "migrate-again-$name"; do
    want=$server
    [ "$job" != "migrate-image-$name" ] || want=$image
    grep -qxF "          image: $want" <<<"$(doc_of Job "$job" "$fake/jobs.yaml")" || printf 'the Job %s does not run %s\n' "$job" "$want"
    jq -e --arg j "$job" --arg i "$want" --arg f "migrate-$name" --arg e "$at_limit_result" '.migrate_jobs[$j] | .image == $i and .seconds == 3600
      and (if $j == $f then .end == "Failed" and (.error | endswith($e)) else .end == "Complete" and (has("error") | not) end)' "$run_dir/state.json" >/dev/null ||
      printf 'state.json does not record the image, the time and the end or error of the Job %s: %s\n' "$job" "$(jq -c --arg j "$job" '.migrate_jobs[$j]' "$run_dir/state.json")"
  done
  ! grep -qF "$image" <<<"$(doc_of Deployment "$name")" || printf 'the server %s runs %s\n' "$name" "$image"
}

part_copy_resumes() {

local migrate_image problems mark bad why jobs text reason
local at_limit='migrate: decisions-phase-1: read the ask rows their marker does not mark: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)'
migrate_image=ghcr.io/example/envoy@sha256:$(printf 'e%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-resumes
export "${dsn_sentinel_env[@]}"
export FAKE_MIGRATE=carries
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
FAKE_SERVER_IMAGE=$(jq -r .images.dispatch "$run_dir/state.json")
export FAKE_COPY_FULL_FAIL_ONCE=1 FAKE_SERVER_IMAGE
rm -f "$fake/migrated"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_RC_FAIL_JOB=copy-rank-drop FAKE_MIGRATE_FAIL=$at_limit FAKE_MIGRATE_FAIL_JOBS=migrate-dispatch-rank run_cluster copy --namespace "$ns" "${copy_args[@]}" --migrate-image "$migrate_image"
{ ((RC == 1)) && [ -f "$fake/rank-database" ] && [ -f "$fake/rank-clone-done" ] && ! grep -q '^copy-multiply ' "$fake/runner-starts"; } ||
  fail "copy that could not drop the ranking copy exited $RC, not 1, left no ranked source behind, or went on to the multiply: $(cat "$tmp/out")"
problems=$(fallback_problems dispatch-rank "$mark" "$migrate_image")
[ -z "$problems" ] || fail "copy --migrate-image whose source's ranking met the object read's limit: $problems"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "the first copy did not rank the source once"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}" --resume --migrate-image "$migrate_image"
{ ((RC == 1)) && grep -q '^copy-multiply ' "$fake/runner-starts"; } || fail "copy whose multiply failed exited $RC, not 1, or did not reach the multiply: $(cat "$tmp/out")"
[ "$(grep -oE '^copy-(rank-[a-z]+|multiply) ' "$fake/runner-starts" | paste -sd, -)" = 'copy-rank-make ,copy-rank-drop ,copy-rank-drop ,copy-multiply ' ] ||
  fail "copy --resume did not drop the ranking copy that the first try left, before its multiply: $(grep -oE '^copy-[a-z-]+' "$fake/runner-starts" | paste -sd, -)"
{ [ ! -f "$fake/rank-database" ] && [ -n "$(kube_after "$mark" 'delete deployment/dispatch-rank service/dispatch-rank service/dispatch-rank-pprof')" ]; } ||
  fail "copy --resume went on beside the unscrubbed ranking copy or its server"
! grep -q -- '-end-by' "$fake/runner-starts" || fail "a copy in no run-job Job passed the multiply -end-by: $(grep -- -end-by "$fake/runner-starts")"
kubectl_lines=$(wc -l <"$fake/kubectl.log")
started=$EPOCHSECONDS
FAKE_MIGRATE_FAIL=$at_limit FAKE_MIGRATE_FAIL_JOBS=migrate-dispatch LOADTEST_JOB_DEADLINE_SECONDS=172800 run_cluster copy --namespace "$ns" "${copy_args[@]}" --resume --migrate-deadline 21600 --migrate-image "$migrate_image"
ended=$EPOCHSECONDS
((RC == 0)) || fail "copy --resume exited $RC: $(cat "$tmp/out")"
end_by=$(grep -oE -- '-end-by [0-9TZ:-]+' "$fake/runner-starts" | tail -n 1 | cut -d' ' -f2) || end_by=""
end_s=$(date -u -d "$end_by" +%s 2>/dev/null) || end_s=0
reserve=$((21600 + 300 + 5400 + 14400 + 5400 + 1800))
((end_s >= started + 172800 - reserve && end_s <= ended + 172800 - reserve)) ||
  fail "copy in a run-job Job of 172800 s with --migrate-deadline 21600, started at $started, did not pass the multiply -end-by $reserve s before the Job's deadline (the migrate's 21900 s, the probe's 5400, seed-finish's 14400, the ranking's 5400 and 1800 for the teardown): '$end_by'"
first_scale=$(tail -n +"$((kubectl_lines + 1))" "$fake/kubectl.log" | grep -oE 'scale deployment dispatch --replicas [0-9]+' | head -n 1)
[ "$first_scale" = "scale deployment dispatch --replicas 0" ] ||
  fail "copy --resume's first scale of the copy's Dispatch is '$first_scale', not to 0 before the multiply"
grep -qF "step 2 only removes what the ranking used" "$tmp/out" || fail "copy --resume did not skip the source's ranking: $(cat "$tmp/out")"
problems=$(fallback_problems dispatch "$kubectl_lines" "$migrate_image")
[ -z "$problems" ] || fail "copy --migrate-image whose migrate Job met the object read's limit: $problems"
[ "$(jq -c '[.copy.migrate_jobs[].deployment] | unique | length' "$run_dir/state.json")" = 6 ] ||
  fail "the copy's stage times do not tell its six migrate Jobs apart: $(jq -c .copy.migrate_jobs "$run_dir/state.json")"
[ "$(awk '$1 == "activeDeadlineSeconds:" { print $2 }' <<<"$(doc_of Job migrate-again-dispatch "$fake/jobs.yaml")")" -le 21600 ] ||
  fail "the third migrate Job has a deadline past the step's own: $(doc_of Job migrate-again-dispatch "$fake/jobs.yaml" | grep activeDeadlineSeconds)"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy --resume ranked the source again: $(cat "$fake/rank-clone-runs")"
[ "$(grep -c '^copy-rank-make ' "$fake/runner-starts")" = 1 ] || fail "copy --resume made the ranking copy again"
[ "$(grep -c '^copy-multiply ' "$fake/runner-starts")" = 2 ] || fail "copy --resume did not run the multiply again"
grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "copy --resume did not reach the copy's ranking (step 5)"
for bad in "another statement's timeout|migrate-dispatch|migrate: decisions-phase-1: read whether an ask or a follower names no node: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)|" \
  "another pass's timeout|migrate-dispatch|migrate: version-counts-fill: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)|" \
  "another error after an attempt at the limit|migrate-dispatch|$at_limit\\nmigrate: open database: connection refused|" \
  "the Job's deadline|migrate-dispatch|$at_limit|DeadlineExceeded" \
  "the limit, then an error of the fallback|migrate-dispatch migrate-image-dispatch|$at_limit|" \
  "the limit twice|migrate-dispatch migrate-again-dispatch|$at_limit|"; do
  IFS='|' read -r why jobs text reason <<<"$bad"
  mark=$(wc -l <"$fake/kubectl.log")
  FAKE_MIGRATE_FAIL=$(printf '%b' "$text") FAKE_MIGRATE_FAIL_JOBS=$jobs FAKE_MIGRATE_FAIL_REASON=$reason run_cluster copy --namespace "$ns" "${copy_args[@]}" --resume
  { ((RC != 0)) && tail -n1 "$tmp/out" | grep -qF "the migrate step failed: the Job ${jobs##* } of " && ! grep -qF SQLSTATE "$tmp/out" && [ -z "$(kube_after "$mark" 'scale deployment dispatch --replicas 1')" ]; } ||
    fail "$why printed the error's text or did not stop copy with the error of the Job ${jobs##* } before the server started (exit $RC): $(tail -n 2 "$tmp/out")"
  [ "$(for f in migrate-image-dispatch migrate-again-dispatch; do [ -z "$(job_creates "$f" "$mark")" ] || printf '%s ' "$f"; done)" = "$(case $jobs in *image*) echo 'migrate-image-dispatch ' ;; *again*) echo 'migrate-image-dispatch migrate-again-dispatch ' ;; esac)" ] ||
    fail "$why started another migrate Job: $(awk -v a="$mark" '$1 == "create" && $3 > a' "$fake/job-events.log")"
done
mark=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}" --resume
{ ((RC == 0)) && [ -n "$(job_event poll migrate-dispatch "$mark" Complete)" ] && [ -z "$(job_creates migrate-image-dispatch "$mark")$(job_creates migrate-again-dispatch "$mark")" ] &&
  jq -e '.copy.migrate_jobs | has("migrate-dispatch") and (has("migrate-image-dispatch") or has("migrate-again-dispatch") | not)' "$run_dir/state.json" >/dev/null; } ||
  fail "copy --migrate-image whose server's own migrate Job completed exited $RC, ran a fallback, or records one: $(jq -c .copy.migrate_jobs "$run_dir/state.json") $(tail -n 2 "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the resumed copy exited $RC: $(cat "$tmp/out")"
pass "copy resumes: after a failed drop of the ranking copy, copy --resume removes the ranking's server and database before the multiply; after a failed multiply, copy --resume skips the source's ranking (already in the step directory) and runs the multiply again, then the probe projects, seed-finish and the copy's ranking; in a run-job Job the multiply must end before the Job's deadline by the time the steps after it may take, its migrate deadline among them (-end-by). With --migrate-image, the source's ranking and the copy each run the server image's own migrate Job first; only where it fails at its object read's limit does a Job of that image run, then the server image's again, within one deadline, before the server starts, and each other failure stops the copy"
}

pod_up() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  shift
  export "${pod_dsn_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "$@"
  ((RC == 0)) || fail "up on the copy's Postgres pod exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  pg_pw=$(jq -r .secrets.pg_password "$run_dir/state.json")
}

part_restore() {

local dump_pg='18.7 (Ubuntu 18.7-1.pgdg24.04+1)' copy_pg='18.7 (Debian 18.7-1.pgdg13+5)'
pod_up "$tmp/root-restore" --source-size-gib 1 --claim-multiple 7
[ "$(jq -r '"\(.postgres.volume) \(.postgres.claim_multiple) \(.postgres.tier) \(.postgres.compute_class)"' "$run_dir/state.json")" = "10Gi 7 db-custom-32-212992 dispatch-scratch-db" ] ||
  fail "up did not record the claim, its multiple, the tier and the class: $(jq -c .postgres "$run_dir/state.json")"
grep -q '^ *storage: 10Gi$' "$fake/applied.yaml" || fail "the Postgres claim is not 10Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
grep -qF 'cloud.google.com/compute-class: "dispatch-scratch-db"' "$fake/applied.yaml" || fail "the Postgres pod does not select the ComputeClass dispatch-scratch-db"
{ grep -qF 'cpu: "32"' "$fake/applied.yaml" && grep -qF 'memory: 208Gi' "$fake/applied.yaml"; } ||
  fail "the Postgres pod is not at production's tier, 32 CPU and 208Gi"

mark=$(own_calls_mark)
run_cluster restore --namespace "$ns" --dump-prefix "$restore_prefix"
{ ((RC != 0)) && grep -qF -- '--dump-bucket <bucket> is required' "$tmp/out"; } || fail "restore took no --dump-bucket: $(cat "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix 'dumps/a,uid=0/'
{ ((RC != 0)) && grep -qF -- "--dump-prefix 'dumps/a,uid=0/' is not a path of the bucket" "$tmp/out"; } || fail "restore took a prefix with a comma: $(cat "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --run-start "$restore_start"
{ ((RC != 0)) && grep -qF -- "restore takes no --run-start" "$tmp/out"; } || fail "restore took a --run-start: $(cat "$tmp/out")"
CLUSTER_TEST_JQ_FAULT='"NAMESPACE=' run_cluster_override "$jq_fault" restore --namespace "$ns" --dump-bucket "$restore_bucket" \
  --dump-prefix "$restore_prefix" --dump-stage-gib 20
{ ((RC != 0)) && grep -qF "restore: reading state.json's values for manifests/restore.yaml failed, so nothing was changed" "$tmp/out"; } ||
  fail "restore whose read of state.json's values failed did not stop naming the read: exit $RC: $(tail -n 3 "$tmp/out")"
writes=$(own_calls_since "$mark" | grep -E -- "^-n $ns (scale|apply|create|delete|exec) " || true)
[ -z "$writes" ] || fail "a refused restore changed the copy: $writes"

FAKE_EXEC_DROPPED="loadgen restore" run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --jobs 8 --dump-stage-gib 20
((RC == 1)) || fail "restore into a claim too small for the restored database exited $RC, not 1: $(cat "$tmp/out")"
stop=$(grep -n 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
dropped=$(grep -n 'drop database if exists dispatch with (force)' "$fake/kubectl.log" | cut -d: -f1)
created=$(grep -n 'create database dispatch owner dispatch' "$fake/kubectl.log" | cut -d: -f1)
job=$(awk '$1 == "create" { print $2 }' "$fake/restore-job.log")
loaded=$(grep -n 'exec -i restore-q8x4m -c restore' "$fake/kubectl.log" | cut -d: -f1)
gone=$(awk '$1 == "delete" { print $2 }' "$fake/restore-job.log")
ext=$(grep -n 'create extension if not exists pg_stat_statements' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
for v in stop dropped created job loaded gone ext; do
  [ -n "${!v}" ] || fail "restore made no $v call: $(cat "$fake/kubectl.log")"
done
((stop < dropped && dropped < created && created <= job && job < loaded && loaded <= gone && gone < ext)) ||
  fail "restore's order is wrong (stop $stop, drop $dropped, create $created, Job $job, load $loaded, delete $gone, extension $ext)"
ended=$(grep -nx 'exec-ended' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$ended" ] && ((ended < gone)); } || fail "the restore's Job was deleted at call $gone, before the restore whose exec had lost its connection ended (${ended:-not at all})"
grep -qF 'serviceAccountName: dispatch-copy-restore' "$fake/created.yaml" || fail "the restore Job does not run as dispatch-copy-restore"
grep -qF "bucketName: $restore_bucket" "$fake/created.yaml" || fail "the restore Job does not mount the bucket $restore_bucket"
grep -qF "mountOptions: \"implicit-dirs,only-dir=${restore_prefix%/}\"" "$fake/created.yaml" || fail "the restore Job does not mount the dump's prefix alone"
[ -x "$fake/restore/work/loadgen" ] || fail "restore did not copy loadgen into the restore's pod"
run_line=$(cat "$fake/restore-runs")
# shellcheck disable=SC2016 # the restore pod's sh variables, as the recorded script holds them
for want in '/work/loadgen restore -dump "$1" -dump-prefix "$2" -dsn-file "$f" -jobs "$3"' \
  " sh /dump $restore_prefix 8"; do
  [[ $run_line == *"$want"* ]] || fail "loadgen restore's call lacks '$want': $run_line"
done
grep -qxF "host=postgres.$ns.svc port=5432 user=dispatch password='$pg_pw' dbname=dispatch sslmode=disable" "$fake/restore-stdin" ||
  fail "loadgen restore did not get the copy's DSN on its standard input: $(cat "$fake/restore-stdin")"
! grep -rqF -- "$pg_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/restore-runs" ||
  fail "a recorded command line holds the Postgres password"
[ "$(jq -r '"\(.restore.snapshot) \(.restore.dump_prefix) \(.restore.build_started_at) \(.restore.size_bytes)"' "$run_dir/state.json")" = "$restore_snapshot $restore_prefix $restore_start 10737418240" ] ||
  fail "state.json does not record the restore: $(jq -c .restore "$run_dir/state.json")"
[ "$(jq -r '"\(.restore.dump_server_version)|\(.restore.copy_server_version)"' "$run_dir/state.json")" = "$dump_pg|$copy_pg" ] ||
  fail "state.json does not record the dump's and the copy's server versions: $(jq -c .restore "$run_dir/state.json")"
mkdir -p "$tmp/restore-copy-meta"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091 # followed under shellcheck -x
  source "$cluster"
  NS=$ns
  set_run "$run"
  container_snapshot "$tmp/restore-copy-meta/containers.tsv"
  write_copy_meta "$tmp/restore-copy-meta/copy-meta.json" "$tmp/restore-copy-meta" steps false
) || fail "write_copy_meta on the restored copy failed"
jq -e --arg d "$dump_pg" --arg c "$copy_pg" '.postgres.version != "" and .postgres.dump_server_version == $d and .postgres.copy_server_version == $c' \
  "$tmp/restore-copy-meta/copy-meta.json" >/dev/null ||
  fail "a step's copy-meta.json, which its meta.json holds as copy, does not carry the restore's server versions beside select version(): $(jq -c .postgres "$tmp/restore-copy-meta/copy-meta.json" 2>/dev/null)"
jq -e --arg sc "$(jq -r .storage_class "$run_dir/state.json")" '$sc != "" and .postgres.storage_class == $sc and .postgres.volume != null' \
  "$tmp/restore-copy-meta/copy-meta.json" >/dev/null ||
  fail "a step's copy-meta.json does not carry the Postgres claim's storage class ($(jq -r .storage_class "$run_dir/state.json")) beside its size: $(jq -c .postgres "$tmp/restore-copy-meta/copy-meta.json" 2>/dev/null)"
grep -qF "restore done: the dump's snapshot $restore_snapshot, the restore's start $restore_start; database dispatch is 10.0 GiB" "$tmp/out" ||
  fail "restore did not print both times and the size: $(cat "$tmp/out")"
grep -qF -- "needs a 100Gi claim, more than this run's 10Gi; bring the copy up again with --source-size-gib 10.0 --claim-multiple 7" "$tmp/out" ||
  fail "restore did not refuse a claim too small for the restored database: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restore exited $RC: $(cat "$tmp/out")"

pod_up "$tmp/root-restore-refused"
FAKE_RESTORE=refuse run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20
((RC == 1)) || fail "restore of a refused dump exited $RC, not 1: $(cat "$tmp/out")"
{ grep -qF 'loadgen restore ended with 1 (class unclassified, stage restore, image ' "$tmp/out" && grep -qF "; its private log is $run_dir/logs/restore.log" "$tmp/out" &&
  ! grep -qF 'masked-post-data.sql' "$tmp/out"; } ||
  fail "restore's refusal does not name its class, stage, image and private log, or prints loadgen's message: $(cat "$tmp/out")"
grep -qF 'masked-post-data.sql' "$run_dir/logs/restore.log" || fail "restore.log does not hold loadgen's refusal"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the restore Job of a refused dump was not deleted"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1
{ ((RC != 0)) && grep -qF 'holds a restore that did not finish' "$tmp/out"; } || fail "copy took a database whose restore did not finish: $(cat "$tmp/out")"
! grep -q '^copy-' "$fake/runner-starts" 2>/dev/null || fail "copy started a step on an unfinished restore"
run_cluster down --namespace "$ns"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-restore-cloudsql
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20
{ ((RC != 0)) && grep -qF "database is outside the pod (--database cloudsql); restore loads the copy's Postgres pod only" "$tmp/out"; } ||
  fail "restore took a run whose database is outside the pod: $(cat "$tmp/out")"
[ ! -s "$fake/restore-job.log" ] || fail "restore of an outside database created the restore Job"
run_cluster down --namespace "$ns"
pass "restore stops Dispatch, empties database dispatch, runs loadgen restore in a Job of the restore identity with the dump's prefix mounted alone and the DSN on standard input, deletes the Job, records the snapshot, the dump's and the copy's server versions and the size and prints both times, a step's copy-meta.json carries both versions and the Postgres claim's storage class, it refuses a claim too small for the restored database, a refused dump, a malformed flag before any change and a database outside the pod, and copy refuses an unfinished restore"
}

listener_up_before_dispatch() {
  awk -v from="$1" 'NR <= from { next }
    index($0, "scale deployment listener --replicas 0") { up = 0; stream = 0 }
    index($0, "scale deployment dispatch-listener --replicas 0") { own = 0 }
    index($0, "scale deployment listener --replicas 1") { up = NR; stream = 0 }
    index($0, "scale deployment dispatch-listener --replicas 1") { own = up }
    up && index($0, "stream info ENVOY_NOTIFICATIONS --json") { stream = NR }
    /scale deployment dispatch(-rank)? --replicas [1-9]/ { ok = up && own && stream; exit }
    END { exit !ok }' "$fake/kubectl.log"
}
listener_lines() {
  grep -nE 'scale deployment ((dispatch-)?listener|dispatch(-rank)?) --replicas|stream info ENVOY_NOTIFICATIONS' "$fake/kubectl.log" |
    awk -F: -v from="$1" '$1 > from' | tr '\n' ' '
}

part_restore_stage() {

local case_ value want mark writes job create delete claim quota=$tmp/quota-restore.json
pod_up "$tmp/root-restore-stage" --source-size-gib 1 --claim-multiple 7
jq -n '{apiVersion: "v1", kind: "List", items: [{metadata: {name: "dispatch-scratch"},
  status: {hard: {"requests.storage": "7032Gi"}, used: {"requests.storage": "103Gi"}}}]}' >"$quota"
mark=$(own_calls_mark)
for case_ in "|--dump-stage-gib N is required" "5.5|--dump-stage-gib '5.5' is not a whole number of GiB" "0|--dump-stage-gib '0' is not a whole number of GiB" \
  "6930|the run's claims (the restore Job's stage 6930Gi: 6930Gi) do not fit quota dispatch-scratch's requests.storage: 7032Gi hard, 103Gi used, 6929Gi free; nothing was created"; do
  value=${case_%%|*} want=${case_#*|}
  FAKE_QUOTA_JSON=$quota run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" ${value:+--dump-stage-gib "$value"}
  { ((RC != 0)) && grep -qF -- "restore: $want" "$tmp/out"; } || fail "restore took --dump-stage-gib '$value', or did not say why: $(tail -n 3 "$tmp/out")"
done
writes=$(own_calls_since "$mark" | grep -E -- "^-n $ns (scale|apply|create|delete|exec) " || true)
[ -z "$writes" ] || fail "a refused --dump-stage-gib changed the copy: $writes"
pass "restore refuses a missing --dump-stage-gib, one that is no whole number and one above the quota's room beside the run's claims, before anything is created"

FAKE_QUOTA_JSON=$quota FAKE_RESTORED_BYTES=1073741824 run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 6929
((RC == 0)) || fail "restore --dump-stage-gib 6929 exited $RC: $(tail -n 5 "$tmp/out")"
job=$(doc_of Job restore "$fake/created.yaml")
for want in '                storageClassName: premium-rwo' '                    storage: 6929Gi' '              mountPath: /stage' \
  '                  dispatch-loadtest/role: restore' "                  dispatch-loadtest/run: $run"; do
  grep -qxF -- "$want" <<<"$job" || fail "the restore Job's stage claim lacks '$want': $job"
done
# shellcheck disable=SC2016 # the restore pod's sh variables, as the recorded script holds them
[[ $(cat "$fake/restore-runs") == *'-jobs "$3" -stage "$4"'*" sh /dump $restore_prefix 4 /stage"* ]] ||
  fail "loadgen restore was not run with -stage /stage: $(cat "$fake/restore-runs")"
jq -e '[.restore.stages[].name] == ["stage-copy", "checksum", "load"] and all(.restore.stages[]; .bytes == 205084464128 and .started_at != null and .ended_at != null)' \
  "$run_dir/state.json" >/dev/null || fail "state.json's restore does not keep the stages: $(jq -c .restore "$run_dir/state.json")"
grep -qF 'restore stages: stage-copy from 2026-12-19T10:00:05Z to 2026-12-19T10:20:05Z, 205084464128 bytes; checksum from' "$tmp/out" ||
  fail "restore's log does not name each stage: $(grep -F 'restore stages' "$tmp/out")"
pass "restore --dump-stage-gib 6929 gives the restore Job a 6929Gi claim of the run's storage class at /stage, runs loadgen restore -stage /stage, and keeps and names the stages"

FAKE_RESTORE=refuse run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20
((RC == 1)) || fail "restore of a refused dump exited $RC, not 1: $(tail -n 3 "$tmp/out")"
create=$(awk '$1 == "create" { n = $2 } END { print n }' "$fake/restore-job.log")
delete=$(awk '$1 == "delete" { n = $2 } END { print n }' "$fake/restore-job.log")
claim=$(awk '$1 == "delete-claim" { n = $2 } END { print n }' "$fake/restore-job.log")
{ [ -n "$create" ] && [ -n "$delete" ] && [ -n "$claim" ] && ((create < delete && delete < claim)); } ||
  fail "a failed restore did not delete its Job and then its stage claim (create ${create:-none}, delete ${delete:-none}, claim ${claim:-none})"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restores exited $RC: $(cat "$tmp/out")"
pass "a failed restore deletes its Job and then its stage claim by its labels"
}

part_copy_pod() {

local from
pod_up "$tmp/root-copy-pod" --source-size-gib 10 --claim-multiple 7
from=$(wc -l <"$fake/kubectl.log")
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20
((RC == 0)) || fail "restore exited $RC: $(cat "$tmp/out")"
rm -f "$fake/guard-runs"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF 'restored from a dump, whose snapshot the copy reads; it takes no --recovery-point' "$tmp/out"; } ||
  fail "copy took --recovery-point after a restore: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --build-start "$copy_build_start"
{ ((RC != 0)) && grep -qF 'it takes no --build-start' "$tmp/out"; } ||
  fail "copy took --build-start after a restore: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "a refused copy ran a target guard"
FAKE_PG_SERVICE_RUN='' run_cluster copy --namespace "$ns" --private-projects none --baseline-documents 130089 \
  --baseline-comments 268870 --baseline-asks 13293
{ ((RC != 0)) && grep -qF "copy: Service postgres's run label ('') and the lock dispatch-loadtest-lock's run id ('$run') in $ns must each be a run id" "$tmp/out"; } ||
  fail "copy went on with a Service that carries no run label (exit $RC): $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "a copy refused for the Service's missing run label ran a target guard"
FAKE_PG_SERVICE_RUN=lt-another-run FAKE_GUARD=broker run_cluster copy --namespace "$ns" --private-projects none \
  --baseline-documents 130089 --baseline-comments 268870 --baseline-asks 13293
((RC != 0)) || fail "copy went on past a guard that refused: $(cat "$tmp/out")"
grep -qF -- '-service-run lt-another-run -lock-run '"$run" "$fake/guard-runs" ||
  fail "copy's guard was not handed the Service's own run label where it differs from the lock's: $(cat "$fake/guard-runs" 2>/dev/null)"
rm -f "$fake/guard-runs"
run_cluster copy --namespace "$ns" --private-projects none --baseline-documents 130089 --baseline-comments 268870 \
  --baseline-asks 13293 --mix "$tmp/no-such-mix.json"
{ ((RC != 0)) && grep -qF -- "copy: --mix '$tmp/no-such-mix.json' is not a file" "$tmp/out" && [ ! -s "$fake/guard-runs" ]; } ||
  fail "copy took a --mix that is not a file, or ran its guard first: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster copy --namespace "$ns" --private-projects none --baseline-documents 130089 --baseline-comments 268870 \
  --baseline-asks 13293 --mix "$replay_mix_file"
((RC == 0)) || fail "copy on the pod exited $RC: $(cat "$tmp/out")"
grep -qE "/work/loadgen copy -target incluster .* -copy-id $run -write-targets-from $(jq -r .source.from "$replay_mix_file") -write-targets-to $(jq -r .source.to "$replay_mix_file")( |$)" "$fake/runner-starts" ||
  fail "copy --mix did not give the multiply the mix's named day as its write-target window, as tenfold's copy does: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
listener_up_before_dispatch "$from" ||
  fail "copy of a restored dump did not scale the listener the restore stopped back to 1 and read ENVOY_NOTIFICATIONS before it scaled a Dispatch up (kubectl.log: $(listener_lines "$from"))"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF 'copy -check-target -target incluster -dsn-file "$f" -namespace loadtest-test -service-run '"$run"' -lock-run '"$run" "$fake/guard-runs" ||
  fail "copy's guard on the pod is not -target incluster in the run's namespace with the Service's and the lock's run read from Kubernetes: $(cat "$fake/guard-runs")"
grep -qE "/work/loadgen copy -target incluster .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -max-multiple 7 -private-projects none -out /work/copy -copy-id $run( |$)" "$fake/runner-starts" ||
  fail "the multiply on the pod does not choose its multiple from the three counts within the claim's multiple: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
! grep -qE -- '-recovery-point|-build-start' "$fake/runner-starts" || fail "a call on a restored dump carries -recovery-point or -build-start"
[ "$(jq -r '"\(.copy.snapshot) \(.copy.build_start) \(.copy.multiple)"' "$run_dir/state.json")" = "null null 0" ] ||
  fail "state.json does not record a chosen multiple on the restored dump: $(jq -c .copy "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the copy on the pod exited $RC: $(cat "$tmp/out")"
pass "copy on the copy's Postgres pod reads the restored dump's snapshot and build start (refusing --recovery-point and --build-start), guards -target incluster with Service postgres's run label and the lock's run id as kubectl reads them (stopping before the guard where the Service carries none), and chooses its multiple from the three counts of 2026-12-01 within the multiple up sized the claim for; it starts the listener the restore stopped, and reads ENVOY_NOTIFICATIONS, before it starts a Dispatch"
}


replay_mix_setup() {
  reset_fake
  # shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
  export FAKE_FAST_SLEEP=$replay_fast_sleep
  export LOADTEST_CLUSTER_ROOT=$1
  export "${dsn_sentinel_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${@:2}"
  ((RC == 0)) || fail "replay-mix setup: up --database cloudsql exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  base=$(wc -l <"$fake/kubectl.log")
}

rline() { awk -v b="$base" -v p="$1" 'NR > b && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }
rline2() { awk -v b="$base" -v p="$1" -v q="$2" 'NR > b && index($0, p) && index($0, q) { print NR; exit }' "$fake/kubectl.log"; }
image_digest_of() { printf '%s' "https://ghcr.io/v2/cybermonklabs/legion/envoy/manifests/$1" | sha256sum | cut -c1-64; }
jobs_created() {
  paste -d' ' <(awk '$1 == "create" { print $2, $3 }' "$fake/job-events.log" 2>/dev/null) \
    <(awk '/^---$/ { print (img == "" ? "-" : img); img = ""; next } $1 == "image:" && img == "" { img = $2 }' "$fake/jobs.yaml" 2>/dev/null) |
    awk -v n="$1" -v a="$2" '$1 == n && $2 > a { print $2, $3 }'
}

part_tree_fill_refusals() {
local cmd bad flag why problems=""
for cmd in replay-mix tenfold; do
  for bad in 90 1x '5 m' 1h-2m m 4s; do
    flag=tree-fill-wait why="is not a Go duration"
    [ "$bad" != 4s ] || flag=goroutine-interval why="is not a whole number of s, m or h of at least 5s"
    reset_fake
    export LOADTEST_CLUSTER_ROOT=$tmp/root-tree-fill-refusals
    rm -rf -- "$LOADTEST_CLUSTER_ROOT"
    if [ "$cmd" = replay-mix ]; then
      run_cluster replay-mix --namespace "$ns" refused --mix "$replay_mix_file" "${embed_args[@]}" \
        --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m "--$flag" "$bad"
    else
      run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --mix "$replay_mix_file" "${embed_args[@]}" \
        --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m "--$flag" "$bad"
    fi
    { ((RC != 0)) && grep -qF -- "$cmd: --$flag '$bad' $why" "$tmp/out" &&
      [ ! -s "$fake/kubectl.log" ] && [ ! -s "$fake/runner-starts" ]; } ||
      problems+="$cmd --$flag '$bad' was not refused by name before any kubectl or runner call: exit $RC: $(tail -n 2 "$tmp/out")"$'\n'
  done
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
pass "replay-mix and tenfold refuse a --tree-fill-wait that is no Go duration and a --goroutine-interval below 5s, by name, before any kubectl or runner call"
}

part_tree_fill_wait() {
local rec pod pods
replay_mix_setup "$tmp/root-tree-fill"
pods=$(jq -r '.items[].metadata.name' "$fake/pods.role.dispatch.json")
[ -n "$pods" ] || fail "the fake lists no Dispatch pod whose log the wait reads"

run_cluster replay-mix --namespace "$ns" done1 --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix on a copy whose display tree fill is done exited $RC: $(tail -n 5 "$tmp/out")"
rec=$run_dir/steps/done1/tree-fill-wait.json
{ [ "$(jq -c '[.ended, .waited_seconds <= 1, .version, .rows_left]' "$rec")" = '["finished",true,10,0]' ] &&
  [ "$(wc -l <"$fake/tree-fill-reads")" = 1 ] && cmp -s "$rec" "$fake/runner/work/steps/done1/tree-fill-wait.json" &&
  [ "$(jq -c .tree_fill_waits.done1 "$run_dir/state.json")" = "$(jq -c . "$rec")" ]; } ||
  fail "on a copy whose fill is done the wait did not return at its first read, recorded in the step, the runner's step and state.json (record $(cat "$rec" 2>&1), $(wc -l <"$fake/tree-fill-reads") reads, state $(jq -c .tree_fill_waits "$run_dir/state.json"))"
tree_read_at=$(grep -n '/work/loadgen tree-fill' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
legion_at=$(grep -n 'stub-legion-done1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
[ -n "$tree_read_at" ] && [ -n "$legion_at" ] && ((tree_read_at < legion_at)) ||
  fail "the wait did not read the fill before the Legion stand-in started (kubectl.log lines ${tree_read_at:-none}, ${legion_at:-none})"
pass "replay-mix on a copy whose display tree fill is done reads loadgen tree-fill once, before the Legion stand-in, and records the wait as finished in the step, the runner's step and state.json"

rm -f -- "$fake/tree-fill-reads"
printf '%s\n' '{"version":10,"done":false}' >"$fake/tree-fill"
for pod in $pods; do
  printf '%s\n' '2027-01-15T08:59:00.000000000Z time=2027-01-15T08:59:00.000Z level=INFO msg="dispatch: display tree fill progress" version=10 rows=3000 texts=3000 batches=3 seconds=600 rows_per_second=5 rested_seconds=1 rows_left=6000 left_seconds=1200' >"$fake/podlog.$pod"
done
FAKE_COPY_READY_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ) FAKE_TREE_FILL_LINE_AT=3 run_cluster replay-mix --namespace "$ns" line1 --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix whose fill finishes during the wait exited $RC: $(tail -n 5 "$tmp/out")"
rec=$run_dir/steps/line1/tree-fill-wait.json
{ [ "$(jq -c '[.ended, .rows_left, .version, (.bound_seconds | . >= 82440 and . <= 82740)]' "$rec")" = '["finished",0,10,true]' ] &&
  [ "$(wc -l <"$fake/tree-fill-reads")" = 3 ] && [ "$(grep -c 'has 6000 rows left at 5 rows/s' "$tmp/out")" = 2 ]; } ||
  fail "the wait did not poll until the fill's finished line appeared in the Dispatch pods' logs at the third read, logging the rows left and rate before it, under the default bound of the copy's ready time + 24 h - 1m - 3600 s (record $(cat "$rec" 2>&1), $(wc -l <"$fake/tree-fill-reads") reads, $(grep -c 'rows left at' "$tmp/out") progress notes)"
pass "the wait polls every 30 s, logging the fill's rows left and rate from its progress line, until the fill's finished line appears in a Dispatch pod's log, under a default bound of the copy's ready_at + 24 h - --duration - 1 h"

rm -f -- "$fake/tree-fill-reads"
for pod in $pods; do
  printf '%s\n' '2027-01-15T08:59:00.000000000Z time=2027-01-15T08:59:00.000Z level=INFO msg="dispatch: display tree fill progress" version=10 rows=3000 texts=3000 batches=3 seconds=600 rows_per_second=5 rested_seconds=1 rows_left=4321 left_seconds=864' >"$fake/podlog.$pod"
done
run_cluster replay-mix --namespace "$ns" bound1 --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m --tree-fill-wait 0s
((RC == 0)) || fail "replay-mix whose wait reaches its bound exited $RC: $(tail -n 5 "$tmp/out")"
rec=$run_dir/steps/bound1/tree-fill-wait.json
{ [ "$(jq -c '[.ended, .bound_seconds, .rows_left]' "$rec")" = '["bound",0,4321]' ] &&
  [ "$(jq -c .tree_fill_waits.bound1.rows_left "$run_dir/state.json")" = 4321 ] &&
  cmp -s "$rec" "$fake/runner/work/steps/bound1/tree-fill-wait.json" && grep -q '^replay-mix-bound1 ' "$fake/runner-starts"; } ||
  fail "a wait that reached its bound did not record the rows left in the step, the runner's step and state.json and start the run anyway (record $(cat "$rec" 2>&1), state $(jq -c .tree_fill_waits.bound1 "$run_dir/state.json"))"

rm -f -- "$fake/tree-fill-reads"
FAKE_COPY_READY_AT=$(date -u -d "@$(($(date +%s) - 86400 + 60 + 270 + 3600 - 120))" +%Y-%m-%dT%H:%M:%SZ) run_cluster replay-mix --namespace "$ns" spent1 --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m --warmup 5m
((RC == 0)) || fail "replay-mix on a copy whose 24 hours are spent exited $RC: $(tail -n 5 "$tmp/out")"
[ "$(jq -c '[.ended, .bound_seconds, .rows_left]' "$run_dir/steps/spent1/tree-fill-wait.json")" = '["bound",0,4321]' ] ||
  fail "on a copy whose ready time + 24 h - --duration - the 270 s that --warmup 5m adds - 1 h has passed, the wait did not start the run at once with the rows left: $(cat "$run_dir/steps/spent1/tree-fill-wait.json" 2>&1)"
pass "at its bound (--tree-fill-wait, or a default the copy's 24 hours have spent) the wait starts the run anyway and records the fill's rows left in the step, the runner's step and state.json"
}

part_replay_mix() {
local bad flags cmd job problems="" case_hour case_duration case_flags expected f schedule_bad=$tmp/schedule-bad
local peak_file=$tmp/production-peak.json peak_bad=$tmp/production-peak-bad.json
mkdir -p "$schedule_bad"
printf '%s\n' '{"schema":1,"busiest":{"hour":"2026-11-30T15:00:00Z","requests":1038600,"per_second":288.5},"sessions":{"peak":1650,"mean":1200}}' >"$peak_file"
printf '%s\n' '{"schema":1,"busiest":{"hour":"2026-11-30T15:00:00Z","requests":1038600},"sessions":{"peak":1650}}' >"$peak_bad"
printf '{not json\n' >"$schedule_bad/not-json.json"
for f in 'schema-2|.schema = 2' 'counts-1|.counts = [1]' 'factors-1|.factors = [1]' 'total-0|.total = 0'; do
  jq "${f#*|}" "$replay_schedule_file" >"$schedule_bad/${f%%|*}.json"
done
export LOADTEST_CLUSTER_ROOT=$tmp/root-schedule-refusals
for cmd in replay-mix tenfold; do
  for bad in \
    "peak|1m|--schedule $tmp/no-schedule.json|--schedule '$tmp/no-schedule.json' is not a file" \
    "peak|1m|--plan $tmp/no-plan.json|--plan '$tmp/no-plan.json' is not a file" \
    "peak|1m|--schedule $schedule_bad/not-json.json|--schedule '$schedule_bad/not-json.json' needs schema 1" \
    "peak|1m|--schedule $schedule_bad/schema-2.json|--schedule '$schedule_bad/schema-2.json' needs schema 1" \
    "peak|1m|--schedule $schedule_bad/counts-1.json|--schedule '$schedule_bad/counts-1.json' needs schema 1" \
    "peak|1m|--schedule $schedule_bad/factors-1.json|--schedule '$schedule_bad/factors-1.json' needs schema 1" \
    "peak|1m|--schedule $schedule_bad/total-0.json|--schedule '$schedule_bad/total-0.json' needs schema 1" \
    "peak|1m|--schedule-start-minute 0|--schedule-start-minute needs --schedule" \
    "peak|1m|--schedule $replay_schedule_file --schedule-start-minute 60|--schedule-start-minute '60' is not an integer from 0 to 59" \
    "peak|1m|--schedule $replay_schedule_file --schedule-start-minute 1.5|--schedule-start-minute '1.5' is not an integer from 0 to 59" \
    "peak|1m|--schedule $replay_schedule_file --schedule-start-minute -1|--schedule-start-minute '-1' is not an integer from 0 to 59" \
    "peak|61s|--schedule $replay_schedule_file --schedule-start-minute 59|--duration '61s' from --schedule-start-minute 59 crosses the end of --schedule '$replay_schedule_file' at source minute 60" \
    "day|1m|--schedule $replay_schedule_file|--mix-hour day cannot be used with --schedule" \
    "peak|1m|--warmup 0s|--warmup '0s' is not a whole number of s, m or h above 0 and at most 30m" \
    "peak|1m|--warmup 31m|--warmup '31m' is not a whole number of s, m or h above 0 and at most 30m" \
    "peak|1m|--warmup 1801s|--warmup '1801s' is not a whole number of s, m or h above 0 and at most 30m" \
    "peak|1m|--warmup 5|--warmup '5' is not a whole number of s, m or h above 0 and at most 30m" \
    "peak|1m|--production-peak $tmp/no-production-peak.json|--production-peak '$tmp/no-production-peak.json' is not a readable file" \
    "peak|1m|--production-peak $peak_bad|--production-peak '$peak_bad' is not loadgen production-peak's file" \
    "21|1m|--schedule $replay_schedule_file|--mix-hour 21 differs from --schedule '$replay_schedule_file' hour 22"; do
    IFS='|' read -r case_hour case_duration case_flags expected <<<"$bad"
    reset_fake
    rm -rf -- "$LOADTEST_CLUSTER_ROOT"
    read -r -a flags <<<"$case_flags"
    if [ "$cmd" = replay-mix ]; then
      run_cluster replay-mix --namespace "$ns" refused --mix "$replay_mix_file" "${embed_args[@]}" \
        --rate-multiple 1 --session-multiple 1 --mix-hour "$case_hour" --duration "$case_duration" "${flags[@]}"
    else
      run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --mix "$replay_mix_file" "${embed_args[@]}" \
        --rate-multiple 1 --session-multiple 1 --mix-hour "$case_hour" --duration "$case_duration" "${flags[@]}"
    fi
    { ((RC != 0)) && grep -qF -- "$cmd: $expected" "$tmp/out" && [ ! -s "$fake/kubectl.log" ] &&
      [ ! -s "$fake/runner-starts" ] && [ ! -e "$LOADTEST_CLUSTER_ROOT" ]; } ||
      problems+="$cmd with $case_flags at --mix-hour $case_hour --duration $case_duration was not refused with '$expected' before any kubectl or runner call: exit $RC: $(tail -n 3 "$tmp/out")"$'\n'
  done
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
local mix rate sess wanted other_schedule=$tmp/schedule-other.json schema_3=$tmp/mix-schema-3.json no_schedule=$tmp/mix-agents-no-schedule.json
local s="--schedule $replay_schedule_file" phase="--background-multiple 2 --phase-duration 5m --embed-pending 1500" schedule_sha256
schedule_sha256=$(jq -r .agents.schedule_sha256 "$agents_mix_file")
jq '.counts[0] = 2 | .total = 61' "$replay_schedule_file" >"$other_schedule"
jq '.schema = 3' "$replay_mix_file" >"$schema_3"
jq 'del(.agents.schedule_sha256)' "$agents_mix_file" >"$no_schedule"
for cmd in replay-mix tenfold; do
  for bad in \
    "$agents_mix_file|1|12.5|peak|$s|--rate-multiple|12.5" \
    "$agents_mix_file|12.5|12|peak|$s|--session-multiple|12.5" \
    "$agents_mix_file|12.5|12.5|peak|$s --registered-session-multiple 1|--registered-session-multiple|1" \
    "$agents_mix_file|12.5|12.5|peak||--schedule|$schedule_sha256" \
    "$agents_mix_file|12.5|12.5|peak|--schedule $other_schedule|--schedule|$schedule_sha256" \
    "$no_schedule|12.5|12.5|21||--mix-hour|22" \
    "$after_mix_file|11|11|peak|$s|--schedule|its hour's mean rate" \
    "$after_mix_file|12.5|11|peak||--rate-multiple|11" \
    "$schema_3|1|1|peak||--mix|schema 3" \
    "$replay_mix_file|1|1|peak|--share 0.5|--share|schema 1" \
    "$agents_mix_file|12.5|12.5|peak|$s --share 0|--share|'0'" \
    "$agents_mix_file|12.5|12.5|peak|$s --share 1.01|--share|'1.01'" \
    "$agents_mix_file|12.5|12.5|peak|$s --share half|--share|'half'" \
    "$replay_mix_file|1|1|peak|$phase --phase-mix $replay_mix_file|--phase-mix|schema 1" \
    "$agents_mix_file|12.5|12.5|peak|$s --phase-mix $replay_mix_file|--phase-mix|--background-multiple" \
    "$agents_mix_file|12.5|12.5|peak|$s $phase|--phase-mix|--background-multiple" \
    "$agents_mix_file|12.5|12.5|peak|$s $phase --phase-mix $tmp/no-phase-mix.json|--phase-mix|$tmp/no-phase-mix.json" \
    "$agents_mix_file|12.5|12.5|peak|$s $phase --phase-mix $agents_mix_file|--phase-mix|schema 2"; do
    IFS='|' read -r mix rate sess case_hour case_flags expected wanted <<<"$bad"
    reset_fake
    rm -rf -- "$LOADTEST_CLUSTER_ROOT"
    read -r -a flags <<<"$case_flags"
    flags+=(--mix "$mix" "${embed_args[@]}" --rate-multiple "$rate" --session-multiple "$sess" --mix-hour "$case_hour" --duration 1m)
    if [ "$cmd" = replay-mix ]; then
      run_cluster replay-mix --namespace "$ns" refused "${flags[@]}"
    else
      run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
    fi
    { ((RC != 0)) && grep -F -- "$cmd: $expected " "$tmp/out" | grep -qF -- "$wanted" && [ ! -s "$fake/kubectl.log" ] &&
      [ ! -s "$fake/runner-starts" ] && [ ! -e "$LOADTEST_CLUSTER_ROOT" ]; } ||
      problems+="$cmd --mix ${mix##*/} --rate-multiple $rate --session-multiple $sess --mix-hour $case_hour $case_flags was not refused naming $expected and $wanted before any kubectl or runner call: exit $RC: $(tail -n 3 "$tmp/out")"$'\n'
  done
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
pass "replay-mix and tenfold refuse, before any kubectl or runner call and naming the flag and what it needs, a multiple other than a schema 2 mix's own, a registered multiple beside it, no schedule or another than its own, a schedule beside a mix that names none, another hour than its own, a mix of schema 3, a --share beside a capture or outside 0 to 1, and a --phase-mix that is missing, beside a capture, without the phase or no capture"
pass "replay-mix and tenfold refuse, before any kubectl or runner call, a missing or malformed --schedule, a start minute without one or outside 0 to 59, a window past the hour's end, --mix-hour day, a numeric --mix-hour other than the schedule's, a --warmup of 0, past 30m or with no unit, a missing --plan, and a missing --production-peak or one with no busiest hour's rate"
replay_mix_setup "$tmp/root-replay-mix"
mkdir -p "$tmp/mix-mount/..data"
cp "$replay_mix_file" "$tmp/mix-mount/..data/${replay_mix_file##*/}"
ln -sfn "..data/${replay_mix_file##*/}" "$tmp/mix-mount/${replay_mix_file##*/}"
run_cluster probe-visibility --namespace "$ns" private
((RC == 0)) || fail "probe-visibility private before replay-mix --probe exited $RC: $(cat "$tmp/out")"
LOADTEST_CLUSTER_COMMIT=cccccccccccccccccccccccccccccccccccccccc run_cluster replay-mix --namespace "$ns" smoke --mix "$tmp/mix-mount/${replay_mix_file##*/}" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --registered-session-multiple 0.1 --mix-hour peak --duration 2m --probe both --production-peak "$peak_file"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
runner_mix=$fake/runner/work/steps/smoke/${replay_mix_file##*/}
if ! { [ -f "$runner_mix" ] && [ ! -L "$runner_mix" ] && cmp -s "$runner_mix" "$replay_mix_file"; }; then
  fail "replay-mix put the mix into the runner as $(ls -l "$runner_mix" 2>&1), not as the file its ConfigMap link names"
fi
cmp -s "$fake/runner/work/steps/smoke/production-peak.json" "$peak_file" ||
  fail "replay-mix did not put --production-peak's file into the step as production-peak.json: $(ls -l "$fake/runner/work/steps/smoke/production-peak.json" 2>&1)"
grep -q 'name: DISPATCH_FINAL_METRICS_LOG' "$fake/applied.yaml" || fail "the copy's Dispatch does not carry DISPATCH_FINAL_METRICS_LOG"
grep -q 'name: dispatch-pods' "$fake/applied.yaml" || fail "replay-mix did not apply the headless Service dispatch-pods"
grep -q -- 'logs dispatch-5d9c -c envoy-dispatch -f' "$fake/kubectl.log" || fail "replay-mix did not follow the Dispatch pod's log"
for v in "$run_dir/steps/smoke" "$fake/runner/work/steps/smoke"; do
  gzip -dc -- "$v/final-metrics-dispatch-5d9c.log" | grep -qxF 'time=2026-12-22T10:00:00Z level=INFO msg="outbox: published 12"' ||
    fail "replay-mix kept no gzip copy of the Dispatch pod's log as the pod wrote it in $v"
done
svc=$(rline 'apply'); scrape=$(rline 'scrape-processes'); pgstart=$(rline 'pg-statements')
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-smoke 'kill -TERM'); scrapestop=$(rline2 scrape-smoke 'kill -TERM')
scale0=$(rline 'scale deployment dispatch --replicas 0'); judge=$(rline 'loadgen judge-input'); jobfiles=$(rline 'job-files')
for v in svc scrape pgstart run_at pgstop scrapestop scale0 judge jobfiles; do
  [ -n "${!v}" ] || fail "replay-mix made no $v call:"$'\n'"$(tail -n +"$((base + 1))" "$fake/kubectl.log")"
done
((svc < scrape && scrape < pgstart && pgstart < run_at)) ||
  fail "replay-mix start order wrong (service $svc, sampler $scrape, pg-statements $pgstart, run $run_at)"
((run_at < pgstop && pgstop < scrapestop && scrapestop < scale0)) ||
  fail "replay-mix did not SIGTERM pg-statements at the window's end before the drain and the final lines (run $run_at, pgstop $pgstop, scrapestop $scrapestop, scale0 $scale0)"
((scale0 < judge && judge < jobfiles)) ||
  fail "replay-mix did not run judge-input then job-files after the final lines (scale0 $scale0, judge $judge, jobfiles $jobfiles)"
grep -q '^pg-smoke .*/work/loadgen pg-statements -step /work/steps/smoke -meta /work/steps/smoke/meta.json -pg-file ' "$fake/runner-starts" ||
  fail "replay-mix's statements reader does not wait for window_start in meta.json: $(grep '^pg-smoke ' "$fake/runner-starts")"
pgstart=$(grep '^pg-smoke ' "$fake/runner-starts")
{ [[ $pgstart != *" -reading "* ]] && [ -z "$(rline 'cat /work/logs/pg-smoke.rc')" ] && [ ! -e "$fake/runner/work/steps/smoke/db-readings" ]; } ||
  fail "replay-mix with no --db-reading gave pg-statements a -reading, made db-readings/ or waited for pg-statements: $pgstart"
bus=$(rline 'stream info ENVOY_NOTIFICATIONS --json')
{ [ -n "$bus" ] && ((bus < run_at)); } || fail "replay-mix did not read its bus stream's info before the run (kubectl.log lines ${bus:-none}, run $run_at)"
jq -e '.config.name == "ENVOY_NOTIFICATIONS" and .config.allow_atomic == true and .config.metadata["dispatch.stream-generation"] == "9" and (.config | has("allow_batched") | not) and (has("allow_batched_set_by_setup") | not)' "$run_dir/steps/smoke/bus-stream.json" >/dev/null ||
  fail "replay-mix wrote no bus-stream.json of the stream's info as made, with no allow_batched and no mark of the run's setup: $(cat "$run_dir/steps/smoke/bus-stream.json" 2>/dev/null)"
! grep -q 'stream edit ENVOY_NOTIFICATIONS' "$fake/kubectl.log" || fail "a run without --bus-allow-batched edited ENVOY_NOTIFICATIONS"
cmp -s "$run_dir/steps/smoke/bus-stream.json" "$fake/runner/work/steps/smoke/bus-stream.json" || fail "replay-mix did not put bus-stream.json into the runner's step directory"
grep '^replay-mix-smoke ' "$fake/runner-starts" | grep -qF -- ',stand_ins,bus_stream,ci_lane,outbox ' || fail "replay-mix's run does not declare the bus_stream and outbox parts: $(grep '^replay-mix-smoke ' "$fake/runner-starts")"
grep -qE 'job-files .*bus-stream.json' "$fake/kubectl.log" || fail "job-files did not ship bus-stream.json"
start=$(grep '^replay-mix-smoke ' "$fake/runner-starts") || fail "replay-mix started no loadgen run in the runner"
for want in "run -source mix" "-events 0 " "-requests 0 " "-mix /work/steps/smoke/mix-2026-11-30.json" \
  "-copy /work/copy/copy.json" "-mix-hour peak" "-rate-multiple 10" "-session-multiple 1 -registered-session-multiple 0.1 -duration 2m -warmup 30s " \
  "-probe both" "-pg-file /work/secrets/replay-mix-smoke."; do
  [[ $start == *"$want"* ]] || fail "replay-mix's run is missing '$want': $start"
done
[[ $start != *" -dispatch-pods "* ]] || fail "a run of one Dispatch Deployment names a Service of several pods: $start"
[[ $start == *" -build-commit $commit_ok "* && $start == *" -harness-commit cccccccccccccccccccccccccccccccccccccccc "* ]] ||
  fail "replay-mix did not keep the harness image's revision separate from the measured server: $start"
grep -q 'mix-credentials.*-target cloudsql.*-pg-file.*-copy /work/copy/copy.json' "$fake/mix-credentials-runs" ||
  fail "replay credentials were not minted against the guarded copy"
for want in -personal-token-file -service-token-file -broker-token-file -broker-key-file -daemon-broker-tokens-file; do
  [[ $start == *" $want /work/secrets/mix-smoke."* ]] || fail "the replay lacks $want from its private minted directory"
done
grep '^stub-broker ' "$fake/runner-starts" | grep -q -- '-introspections /work/secrets/mix-smoke.' ||
  fail "the broker was not restarted with the replay introspections"
{ [ ! -e "$fake/delivery-settings-runs" ] && [[ $start != *-merge-settings* ]]; } ||
  fail "replay-mix with no --merges-per-day ran loadgen delivery-settings, or its run reads a record of it: $(cat "$fake/delivery-settings-runs" 2>/dev/null)"
grep -q 'loadtest-file' "$tmp/out" || fail "replay-mix did not write framed step files to the Job's log (loadtest-file lines)"
jq -e --arg c "$commit_ok" --slurpfile s "$run_dir/state.json" '$s[0].images as $i | $i.dispatch != $i.listener
    and . == {($c): $i.dispatch, listener: $i.listener, "dispatch-listener": $i.dispatch, nats: $i.nats}' "$run_dir/steps/smoke/images.json" >/dev/null ||
  fail "replay-mix did not write images.json mapping the build commit, the two listeners and the hub to their images: $(cat "$run_dir/steps/smoke/images.json" 2>/dev/null)"
grep -q '/work/loadgen fleet-peers' "$fake/kubectl.log" || fail "replay-mix did not run loadgen fleet-peers"
grep -q -- '-out /work/steps/smoke/fleet.json' "$fake/kubectl.log" || fail "fleet-peers did not write fleet.json"
grep -qE 'job-files .*fleet.json' "$fake/kubectl.log" || fail "job-files did not ship fleet.json"
grep -qE 'job-files .*effects-faults.json' "$fake/kubectl.log" || fail "job-files did not ship effects-faults.json"
for want in "${replay_mix_file##*/}" envoy-processes-window.jsonl.gz; do
  grep '^smoke ' "$fake/job-files-names" | tr ' ' '\n' | grep -xF -- "$want" >/dev/null || fail "job-files did not ship $want: $(grep '^smoke ' "$fake/job-files-names")"
done
grep -q -- "-targets dispatch-pods.$ns.svc:8766 " "$fake/runner-starts" || fail "the per-process sampler does not scrape port 8766: $(grep scrape-processes "$fake/runner-starts")"
[ ! -s "$fake/pod-cpu.log" ] || fail "replay-mix on a database outside the pod ran loadgen pod-cpu: $(cat "$fake/pod-cpu.log")"
{ [ ! -e "$run_dir/steps/smoke/postgres.log" ] && [ ! -e "$run_dir/steps/smoke/postgres-window.json" ] && [ -z "$(rline ' pg-log-end /private-log/')" ]; } ||
  fail "replay-mix on a database outside the pod read a postgres-0 log into postgres.log, or wrote its span"
for badhour in 24 29; do
  run_cluster replay-mix --namespace "$ns" "badhour$badhour" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour "$badhour" --duration 1m
  { ((RC != 0)) && grep -qF "not day, peak or a UTC hour (00 to 23)" "$tmp/out"; } ||
    fail "replay-mix accepted --mix-hour $badhour (only 00-23 are hours): $(cat "$tmp/out")"
done
for bad in "--merges-per-day lots|--merges-per-day 'lots' is not a number above 0" \
  "--registered-session-multiple none|--registered-session-multiple 'none' is not a number above 0" \
  "--registered-session-multiple 1.5|--registered-session-multiple '1.5' is above --session-multiple '1'" \
  "--merge-views 20|--merge-views belongs to --merges-per-day" \
  "--merges-per-day 1450|--merges-per-day merges the open heads the GitHub fake's run seeded"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" merges --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}: $(cat "$tmp/out")"
done
[ ! -d "$run_dir/steps/merges" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix exited $RC: $(cat "$tmp/out")"
replay_mix_setup "$tmp/root-replay-schedule" --layout split --api-replicas 2 --github-fake sample \
  --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})" \
  --merge-window-no-record "the test's merge window worker has no record of the day"
split_pods
export FAKE_FAST_SLEEP="$FAKE_FAST_SLEEP 1 10"
mkdir -p "$tmp/schedule-mount/..data"
cp "$replay_schedule_file" "$tmp/schedule-mount/..data/${replay_schedule_file##*/}"
ln -s "..data/${replay_schedule_file##*/}" "$tmp/schedule-mount/${replay_schedule_file##*/}"
local mounted_schedule=$tmp/schedule-mount/${replay_schedule_file##*/}
export FAKE_LOADGEN_FAIL=replay-plan
run_cluster replay-mix --namespace "$ns" shaped --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --registered-session-multiple 0.1 --mix-hour 22 --duration 1m --schedule "$mounted_schedule" --schedule-start-minute 59 \
  --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the shaped run sends no delivery"
unset FAKE_LOADGEN_FAIL
{ ((RC != 0)) && grep -qF -- "replay-mix: loadgen replay-plan -source mix refused --schedule '$mounted_schedule' with the copy's record $run_dir/tmp/replay-mix-shaped-copy.json; nothing was started: fake loadgen: replay-plan failed" "$tmp/out"; } ||
  fail "replay-mix went on past loadgen replay-plan's refusal of its schedule: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ -z "$(rline "-n $ns apply ")" ] && [ -z "$(rline "-n $ns create ")" ] && [ ! -e "$run_dir/steps/shaped" ] &&
  ! grep -qE '^[^ ]*shaped ' "$fake/runner-starts" 2>/dev/null; } ||
  fail "replay-mix applied, created or started something before loadgen replay-plan refused its schedule"
local other_plan=$tmp/plan-other-share.json
echo '{"share": 0.25}' >"$other_plan"
for bad in "|--plan '$other_plan'" \
  "--schedule $mounted_schedule --schedule-start-minute 59|--schedule '$mounted_schedule' and --plan '$other_plan'"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" shaped --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 10 --session-multiple 1 --mix-hour 22 --duration 1m ${flags[@]+"${flags[@]}"} --plan "$other_plan" \
    --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the shaped run sends no delivery"
  { ((RC != 0)) && grep -qF -- "replay-mix: loadgen replay-plan -source mix refused ${bad#*|} with the copy's record $run_dir/tmp/replay-mix-shaped-copy.json; nothing was started: fake loadgen: -plan $other_plan is of another share than 1" "$tmp/out"; } ||
    fail "replay-mix ${bad%%|*} went on with a --plan of another load: exit $RC: $(tail -n 3 "$tmp/out")"
  { [ -z "$(rline "-n $ns apply ")" ] && [ -z "$(rline "-n $ns create ")" ] && [ ! -e "$run_dir/steps/shaped" ] && [ ! -e "$fake/runner/work/steps/shaped" ] &&
    ! grep -qE '^[^ ]*shaped ' "$fake/runner-starts" 2>/dev/null; } ||
    fail "replay-mix ${bad%%|*} applied, created, wrote or started something before loadgen replay-plan refused its --plan"
done
run_cluster replay-mix --namespace "$ns" shaped --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --registered-session-multiple 0.1 --mix-hour 22 --duration 1m \
  --schedule "$mounted_schedule" --schedule-start-minute 59 \
  --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the shaped run sends no delivery"
((RC == 0)) || fail "scheduled replay-mix exited $RC: $(cat "$tmp/out")"
local schedule_path=/work/steps/shaped/schedule/${replay_schedule_file##*/} measured phase
local schedule_flags start_flags rest
measured=$(grep '^replay-mix-shaped ' "$fake/runner-starts") || fail "the scheduled measured run never started"
phase=$(grep '^phase-shaped ' "$fake/runner-starts") || fail "the scheduled replay ran no pre-window invocation"
problems=""
[[ $measured == *" -schedule $schedule_path "* ]] ||
  problems+="the measured run lacks its schedule path: $measured"$'\n'
[[ $measured == *" -schedule-start-minute 59 "* ]] ||
  problems+="the measured run lacks its start minute: $measured"$'\n'
rest=${measured//" -schedule "/}
schedule_flags=$(((${#measured} - ${#rest}) / 11))
rest=${measured//" -schedule-start-minute "/}
start_flags=$(((${#measured} - ${#rest}) / 24))
((schedule_flags == 1 && start_flags == 1)) ||
  problems+="the measured run carries -schedule $schedule_flags times and -schedule-start-minute $start_flags times, not once each: $measured"$'\n'
{ [ -f "$fake/runner$schedule_path" ] && [ ! -L "$fake/runner$schedule_path" ] &&
  cmp -s "$replay_schedule_file" "$fake/runner$schedule_path"; } ||
  problems+="the runner's schedule is not an ordinary file with the declared bytes"$'\n'
[[ $phase != *" -schedule "* && $phase != *" -schedule-start-minute "* ]] ||
  problems+="the pre-window invocation was shaped: $phase"$'\n'
! grep -q '^schedule-check ' "$fake/loadgen.log" ||
  problems+="replay-mix ran loadgen schedule-check as well as replay-plan, checking its schedule twice: $(grep '^schedule-check' "$fake/loadgen.log")"$'\n'
[ "$(grep -cxF -- "replay-plan -source mix -schedule $mounted_schedule -schedule-start-minute 59 -duration 1m -mix $replay_mix_file -mix-hour 22 -copy $run_dir/tmp/replay-mix-shaped-copy.json -rate-multiple 10 -session-multiple 1 -registered-session-multiple 0.1" "$fake/loadgen.log")" = 2 ] ||
  problems+="loadgen replay-plan did not check the run's schedule against the copy's record once a run: $(grep '^replay-plan' "$fake/loadgen.log")"$'\n'
[ -z "$problems" ] || fail "${problems%$'\n'}"
for bad in first second; do
  local bad_changes=("$mix_add_one" "$mix_add_two")
  [ "$bad" != first ] || bad_changes[0]='add malformed'
  [ "$bad" != second ] || bad_changes[1]='add malformed'
  run_cluster replay-mix --namespace "$ns" bad-changes --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 1m \
    --mix-change "${bad_changes[0]}" --mix-change "${bad_changes[1]}"
  { ((RC != 0)) && grep -qF -- "--mix-change 'add malformed' is not" "$tmp/out" && [ ! -e "$run_dir/steps/bad-changes" ]; } ||
    fail "replay-mix did not validate the $bad of two mix changes before starting: exit $RC: $(tail -n 3 "$tmp/out")"
done
cp -- "$replay_mix_file" "$tmp/saved day.json"
run_cluster replay-mix --namespace "$ns" two-changes --mix "$tmp/saved day.json" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 1m --schedule "$mounted_schedule" \
  --mix-change "$mix_add_one" --mix-change "$mix_add_two"
((RC == 0)) || fail "replay-mix with two mix additions exited $RC: $(tail -n 5 "$tmp/out")"
mix_changes_in_argv "$fake/plan-argv.jsonl" "$run_dir/tmp/replay-mix-two-changes-copy.json" ||
  fail "replay-plan did not receive both mix additions as two ordered arguments"
mix_changes_in_argv "$fake/runner-argv.jsonl" replay-mix-two-changes ||
  fail "loadgen run did not receive both mix additions as two ordered arguments"
grep '^two-changes ' "$fake/job-files-names" | tr ' ' '\n' | grep -xF mix-saved-day.json >/dev/null ||
  fail "job-files did not ship the mix 'saved day.json' under a name that the judge looks for (mix-*.json): $(grep '^two-changes ' "$fake/job-files-names")"
for bad in 'add POST /api/v1/issues like POST /api/v1/issues one-project' \
  'add POST /api/v1/issues like POST /api/v1/issues one-project share=1 per-hour=3' \
  'add POST /api/v1/issues like POST /api/v1/issues one-project= per-hour=3' \
  'add GET /api/v1/issues like GET /api/v1/issues one-project per-hour=3'; do
  run_cluster replay-mix --namespace "$ns" bad-changes --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 1m --mix-change "$bad"
  { ((RC != 0)) && grep -F -- "--mix-change '$bad'" "$tmp/out" | grep -qF one-project && [ ! -e "$run_dir/steps/bad-changes" ]; } ||
    fail "replay-mix did not refuse --mix-change '$bad' before starting: exit $RC: $(tail -n 3 "$tmp/out")"
done
local one_project=('add POST /api/v1/issues like POST /api/v1/issues one-project per-hour=2570'
  'add PATCH /api/v1/issues/{key} like PATCH /api/v1/issues/{key} callers=user share=1.5 one-project=LGA')
local rates=$tmp/agents-webhook-rates.json plan_file=$tmp/agents-plan.json step=/work/steps/agents got
jq -n '{from: "2026-11-30T04:00:00Z", to: "2026-12-01T04:00:00Z", source: "a test", lines: 24,
  deliveries: [{event: "check_run", action: "completed", count: 24, hours: [range(24) | 1]}]}' >"$rates"
echo '{"share": 0.5}' >"$plan_file"
: >"$fake/plan-argv.jsonl"
! grep -q DISPATCH_ACCESS_ACCOUNTS "$fake/applied.yaml" || fail "a run whose mixes hold no membership route sets DISPATCH_ACCESS_ACCOUNTS"
run_cluster replay-mix --namespace "$ns" agents --mix "$agents_mix_file" "${embed_args[@]}" \
  --rate-multiple 12.5 --session-multiple 12.50 --mix-hour peak --duration 1m --warmup 5m --schedule "$mounted_schedule" --share 0.5 --plan "$plan_file" \
  --background-multiple 10 --phase-duration 5m --embed-pending 1500 --phase-mix "$replay_mix_file" --webhook-rates "$rates" \
  --mix-change "${one_project[0]}" --mix-change "${one_project[1]}"
((RC == 0)) || fail "replay-mix of a schema 2 mix exited $RC: $(tail -n 5 "$tmp/out")"
problems=""
for bad in "replay-mix-agents|-mix $step/${agents_mix_file##*/}|-mix-hour peak|-duration 1m -warmup 300s|-share 0.5" \
  "webhooks-agents|-mix $step/${agents_mix_file##*/}|-hour peak|-duration 3080s|-share 0.5" \
  "phase-agents|-mix $step/phase-mix/${replay_mix_file##*/}|-mix-hour 22|-duration 5m -warmup 0s|" \
  "webhooks-phase-agents|-mix $step/phase-mix/${replay_mix_file##*/}|-hour 22|-duration 5m|"; do
  IFS='|' read -r job mix case_hour case_duration wanted <<<"$bad"
  got=$(grep "^$job " "$fake/runner-starts") || problems+="$job never started"$'\n'
  { [[ $got == *" $mix "* ]] && [[ $got == *" $case_hour "* ]] && [[ $got == *" $case_duration "* ]]; } || problems+="$job lacks $mix, $case_hour or $case_duration: $got"$'\n'
  if [ -n "$wanted" ]; then
    [[ $got == *" $wanted "* ]] || problems+="$job lacks $wanted: $got"$'\n'
  else
    [[ $got != *" -share "* ]] || problems+="$job, of the phase before the window, has a -share: $got"$'\n'
  fi
done
{ [ "$(grep -E '^[^ ]*agents ' "$fake/runner-starts" | grep -F -- ' -plan ' | cut -d' ' -f1)" = replay-mix-agents ] &&
  grep '^replay-mix-agents ' "$fake/runner-starts" | grep -qF -- " -plan $step/plan/${plan_file##*/} " &&
  cmp -s "$plan_file" "$fake/runner$step/plan/${plan_file##*/}"; } ||
  problems+="the measured run alone does not get --plan's file, from the step's plan/: $(grep -F -- ' -plan ' "$fake/runner-starts"; find "$fake/runner$step" -path '*/plan/*')"$'\n'
jq -e '.sizing | .warmup_seconds == 300 and .window_seconds == 60' "$run_dir/steps/agents/hub-store.json" >/dev/null ||
  problems+="the hub's claims were not sized with the run's --warmup: $(jq -c .sizing "$run_dir/steps/agents/hub-store.json")"$'\n'
jq -se --arg m "$agents_mix_file" 'length > 0 and all((index("-share") as $i | $i != null and .[$i + 1] == "0.5") and (index("-mix") as $i | .[$i + 1] == $m))' \
  "$fake/plan-argv.jsonl" >/dev/null || problems+="loadgen replay-plan did not check the window's mix at -share 0.5: $(cat "$fake/plan-argv.jsonl")"$'\n'
for f in "$fake/plan-argv.jsonl" "$fake/runner-argv.jsonl"; do
  jq -se --args '[.[] | select(index("-share"))] | any(. as $a | [range(0; length - 1) | select($a[.] == "-mix-change") | $a[. + 1]] == $ARGS.positional)' "${one_project[@]}" <"$f" >/dev/null ||
    problems+="${f##*/} holds no loadgen call with the two one-project changes in order"$'\n'
done
got=$(grep '^replay-mix-agents ' "$fake/runner-starts") || got=""
[[ $got == *" -roster-sessions $step/roster-sessions.json "* && $got != *" -registered-session-multiple "* ]] ||
  problems+="the measured run lacks the shared sessions of a load that registers fewer than it plans, or states a multiple of them: $got"$'\n'
got=$(grep '^phase-agents ' "$fake/runner-starts") || got=""
[[ $got == *" -session-multiple 1 "* && $got != *" -roster-sessions "* ]] ||
  problems+="the phase before the window, of a day's capture, does not take the capture's own sessions: $got"$'\n'
got=$(sed -n '/^roster-sessions-agents /,/ -out /p' "$fake/runner-starts") && [ -n "$got" ] || problems+="loadgen roster-sessions did not run for a load by agents that registers fewer sessions than it plans"$'\n'
[[ $got == *" -mix $step/${agents_mix_file##*/} "* && $got == *" -mix-hour peak -session-multiple 12.50 -out "* && $got != *" -registered-session-multiple "* ]] ||
  problems+="loadgen roster-sessions did not get the load by agents with no registered multiple: $got"$'\n'
printf -v wanted ' -mix-change %q -mix-change %q' "${one_project[@]}"
[[ $got == *"$wanted"* ]] || problems+="loadgen roster-sessions did not get the two one-project changes in order, each as one argument: $got"$'\n'
jq -e '.session_list.sessions | .registered == 2289 and .registered + .added == 22890' "$run_dir/steps/agents/stand-ins.json" >/dev/null ||
  problems+="stand-ins.json does not state the 22890 sessions that Dispatch sees and the 2289 registered of them: $(jq -c .session_list "$run_dir/steps/agents/stand-ins.json")"$'\n'
for job in dispatch dispatch-worker; do
  grep -A1 -- '- name: ENVOY_URL$' <<<"$(doc_of Deployment "$job")" | grep -qF "http://session-list.$ns.svc:9020" ||
    problems+="the Deployment $job of a load that registers fewer sessions than it plans does not call session-list"$'\n'
  grep -qxF -- "            - {name: DISPATCH_ACCESS_ACCOUNTS, value: \"system:serviceaccount:$ns:loadgen-replay\"}" <<<"$(doc_of Deployment "$job")" ||
    problems+="replay-mix of a mix with the membership route did not roll the Deployment $job to DISPATCH_ACCESS_ACCOUNTS"$'\n'
  grep -qxF -- '            - {name: DISPATCH_VERSION_PASS, value: "off"}' <<<"$(doc_of Deployment "$job")" ||
    problems+="the Deployment $job of a build whose settings list DISPATCH_VERSION_PASS does not set it off"$'\n'
done
grep '^agents ' "$fake/job-files-names" | tr ' ' '\n' | grep -xF -- "${agents_mix_file##*/}" >/dev/null ||
  problems+="job-files did not ship the schema 2 mix: $(grep '^agents ' "$fake/job-files-names")"$'\n'
{ cmp -s "$replay_mix_file" "$fake/runner$step/phase-mix/${replay_mix_file##*/}" && cmp -s "$agents_mix_file" "$fake/runner$step/${agents_mix_file##*/}" &&
  [ "$(cd "$fake/runner$step" && echo mix-*.json)" = "${agents_mix_file##*/}" ]; } ||
  problems+="the step does not hold the run's mix alone beside its files, and the phase's under phase-mix/: $(find "$fake/runner$step" -name 'mix-*.json')"$'\n'
[ -z "$problems" ] || fail "${problems%$'\n'}"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the scheduled replay exited $RC: $(cat "$tmp/out")"
pass "replay-mix copies the schedule's bytes through a ConfigMap link, keeping its base name, and gives the measured run -schedule and -schedule-start-minute 59 once each, through the hour's exact end, while the pre-window phase's run gets neither; before it applies or starts anything, loadgen replay-plan -source mix on the copy's record checks the schedule, once, and its refusal stops it"
pass "replay-mix has loadgen replay-plan -plan compare --plan's file on the copy's record, with and without a schedule, and its refusal stops the command before it applies, writes or starts anything; it keeps the file in the step's plan/ and gives it to the measured run alone as loadgen run -plan"
pass "replay-mix gives --warmup to the measured run, its webhook sender and the hub claim's size, and none of it to the phase before the window"
pass "replay-mix gives a schema 2 --mix and --share to the measured run, its webhook sender and replay-plan, and --phase-mix at the mix's own hour, with no share, to the pre-window phase's run and webhook sender; it takes a one-project --mix-change in each order with one rate and refuses it with none or two; loadgen roster-sessions gets the load's own count of registered sessions, and each Dispatch Deployment calls session-list; the run's mix reaches the Job's log under a name the judge looks for"
pass "replay-mix: the Service, the log followers, the sampler on port 8766, pg-statements, run -source mix, the SIGTERM to pg-statements before the drain, the final lines, judge-input and job-files, in that order, driving the mix with the copy's DSN; no db-cpu.json and no postgres.log for a database outside the pod; with no --db-reading, no -reading and no wait for pg-statements; malformed or unseeded merges refused by name"
}

visibility_before_the_run() {
  local set_at checked_at run_at
  first_line() { awk -v s="$1" 'index($0, s) { print NR; exit }' "$fake/kubectl.log"; }
  set_at=$(first_line "/work/loadgen copy -probe-visibility $1 ")
  checked_at=$(first_line "/work/loadgen copy -check-visibility $1 ")
  run_at=$(first_line 'run -source mix')
  { [ -n "$set_at" ] && [ -n "$checked_at" ] && [ -n "$run_at" ] && ((set_at < checked_at && checked_at < run_at)); } ||
    fail "$2 did not make the probe projects $1 and check them before its window (kubectl.log lines ${set_at:-none}, ${checked_at:-none}, ${run_at:-none})"
}

visibility_database() {
  jq --arg d "$1" '.database = $d' "$run_dir/state.json" >"$run_dir/state.json.new" && mv -- "$run_dir/state.json.new" "$run_dir/state.json"
}

part_probe_visibility() {
local case_ kind want calls
replay_mix_setup "$tmp/root-probe-visibility"
for case_ in "cloudsql private" "cloudsql private" "cloudsql public" "incluster private"; do
  kind=${case_% *} want=${case_#* }
  visibility_database "$kind"
  run_cluster probe-visibility --namespace "$ns" "$want"
  { ((RC == 0)) && grep -qF "PROBEA is $want, PROBEB is $want" "$tmp/out"; } ||
    fail "probe-visibility $want on $kind exited $RC, or did not print what each project is: $(cat "$tmp/out")"
  grep -qE "/work/loadgen copy -probe-visibility $want -target $kind -dsn-file " "$fake/kubectl.log" ||
    fail "probe-visibility $want on $kind did not run loadgen copy -probe-visibility $want behind the guard of -target $kind: $(grep -F -- '-probe-visibility' "$fake/kubectl.log")"
done
visibility_database cloudsql
calls=$(grep -cF -- '-probe-visibility' "$fake/kubectl.log")
FAKE_NO_PROBE_PROJECTS=1 run_cluster probe-visibility --namespace "$ns" private
{ ((RC != 0)) && grep -qF 'the copy holds 0 of its probe projects PROBEA and PROBEB' "$tmp/out" &&
  grep -qF 'probe-visibility: loadgen copy -probe-visibility private did not make PROBEA and PROBEB private (exit 1)' "$tmp/out"; } ||
  fail "probe-visibility on a copy with no probe project exited $RC, or did not say why: $(cat "$tmp/out")"
run_cluster probe-visibility --namespace "$ns" hidden
{ ((RC != 0)) && grep -qF "probe-visibility: 'hidden' is neither private (for a replay with --probe) nor public (for every other)" "$tmp/out" &&
  [ "$(grep -cF -- '-probe-visibility' "$fake/kubectl.log")" = $((calls + 1)) ]; } ||
  fail "probe-visibility hidden exited $RC, or reached the copy: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after probe-visibility exited $RC: $(cat "$tmp/out")"
pass "probe-visibility private and public run loadgen copy -probe-visibility on the run's copy, on either kind of database, print what each probe project is and can be repeated; a copy with no probe project and a third word are refused"
}

part_replay_mix_visibility() {
local kind case_ visibility third flags says command base
replay_mix_setup "$tmp/root-replay-visibility"
for kind in cloudsql incluster; do
  visibility_database "$kind"
  for case_ in "private|||(private projects: PROBEA, PROBEB)|public" "public|THIRD||(private projects: THIRD)|public" \
    "public||--probe one|the copy does not hold PROBEA, PROBEB as private|private"; do
    IFS='|' read -r visibility third flags says command <<<"$case_"
    printf '%s\n' "$visibility" >"$fake/probe-visibility"
    base=$(wc -l <"$fake/kubectl.log")
    # shellcheck disable=SC2086
    FAKE_PRIVATE_PROJECT=$third run_cluster replay-mix --namespace "$ns" refused --mix "$replay_mix_file" "${embed_args[@]}" \
      --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m $flags
    { ((RC != 0)) && grep -qF "$says" "$tmp/out" && grep -qF "replay-mix refused: loadgen copy -check-visibility $command refused the copy" "$tmp/out" &&
      grep -qF "nothing was started. cluster.sh probe-visibility --namespace $ns $command makes PROBEA and PROBEB $command" "$tmp/out"; } ||
      fail "replay-mix ${flags:-without --probe} on a $kind copy (its probe projects $visibility${third:+, $third private}) exited $RC, or its refusal lacks '$says' or the command: $(cat "$tmp/out")"
    [ -n "$(rline "/work/loadgen copy -check-visibility $command -target $kind -dsn-file ")" ] || fail "the check did not run behind the guard of -target $kind"
    { [ -z "$(rline "-n $ns apply ")" ] && [ -z "$(rline "-n $ns create ")" ] && [ ! -e "$run_dir/steps/refused" ] &&
      ! grep -qE '^[^ ]*refused ' "$fake/runner-starts" 2>/dev/null; } ||
      fail "replay-mix ${flags:-without --probe} on a $kind copy applied, created or started something before it refused the copy: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
  done
done
visibility_database cloudsql
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused replays exited $RC: $(cat "$tmp/out")"
pass "replay-mix starts nothing, on either kind of database, and names cluster.sh probe-visibility and the projects: without --probe while the probe projects or a third project are private, and with --probe while the probe projects are public"
}

part_replay_mix_pod() {

pod_up "$tmp/root-replay-mix-pod"
export FAKE_FAST_SLEEP=$replay_fast_sleep
base=$(wc -l <"$fake/kubectl.log")
started=$(date -u +%s)
run_cluster replay-mix --namespace "$ns" podcpu --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix on the pod exited $RC: $(cat "$tmp/out")"
grep -qxF "$run_dir/steps/podcpu $run_dir/cgroup.jsonl" "$fake/pod-cpu.log" ||
  fail "replay-mix did not run loadgen pod-cpu on the step and the run's cgroup samples: $(cat "$fake/pod-cpu.log" 2>/dev/null)"
[ -s "$fake/runner/work/steps/podcpu/db-cpu.json" ] || fail "replay-mix did not put db-cpu.json into the runner's step directory"
put=$(rline 'steps/podcpu/db-cpu.json'); jobfiles=$(rline 'job-files')
{ [ -n "$put" ] && [ -n "$jobfiles" ] && ((put < jobfiles)); } || fail "db-cpu.json did not reach the runner before job-files (put $put, job-files $jobfiles)"
grep -qE 'job-files .*db-cpu.json' "$fake/kubectl.log" || fail "job-files does not ship db-cpu.json"
start=$(grep '^replay-mix-podcpu ' "$fake/runner-starts") || fail "replay-mix on the pod started no loadgen run"
[[ $start == *"-pg-file /work/secrets/replay-mix-podcpu."* ]] || fail "the replay on the pod reads no -pg-file: $start"
mapfile -t pglog < <(awk -v b="$base" 'NR > b && / pg-log-end \/private-log\/postgres\.log$/ { print NR }' "$fake/kubectl.log")
run_at=$(rline ' sh replay-mix-podcpu ')
run_rc=$(awk -v b="$base" 'NR > b && index($0, "cat /work/logs/replay-mix-podcpu.rc") { n = NR } END { print n }' "$fake/kubectl.log")
pgstop=$(rline2 pg-podcpu 'kill -TERM')
pglogput=$(rline2 ' cp ' 'steps/podcpu/postgres.log'); spanput=$(rline2 ' cp ' 'steps/podcpu/postgres-window.json'); judge=$(rline 'loadgen judge-input')
{ ((${#pglog[@]} == 2)) && [ -n "$run_at" ] && [ -n "$run_rc" ] && [ -n "$pgstop" ] && [ -n "$pglogput" ] && [ -n "$spanput" ] && [ -n "$judge" ] &&
  ((pglog[0] < run_at && run_rc < pglog[1] && pgstop < pglog[1] && pglog[1] < pglogput && pglogput < spanput && spanput < judge)); } ||
  fail "replay-mix on the pod did not read the end of Postgres's log before the replay's run and after its window, and put postgres.log and its span into the runner before judge-input (log ends ${pglog[*]:-none}, run ${run_at:-none}, its last rc ${run_rc:-none}, pg-statements stop ${pgstop:-none}, put ${pglogput:-none}, span put ${spanput:-none}, judge-input ${judge:-none})"
since=$(jq -r .from "$fake/runner/work/steps/podcpu/postgres-window.json")
since_s=$(date -u -d "$since" +%s 2>/dev/null) || since_s=0
{ [[ $since =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && ((since_s >= started - 1)); } ||
  fail "the window's span on the pod starts at '$since', not a UTC time the replay took before its run"
{ [ "$(gzip -dc -- "$run_dir/steps/podcpu/postgres.log")" = "$pg_stage_lines" ] &&
  cmp -s "$run_dir/steps/podcpu/postgres.log" "$fake/runner/work/steps/podcpu/postgres.log" &&
  jq -e '.stage == "window" and .log == "postgres.log"' "$fake/runner/work/steps/podcpu/postgres-window.json" >/dev/null; } ||
  fail "replay-mix on the pod did not keep the window's own lines of Postgres's log in the step and put the same file, with its window span, into the runner's step directory: $(cat "$fake/runner/work/steps/podcpu/postgres-window.json" 2>&1)"
base=$(wc -l <"$fake/kubectl.log")
FAKE_RUNNER_WORK_BYTES=$((8 << 30)) run_cluster replay-mix --namespace "$ns" podfull --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix on the pod with a full runner exited $RC: $(cat "$tmp/out")"
{ [ -s "$run_dir/steps/podfull/postgres.log" ] && [ ! -e "$fake/runner/work/steps/podfull/postgres.log" ] && [ -n "$(rline 'loadgen judge-input')" ] &&
  grep -qF "replay-mix podfull: postgres.log is " "$tmp/out" && grep -qF "and the runner's /work has room for -" "$tmp/out" &&
  jq -e '.stage == "window" and .log == null and (.reason | startswith("postgres.log is "))' "$fake/runner/work/steps/podfull/postgres-window.json" >/dev/null 2>&1; } ||
  fail "replay-mix on the pod put postgres.log into a runner whose /work had no room for it, or did not say so in the run and in its window span and go on: $(grep -F postgres.log "$tmp/out"; cat "$fake/runner/work/steps/podfull/postgres-window.json" 2>&1)"
base=$(wc -l <"$fake/kubectl.log")
FAKE_PG_LOG_SHORT=1 run_cluster replay-mix --namespace "$ns" podshort --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix on the pod whose Postgres log came back short exited $RC: $(cat "$tmp/out")"
{ [ ! -e "$run_dir/steps/podshort/postgres.log" ] && [ ! -e "$fake/runner/work/steps/podshort/postgres.log" ] && [ -n "$(rline 'loadgen judge-input')" ] &&
  jq -e '.stage == "window" and .log == null and (.reason | test("^the stage.s [0-9]+ bytes of postgres-0.s log did not come back whole$"))' \
    "$fake/runner/work/steps/podshort/postgres-window.json" >/dev/null 2>&1; } ||
  fail "replay-mix on the pod kept a postgres.log that lacks a line of its window, though each line it has is whole, or did not give the loss as its span's reason: $(cat "$fake/runner/work/steps/podshort/postgres-window.json" 2>&1)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on the pod exited $RC: $(cat "$tmp/out")"
pass "replay-mix on the copy's Postgres pod writes db-cpu.json from the run's cgroup samples over the step's window and ships it with job-files, and copies what Postgres's private log gained from before the replay's run to after its window into postgres.log, putting it and its span postgres-window.json into the runner's step before judge-input where the runner's /work has room for it, keeping it in the step where it has none, and keeping none where the follower ended before the window's end, with the reason in the span either way; no follower outlives the run"
}

# followed_logs_check: the follows of four Dispatch pods' logs. dispatch-busy's first follow falls
# silent within a second that holds three lines, and within a line; its second is cut within a line;
# its third ends with the pod. dispatch-quiet logs one line and then nothing, and its follow does not
# end with the pod. dispatch-anew's container ends, and the one that replaces it logs too.
# dispatch-last's follow is silent before the last line of a pod that is gone when it is asked about.
followed_logs_check() {
  local dir=$tmp/followed-logs pod tries calls
  mkdir -p "$dir/run/tmp" "$dir/step"
  followed_line() { printf '%sZ time=%sZ level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} n=%s\n' "$1" "${1%??????}" "$2"; }
  followed_pods() {
    jq -n '{items: [$ARGS.positional[] | split("=") | {metadata: {name: .[0], labels: {"dispatch-loadtest/deployment": "dispatch"}},
      status: {podIP: "10.1.2.3", containerStatuses: [{name: "envoy-dispatch", state: (if .[1] == "waiting" then {waiting: {}} else {running: {startedAt: .[1]}} end)}]}}]}' --args "$@" >"$fake/pods.role.dispatch.json.new"
    mv -- "$fake/pods.role.dispatch.json.new" "$fake/pods.role.dispatch.json"
  }
  followed_wait() {
    for ((tries = 0; tries < 200; tries++)); do
      ! "${@:2}" || return 0
      sleep 0.05
    done
    fail "$1: $(grep -F ' logs ' "$fake/kubectl.log" | tail -n 20)"
  }
  followed_calls() { [ "$(grep -cE -- "logs $1 -c [a-z-]+ $2" "$fake/kubectl.log")" -ge "$3" ]; }
  : >"$fake/kubectl.log"
  followed_line 2026-12-28T10:00:01.000000001 1 >"$fake/livelog.dispatch-busy"
  for ((tries = 2; tries <= 4; tries++)); do followed_line "2026-12-28T10:00:02.00000000$tries" "$tries"; done >>"$fake/livelog.dispatch-busy"
  for ((tries = 5; tries <= 12; tries++)); do followed_line "2026-12-28T10:00:$((tries + 5)).000000000" "$tries"; done >>"$fake/livelog.dispatch-busy"
  printf '3 stall\n8 cut\n' >"$fake/livelog.dispatch-busy.follows"
  for pod in quiet anew last; do followed_line 2026-12-28T10:00:01.000000001 1 >"$fake/livelog.dispatch-$pod"; done
  followed_line 2026-12-28T10:00:01.000000002 2 >>"$fake/livelog.dispatch-last"
  printf '1 cut\n' | tee "$fake/livelog.dispatch-late.follows" >"$fake/livelog.dispatch-anew.follows"
  : >"$fake/livelog.dispatch-late"
  printf '1 stall\n' | tee "$fake/livelog.dispatch-quiet.follows" >"$fake/livelog.dispatch-last.follows"
  (
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUN=$run RUN_DIR=$dir/run REPLAY_LOG_SILENT_SECONDS=2 REPLAY_LOG_QUIET_SECONDS=3
    # Every nap is 50 ms, and none ends before the pods are as their follows are to find them.
    sleep() {
      while read -r -t 0.05 <>"$fake/sample-hold" || [ ! -e "$tmp/followed-logs/ask" ]; do :; done
    }
    followed_pods dispatch-busy=1 dispatch-quiet=1 dispatch-anew=1 dispatch-last=1 dispatch-late=waiting
    replay_logs_follow followed "$dir/step"
    followed_pods dispatch-busy=1 dispatch-quiet=1 dispatch-anew=2 dispatch-late=waiting
    followed_line 2026-12-28T10:00:09.000000001 2 >>"$fake/livelog.dispatch-anew"
    : >"$tmp/followed-logs/ask"
    followed_wait "a follow that brings no line while its pod logs on was not started again from its last line, nor one that was cut" \
      followed_calls dispatch-busy '-f .*--since-time=2026-12-28T10:00:1[0-9]Z' 1
    followed_wait "a quiet pod's log was not asked for its last line" followed_calls dispatch-quiet '--tail=1 --timestamps' 2
    for tries in 1 2; do followed_line "2026-12-28T10:00:0$tries.000000001" "$tries"; done >"$fake/livelog.dispatch-late"
    followed_pods dispatch-busy=1 dispatch-quiet=1 dispatch-late=1
    followed_wait "a pod whose container was not running yet was not followed once it ran" followed_calls dispatch-late -f 2
    followed_pods
    replay_logs_stop followed
    write_pods
  ) >"$dir/said" 2>&1 || fail "following the Dispatch pods' logs failed: $(cat "$dir/said")"
  for pod in busy quiet anew last late; do
    gzip -dc -- "$dir/step/final-metrics-dispatch-$pod.log" >"$dir/$pod" || fail "the kept log of dispatch-$pod is no whole gzip stream after the stop"
  done
  for pod in busy last late; do
    cut -d' ' -f2- "$fake/livelog.dispatch-$pod" | cmp - "$dir/$pod" || fail "the kept log of dispatch-$pod does not hold each line of its pod once: $(cat "$dir/$pod")"
  done
  for pod in quiet anew; do
    head -n1 "$fake/livelog.dispatch-$pod" | cut -d' ' -f2- | cmp - "$dir/$pod" || fail "the kept log of dispatch-$pod is not its container's one line: $(cat "$dir/$pod")"
    calls=$(grep -c "logs dispatch-$pod -c envoy-dispatch -f" "$fake/kubectl.log")
    [ "$calls" = 1 ] || fail "dispatch-$pod's log was followed $calls times, though its container logged nothing more"
  done
  grep -qF 'dispatch-busy 2, dispatch-quiet 0, dispatch-anew 0, dispatch-last 0, dispatch-late 1' "$dir/said" || fail "no note says how often each follow was started again: $(cat "$dir/said")"
}

part_replay_mix_fault_delay() {
replay_mix_setup "$tmp/root-replay-mix-fault-delay"
run_cluster replay-mix --namespace "$ns" fd --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fault-delay 'GET /api/v1/issues/{key}=250ms'
((RC == 0)) || fail "replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
se=$(rline2 'set env deployment/dispatch' 'DISPATCH_TEST_ROUTE_DELAY')
[ -n "$se" ] || fail "--fault-delay did not set the route-delay hook: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
grep -q 'DISPATCH_TEST_HOOKS=1' "$fake/kubectl.log" || fail "--fault-delay did not set DISPATCH_TEST_HOOKS=1"
! grep -q 'DISPATCH_TEST_PLANT_ITEM' "$fake/kubectl.log" || fail "--fault-delay set the plant hook too"
run_at=$(rline 'run -source mix')
((se < run_at)) || fail "--fault-delay set the hook after the run started (set env $se, run $run_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
followed_logs_check
pass "replay-mix --fault-delay: the route-delay hook set on Dispatch with DISPATCH_TEST_HOOKS=1 before the run, and no plant hook"
}

part_replay_mix_fault_plant() {
replay_mix_setup "$tmp/root-replay-mix-fault-plant"
run_cluster replay-mix --namespace "$ns" fp --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fault-plant 'GET /api/v1/issues/{key}/references=ACME-1'
((RC == 0)) || fail "replay-mix --fault-plant exited $RC: $(cat "$tmp/out")"
se=$(rline2 'set env deployment/dispatch' 'DISPATCH_TEST_PLANT_ITEM')
[ -n "$se" ] || fail "--fault-plant did not set the plant hook: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
grep -q 'DISPATCH_TEST_HOOKS=1' "$fake/kubectl.log" || fail "--fault-plant did not set DISPATCH_TEST_HOOKS=1"
! grep -q 'DISPATCH_TEST_ROUTE_DELAY' "$fake/kubectl.log" || fail "--fault-plant set the route-delay hook too"
run_at=$(rline 'run -source mix')
((se < run_at)) || fail "--fault-plant set the hook after the run started (set env $se, run $run_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-plant exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fault-plant: the plant hook set on Dispatch with DISPATCH_TEST_HOOKS=1 before the run, and no route-delay hook"
}

part_replay_mix_hook_settings() {
local bad case_ name flag value image late
local mix_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
replay_mix_setup "$tmp/root-replay-mix-hook-settings"
jq -e '.settings_table | index("DISPATCH_TEST_ROUTE_DELAY") and index("DISPATCH_TEST_PLANT_ITEM")' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the image's settings table: $(jq -c .settings_table "$run_dir/state.json")"
for bad in 1.5 -1s 0s 0.0h 2562048h 1.5sec; do
  run_cluster replay-mix --namespace "$ns" hb "${mix_args[@]}" --fault-delay "GET /api/v1/issues/{key}=$bad"
  { ((RC != 0)) && grep -qF -- "--fault-delay 'GET /api/v1/issues/{key}=$bad' is not '<METHOD> <route>=<duration>'" "$tmp/out"; } ||
    fail "replay-mix took --fault-delay ...=$bad, a duration Go refuses or not above 0: $(tail -n 3 "$tmp/out")"
done
run_cluster replay-mix --namespace "$ns" fd "${mix_args[@]}" --fault-delay 'GET /api/v1/issues/{key}=1.5s'
((RC == 0)) || fail "replay-mix --fault-delay ...=1.5s on an image that lists the hook exited $RC: $(tail -n 5 "$tmp/out")"
[ -n "$(rline2 'set env deployment/dispatch' 'DISPATCH_TEST_ROUTE_DELAY=GET /api/v1/issues/{key}=1.5s')" ] ||
  fail "--fault-delay ...=1.5s did not reach the Deployment's env unchanged: $(grep 'set env' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
pass "--fault-delay takes 1.5s, which reaches the Deployment's env unchanged on an image that lists the hook, and refuses 1.5, -1s, 0s, 0.0h, 2562048h and 1.5sec by name"

for case_ in "DISPATCH_TEST_ROUTE_DELAY|--fault-delay|GET /api/v1/issues/{key}=250ms" "DISPATCH_TEST_PLANT_ITEM|--fault-plant|GET /api/v1/issues/{key}/references=ACME-1"; do
  IFS='|' read -r name flag value <<<"$case_"
  export FAKE_SETTINGS_OMIT=$name
  replay_mix_setup "$tmp/root-replay-mix-hook-settings-$name"
  unset FAKE_SETTINGS_OMIT
  image=$(jq -r .images.dispatch "$run_dir/state.json")
  run_cluster replay-mix --namespace "$ns" h "${mix_args[@]}" "$flag" "$value"
  { ((RC != 0)) && grep -qF "replay-mix: the image $image lists no $name in its settings table" "$tmp/out"; } ||
    fail "replay-mix $flag on an image whose settings table lacks $name did not stop naming the image and the setting: exit $RC: $(tail -n 3 "$tmp/out")"
  late=$(awk -v b="$base" 'NR > b && (/ (apply|create) / || / set env / || /\/work\/loadgen /)' "$fake/kubectl.log")
  { [ -z "$late" ] && [ ! -e "$run_dir/steps/h" ]; } || fail "replay-mix $flag went on to the run's steps on an image that lacks $name: $late"
  run_cluster down --namespace "$ns"
  ((RC == 0)) || fail "down after the refused replay-mix exited $RC: $(cat "$tmp/out")"
done
pass "replay-mix --fault-delay or --fault-plant on an image whose settings table lacks its hook stops before any step of the run, naming the image and the setting"
}

part_report_notes() {
local bad first='File and download durations are the time to the first byte.' second='GET /api/v1/issues streams its answer (bounded at 130 s).'
local mix_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
replay_mix_setup "$tmp/root-report-notes"
for bad in '' ' ' $'two\nlines'; do
  run_cluster replay-mix --namespace "$ns" rn "${mix_args[@]}" --report-note "$bad"
  { ((RC != 0)) && grep -qF -- "--report-note '" "$tmp/out" && grep -qF "' is not one line of text" "$tmp/out"; } ||
    fail "replay-mix took --report-note '$bad': $(tail -n 3 "$tmp/out")"
done
run_cluster replay-mix --namespace "$ns" rn "${mix_args[@]}" --report-note "$first" --report-note "$second"
((RC == 0)) || fail "replay-mix with two --report-note exited $RC: $(tail -n 5 "$tmp/out")"
grep -qF -- "-report-note $first -report-note $second" "$fake/judge-input-runs" ||
  fail "the runner's loadgen judge-input was not given both notes in order: $(cat "$fake/judge-input-runs" 2>/dev/null)"
jq -e --arg a "$first" --arg b "$second" '.report_notes == [$a, $b]' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep both notes in order: $(jq -c .report_notes "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --report-note exited $RC: $(cat "$tmp/out")"
pass "replay-mix --report-note given twice reaches the runner's loadgen judge-input and state.json in order, and a note that is empty or not one line is refused by name"
}

part_db_readings() {
local one=$tmp/db-reading-near-copy.sql two=$tmp/db-reading-key-fills.sql empty=$tmp/db-reading-empty.sql large=$tmp/db-reading-large.sql
local cmd bad values expected v problems="" pgstart pgstop waited jobfiles job image
local mix_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
local -a flags
# shellcheck disable=SC2016 # $1 and $2 are the statement's parameters
printf '%s\n' 'select count(*) from near_copy_checks where created_at >= $1 and created_at < $2;' >"$one"
printf '%s\n' 'select paused from public.key_fill_control;' >"$two"
printf ' \n\t\n' >"$empty"
{ printf 'select 1 '; head -c 65536 /dev/zero | tr '\0' -; } >"$large"
export LOADTEST_CLUSTER_ROOT=$tmp/root-db-reading-refusals
for cmd in replay-mix tenfold; do
  for bad in \
    "near-copy:end:10s|--db-reading 'near-copy:end:10s' is not NAME:EDGES:LIMIT=FILE" \
    "Near:end:10s=$one|the name 'Near' is not of a-z, 0-9 and '-'" \
    "near-copy:middle:10s=$one|the edges 'middle' are not start, end or start,end" \
    "near-copy:end:soon=$one|the limit 'soon' is not a Go duration from 1ms to 120s" \
    "near-copy:end:121s=$one|the limit '121s' is not a Go duration from 1ms to 120s" \
    "near-copy:end:10s=$tmp/no-such.sql|'$tmp/no-such.sql' is not a readable file" \
    "near-copy:end:10s=$empty|'$empty' holds no statement" \
    "near-copy:end:10s=$large|'$large' is 65545 bytes, over 65536 (64 KiB)" \
    "near-copy:end:10s=$one near-copy:start:5s=$two|--db-reading names near-copy twice"; do
    IFS='|' read -r values expected <<<"$bad"
    flags=()
    read -r -a values <<<"$values"
    for v in "${values[@]}"; do flags+=(--db-reading "$v"); done
    reset_fake
    rm -rf -- "$LOADTEST_CLUSTER_ROOT"
    if [ "$cmd" = replay-mix ]; then
      run_cluster replay-mix --namespace "$ns" refused "${mix_args[@]}" "${flags[@]}"
    else
      run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${mix_args[@]}" "${flags[@]}"
    fi
    { ((RC != 0)) && grep -qF -- "$cmd: --db-reading" "$tmp/out" && grep -qF -- "$expected" "$tmp/out" && [ ! -s "$fake/kubectl.log" ] &&
      [ ! -s "$fake/runner-starts" ] && [ ! -e "$LOADTEST_CLUSTER_ROOT" ]; } ||
      problems+="$cmd with --db-reading ${values[*]} was not refused with '$expected' before any kubectl or runner call: exit $RC: $(tail -n 3 "$tmp/out")"$'\n'
  done
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
reset_fake
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${mix_args[@]}" --db-reading "near-copy:end:10s=$one"
{ ((RC != 0)) && grep -qF 'tenfold: --db-reading puts up to 1000 rows' "$tmp/out" && [ ! -s "$fake/kubectl.log" ] && [ ! -e "$LOADTEST_CLUSTER_ROOT" ]; } ||
  fail "tenfold on a dump took --db-reading, or made something before refusing it: exit $RC: $(tail -n 3 "$tmp/out")"
replay_mix_setup "$tmp/root-db-readings"
run_cluster replay-mix --namespace "$ns" db "${mix_args[@]}" --db-reading "near-copy:end:10s=$one" --db-reading "key-fills:start,end:5s=$two"
((RC == 0)) || fail "replay-mix with two --db-reading exited $RC: $(tail -n 5 "$tmp/out")"
pgstart=$(grep '^pg-db ' "$fake/runner-starts") || fail "replay-mix with --db-reading started no loadgen pg-statements"
[[ $pgstart == *" -pg-file /work/secrets/"*" -reading near-copy:end:10s=/work/steps/db/db-readings/near-copy.sql -reading key-fills:start,end:5s=/work/steps/db/db-readings/key-fills.sql" ]] ||
  fail "replay-mix did not give pg-statements each --db-reading as -reading with its statement in the step, in order: $pgstart"
{ cmp -s "$one" "$fake/runner/work/steps/db/db-readings/near-copy.sql" && cmp -s "$two" "$fake/runner/work/steps/db/db-readings/key-fills.sql"; } ||
  fail "replay-mix did not put each --db-reading's file into the step as db-readings/NAME.sql: $(ls -l "$fake/runner/work/steps/db/db-readings" 2>&1)"
pgstop=$(rline2 pg-db 'kill -TERM'); waited=$(rline 'cat /work/logs/pg-db.rc'); jobfiles=$(rline 'job-files')
{ [ -n "$pgstop" ] && [ -n "$waited" ] && [ -n "$jobfiles" ] && ((pgstop < waited && waited < jobfiles)); } ||
  fail "replay-mix did not wait for pg-statements to end between its SIGTERM and job-files (kubectl.log lines: SIGTERM ${pgstop:-none}, wait ${waited:-none}, job-files ${jobfiles:-none})"
grep -qE 'job-files .* db-readings\.json ' "$fake/kubectl.log" || fail "job-files did not ship db-readings.json"
jq '.from_snapshot = "copy-1"' "$run_dir/state.json" >"$run_dir/state.json.new" && mv -- "$run_dir/state.json.new" "$run_dir/state.json"
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" dumped "${mix_args[@]}" --db-reading "near-copy:end:10s=$one"
{ ((RC != 0)) && grep -qF 'replay-mix: --db-reading puts up to 1000 rows' "$tmp/out" && ! grep -q '^[a-z-]*-dumped ' "$fake/runner-starts" && [ -z "$(rline ' exec ')" ]; } ||
  fail "replay-mix on a dump's database took --db-reading, or reached the copy before refusing it: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --db-reading exited $RC: $(cat "$tmp/out")"
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
reset_fake
run_cluster run-job "${production_args[@]}" --name db-readings --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --db-reading "near-copy:end:10s=$one" --db-reading "key-fills:start,end:5s=$two"
((RC == 0)) || fail "run-job -- tenfold with two --db-reading exited $RC: $(cat "$tmp/out")"
job=$(jq -c '.items[] | select(.kind == "Job") | .spec.template.spec' "$tmp/out")
jq -e --arg a "near-copy:end:10s=/etc/loadtest-run-job/db-reading-near-copy/${one##*/}" --arg b "key-fills:start,end:5s=/etc/loadtest-run-job/db-reading-key-fills/${two##*/}" '
  (.containers[0].args | index($a) != null and index($b) != null)
  and (.volumes[0].configMap.items | any(.key == "db-reading-near-copy" and .path == ("db-reading-near-copy/" + ($a | split("/") | last))))
  and (.volumes[0].configMap.items | any(.key == "db-reading-key-fills" and .path == ("db-reading-key-fills/" + ($b | split("/") | last))))' <<<"$job" >/dev/null ||
  fail "run-job did not rewrite each --db-reading's FILE to its mounted path under db-reading-NAME: $job"
jq -e --rawfile one "$one" --rawfile two "$two" '.items[] | select(.kind == "ConfigMap") | .data["db-reading-near-copy"] == $one and .data["db-reading-key-fills"] == $two' "$tmp/out" >/dev/null ||
  fail "run-job's ConfigMap does not carry each --db-reading's statement under db-reading-NAME: $(jq -c '.items[] | select(.kind == "ConfigMap") | .data' "$tmp/out")"
! grep -qF -- "$one" "$tmp/out" || fail "run-job left a --db-reading's local path in the manifest"
run_cluster run-job "${production_args[@]}" --name db-readings --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --db-reading "near-copy:end:10s=$one" --db-reading "near-copy:start:5s=$two"
{ ((RC != 0)) && grep -qF 'run-job: --db-reading names near-copy twice' "$tmp/out" && ! grep -q '"kind":' "$tmp/out"; } ||
  fail "run-job printed a manifest for two --db-reading of one name: exit $RC: $(tail -n 3 "$tmp/out")"
pass "replay-mix and tenfold refuse a malformed --db-reading, a missing, empty or over-64-KiB file and a name given twice before any kubectl or runner call; replay-mix puts each reading's file into the step as db-readings/NAME.sql, gives loadgen pg-statements each as -reading in order and waits for pg-statements to end after its SIGTERM and before job-files, which ships db-readings.json; run-job carries each file under db-reading-NAME and refuses a name given twice"
}

part_replay_mix_kill() {
replay_mix_setup "$tmp/root-replay-mix-kill"
run_cluster replay-mix --namespace "$ns" k --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill dispatch-pod
((RC == 0)) || fail "replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
kill=$(rline2 'delete pod dispatch-5d9c' 'grace-period=0')
[ -n "$kill" ] || fail "--kill dispatch-pod did not delete a Dispatch pod with --grace-period=0: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-k 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--kill-at: no run or pg-statements stop to place the kill between"
((run_at < kill && kill < pgstop)) || fail "--kill-at did not fire at its offset during the window (run $run_at, kill $kill, pgstop $pgstop)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix --kill-at --kill dispatch-pod: a Dispatch pod deleted with --grace-period=0 at its offset, during the window"
}

part_replay_mix_kill_outbox_holder() {
replay_mix_setup "$tmp/root-replay-mix-kill-outbox-holder"
FAKE_OUTBOX_HOLDER=dispatch-5d9c run_cluster replay-mix --namespace "$ns" oh --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill outbox-holder
((RC == 0)) || fail "replay-mix --kill outbox-holder exited $RC: $(cat "$tmp/out")"
hz=$(rline2 'exec dispatch-5d9c' 'curl -fsS --max-time 5 http://127.0.0.1:8766/healthz')
[ -n "$hz" ] || fail "--kill outbox-holder did not read a Dispatch pod's /healthz to find the holder: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
kill=$(rline2 'delete pod dispatch-5d9c' 'grace-period=0')
[ -n "$kill" ] || fail "--kill outbox-holder did not delete the holder pod with --grace-period=0: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-oh 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--kill outbox-holder: no run or pg-statements stop to place the kill between"
((run_at < hz && hz < kill && kill < pgstop)) ||
  fail "--kill outbox-holder did not read /healthz then delete the holder at its offset during the window (run $run_at, healthz $hz, kill $kill, pgstop $pgstop)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill outbox-holder exited $RC: $(cat "$tmp/out")"
pass "replay-mix --kill outbox-holder: the outbox publisher's lease holder found by its /healthz outbox_publisher and its pod deleted --grace-period=0 at the offset, during the window"
}

part_replay_mix_rollout() {
local commit_roll=dddddddddddddddddddddddddddddddddddddddd
replay_mix_setup "$tmp/root-replay-mix-rollout"
run_cluster replay-mix --namespace "$ns" ro --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollout-at 30s --to-commit "$commit_roll"
((RC == 0)) || fail "replay-mix --rollout-at exited $RC: $(cat "$tmp/out")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-ro 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--rollout-at: no run or pg-statements stop to place the roll between"
set_at=$(awk -v b="$run_at" 'NR > b && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
status_at=$(awk -v s="${set_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$set_at" ] && [ -n "$status_at" ] || fail "--rollout-at did not roll Dispatch in place (an apply, then its rollout's wait): $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
((set_at < pgstop)) || fail "--rollout-at did not fire at its offset during the window (run $run_at, roll $set_at, pgstop $pgstop)"
grep -qxF "          image: $(jq -r .images.dispatch "$run_dir/state.json")" <<<"$(doc_of Deployment dispatch)" ||
  fail "--rollout-at's roll did not apply Dispatch with the new image"
[ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_roll" ] || fail "--rollout-at did not record the new Dispatch commit"
jq -e --arg c "$commit_roll" '.migrate_job == null and (.pods | length) >= 1 and all(.pods[]; has("pod") and has("deployment") and has("build") and has("started_at") and has("ready_at") and has("deleted_at"))' \
  "$run_dir/steps/ro/rollout.json" >/dev/null ||
  fail "--rollout-at wrote no rollout.json of the roll's pods: $(cat "$run_dir/steps/ro/rollout.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --rollout-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix --rollout-at: Dispatch rolled in place (its render applied with the new image, then its rollout waited for) at its offset, during the window, into rollout.json"
}

part_replay_mix_fleet() {
local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb dep img_a img_b probe_a probe_b job_a done_a scale_a resolve_at up_a up_b legion_at
export FAKE_MIGRATE_IMAGE
FAKE_MIGRATE_IMAGE=$(image_digest_of "$sha_a")
replay_mix_setup "$tmp/root-replay-mix-fleet"
jq -e '.migrate_step == true' "$run_dir/state.json" >/dev/null || fail "the run's own build, build A's image, was not probed as one that carries migrate"
FAKE_NO_FINAL_METRICS_IMAGE=$FAKE_MIGRATE_IMAGE run_cluster replay-mix --namespace "$ns" fl --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --drain-at 30s --drain "$sha_a"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
grep -q 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" || fail "--fleet did not scale the single Dispatch deployment to 0"
for dep in "$dep_a" "$dep_b"; do
  grep -q "name: $dep\$" "$fake/applied.yaml" || fail "--fleet did not apply the build Deployment $dep"
done
[ "$(grep -c 'dispatch-loadtest/build: "dispatch-' "$fake/applied.yaml")" -ge 2 ] || fail "--fleet's builds carry no distinct build label"
grep -q 'dispatch-loadtest/role: dispatch' "$fake/applied.yaml" || fail "--fleet's build pods do not carry the shared role=dispatch label the one Service selects"
grep -q "scale deployment $dep_a --replicas 1" "$fake/kubectl.log" || fail "--fleet did not scale $dep_a to 1"
grep -q "scale deployment $dep_b --replicas 2" "$fake/kubectl.log" || fail "--fleet did not scale $dep_b to 2"
run_at=$(rline 'run -source mix'); drain=$(rline "scale deployment $dep_a --replicas 0"); pgstop=$(rline2 pg-fl 'kill -TERM')
[ -n "$run_at" ] && [ -n "$drain" ] && [ -n "$pgstop" ] || fail "--fleet drain: no run, drain or pg-statements stop to order"
((run_at < drain && drain < pgstop)) || fail "--fleet --drain-at did not scale the build to 0 at its offset during the window (run $run_at, drain $drain, pgstop $pgstop)"
for dep in "$dep_a" "$dep_b"; do
  grep -qF "dispatch-loadtest/run=$run,dispatch-loadtest/build=$dep -o name" "$fake/kubectl.log" ||
    fail "scale_to 0 of the fleet build $dep did not wait on its build label for its pods to go: $(grep -F "$dep -o name" "$fake/kubectl.log" || echo 'no pod get names it')"
  ! grep -qF "dispatch-loadtest/role=$dep -o name" "$fake/kubectl.log" ||
    fail "scale_to 0 of the fleet build $dep waited on role=$dep, which no fleet build pod carries"
done
jq -e --arg a "$sha_a" --arg b "$sha_b" 'has($a) and has($b)' "$run_dir/steps/fl/images.json" >/dev/null ||
  fail "images.json does not map both fleet builds: $(cat "$run_dir/steps/fl/images.json" 2>/dev/null)"
grep -q '/work/loadgen fleet-peers' "$fake/kubectl.log" || fail "--fleet run did not run loadgen fleet-peers"
grep -q -- '-out /work/steps/fl/fleet.json' "$fake/kubectl.log" || fail "fleet-peers did not write fleet.json"
grep -qE 'job-files .*fleet.json' "$fake/kubectl.log" || fail "job-files did not ship fleet.json"
img_a=$(jq -r --arg c "$sha_a" '.[$c]' "$run_dir/steps/fl/images.json") img_b=$(jq -r --arg c "$sha_b" '.[$c]' "$run_dir/steps/fl/images.json")
[[ $img_a == *"@sha256:$FAKE_MIGRATE_IMAGE" && $img_b != *"$FAKE_MIGRATE_IMAGE"* ]] ||
  fail "the fake does not give build A ($img_a) the image that carries migrate and build B ($img_b) one that does not"
probe_a=$(jobs_created migrate-probe "$base" | awk -v i="$img_a" '$2 == i { print $1; exit }')
probe_b=$(jobs_created migrate-probe "$base" | awk -v i="$img_b" '$2 == i { print $1; exit }')
job_a=$(jobs_created "migrate-$dep_a" "$base" | awk -v i="$img_a" '$2 == i { print $1; exit }')
done_a=$(job_event poll "migrate-$dep_a" "$base" Complete)
scale_a=$(rline "scale deployment $dep_a --replicas 1")
{ [ -n "$probe_a" ] && [ -n "$job_a" ] && [ -n "$done_a" ] && [ -n "$scale_a" ] && ((probe_a < job_a && job_a < done_a && done_a < scale_a)); } ||
  fail "--fleet did not probe build $dep_a's image, then run the migrate Job of that image and see it complete, before it scaled the build (probe $probe_a, Job $job_a, complete $done_a, scale $scale_a)"
dep=$(doc_of Deployment "$dep_a")
{ grep -qxF "          image: $img_a" <<<"$dep" && grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "build $dep_a, whose image carries migrate, is not rendered with its image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
grep -qF "deployment $dep_a: 1 pod(s) ready on /readyz" "$tmp/out" || fail "--fleet did not wait for build $dep_a on /readyz: $(cat "$tmp/out")"
[ -n "$probe_b" ] || fail "--fleet did not probe build $dep_b's image $img_b"
[ -z "$(jobs_created "migrate-$dep_b" 0)" ] || fail "--fleet ran a migrate Job for build $dep_b, whose image carries no migrate"
dep=$(doc_of Deployment "$dep_b")
{ grep -qxF "          image: $img_b" <<<"$dep" && ! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep"; } ||
  fail "build $dep_b, whose image carries no migrate, is not rendered with its image, without DISPATCH_MIGRATE_STEP and ready on /healthz: $dep"
{ [ -z "$(final_metrics_of "$(doc_of Deployment "$dep_a")")" ] && [ -z "$(final_metrics_of "$(doc_of Job "migrate-$dep_a" "$fake/jobs.yaml" "$img_a")")" ] &&
  [ "$(final_metrics_of "$(doc_of Deployment "$dep_b")")" = 1 ]; } ||
  fail "--fleet did not render DISPATCH_FINAL_METRICS_LOG from each build's own probe (build $dep_a lists none, $dep_b lists it): $(grep -F DISPATCH_FINAL_METRICS_LOG "$fake/jobs.yaml" "$fake/applied.yaml" | tail -n 6)"
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" fl-bg --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:2"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
roll_at=$(awk -v b="$base" 'NR > b && /rollout status deployment\/dispatch --/ { print NR; exit }' "$fake/kubectl.log")
down_at=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$roll_at" ] && [ -n "$down_at" ] && ((roll_at < down_at)); } ||
  fail "the stub embedder's roll of dispatch did not come before the fleet scaled it to 0 (roll $roll_at, scale to 0 $down_at)"
! awk -v d="$down_at" -v r="$(rline 'run -source mix')" 'NR > d && NR < r && /rollout status deployment\/dispatch --|scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "something started the run's own dispatch again beside the fleet before the window"
grep -q 'name: DISPATCH_EMBEDDER' <<<"$(doc_of Deployment "$dep_a")" || fail "the fleet build $dep_a does not render with the stub embedder"
resolve_at=$(rline 'getent hosts') up_a=$(rline "scale deployment $dep_a --replicas 1") up_b=$(rline "scale deployment $dep_b --replicas 2")
legion_at=$(rline 'loadgen stub-legion -listen')
{ [ -n "$resolve_at" ] && [ -n "$up_a" ] && [ -n "$up_b" ] && [ -n "$legion_at" ] && ((up_a < resolve_at && up_b < resolve_at && resolve_at < legion_at)); } ||
  fail "the check that each Dispatch pod resolves the embedder's host to the stub did not come after the fleet's builds were up and before the Legion stand-in's load (builds up $up_a and $up_b, check $resolve_at, stub-legion $legion_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fleet: two build Deployments behind the one dispatch Service, each at its replicas, --drain-at scaling one build to 0 at its offset, images.json and loadgen fleet-peers for fleet.json; each build probed, the one that carries migrate started only after its migrate Job completed, with DISPATCH_MIGRATE_STEP=on and waited for on /readyz, the one that does not with neither, ready on /healthz; with the stub embedder every replay-mix starts, the run's own dispatch stays at 0 and the builds embed through the stub, each of their pods checked to resolve the embedder's host to it before any load"
}

part_replay_mix_rollback_after_ddl() {
local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_step=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
local image jobfiles probe job done_ apply scale ready dep source_ commit_down filter judge said log
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
local never_ready='eval "real_$(declare -f scale_to)"; eval "real_$(declare -f kube)"
scale_to() { real_scale_to "$@"; [ "$1 $2 $(state .dispatch_commit)" != "dispatch 1 $COMMIT_DOWN" ]; }
kube() {
  if [ "$1 $2" = "logs deployment/dispatch" ]; then echo "level=ERROR msg=\"dispatch: start\" error=\"read the title PRIVATE-7159: ERROR: no such column (SQLSTATE 42703)\""; else real_kube "$@"; fi
}'
replay_mix_setup "$tmp/root-replay-mix-rollback-after-ddl"
run_cluster replay-mix --namespace "$ns" rb --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_roll"
((RC == 0)) || fail "replay-mix --rollback-after-ddl exited $RC: $(cat "$tmp/out")"
image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_roll")
jobfiles=$(rline 'job-files')
probe=$(jobs_created migrate-probe "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
apply=$(awk -v p="${probe:-0}" 'NR > p && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
scale=$(awk -v a="${apply:-0}" 'NR > a && /scale deployment dispatch --replicas 1/ { print NR; exit }' "$fake/kubectl.log")
ready=$(awk -v s="${scale:-0}" 'NR > s && /8766\/healthz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$jobfiles" ] && [ -n "$probe" ] && [ -n "$apply" ] && [ -n "$scale" ] && [ -n "$ready" ] &&
  ((jobfiles < probe && probe < apply && apply < scale && scale < ready)); } ||
  fail "--rollback-after-ddl did not, once the run's own files were shipped, probe the older build's image $image, then render Dispatch, scale it to 1 and read its /healthz (job-files $jobfiles, probe $probe, render $apply, scale $scale, /healthz $ready)"
[ -z "$(jobs_created migrate-dispatch "$base")" ] || fail "--rollback-after-ddl ran a migrate Job for an older build whose image carries no migrate"
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $image" <<<"$dep" && ! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep"; } ||
  fail "--rollback-after-ddl did not render Dispatch with the older build's image, without DISPATCH_MIGRATE_STEP and ready on /healthz: $dep"
{ grep -qxF "          image: $image" <<<"$(doc_of Deployment dispatch-listener)" && grep -qx '  replicas: 1' <<<"$(doc_of Deployment dispatch-listener)"; } ||
  fail "--rollback-after-ddl did not roll dispatch-listener to the older build's image: $(doc_of Deployment dispatch-listener)"
[ "$(final_metrics_of "$dep")" = 1 ] || fail "--rollback-after-ddl did not render DISPATCH_FINAL_METRICS_LOG for $image, whose settings list it: $(grep -F DISPATCH_FINAL_METRICS_LOG <<<"$dep")"
jq -e --arg c "$commit_roll" --arg i "$image" '.dispatch_commit == $c and .images.dispatch == $i and .migrate_step == false' "$run_dir/state.json" >/dev/null ||
  fail "--rollback-after-ddl did not record the older build and its probe's answer: $(jq -c '{dispatch_commit, images: .images.dispatch, migrate_step}' "$run_dir/state.json")"
grep -qF "the server of $commit_roll serves the head-migrated copy (/healthz " "$tmp/out" ||
  fail "--rollback-after-ddl did not report that the older server serves, with its /healthz answer: $(cat "$tmp/out")"

for source_ in seed dump; do
  commit_down=$(printf '%.0sb' {1..39})1 filter='del(.from_snapshot)'
  [ "$source_" = seed ] || commit_down=$(printf '%.0sb' {1..39})2 filter='.from_snapshot = "copy-1"'
  jq "$filter" "$run_dir/state.json" >"$run_dir/state.json.new" && mv -- "$run_dir/state.json.new" "$run_dir/state.json"
  base=$(wc -l <"$fake/kubectl.log")
  COMMIT_DOWN=$commit_down run_cluster_override "$never_ready" replay-mix --namespace "$ns" "down-$source_" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_down"
  ((RC == 0)) || fail "replay-mix --rollback-after-ddl of a server that is never ready exited $RC: $(tail -n 5 "$tmp/out")"
  jobfiles=$(sed -n "$(rline 'job-files')p" "$fake/kubectl.log") judge=$(sed -n "$(rline 'loadgen judge-input')p" "$fake/kubectl.log")
  said=$(grep -F "the server of $commit_down does NOT serve the head-migrated copy" "$tmp/out") || fail "--rollback-after-ddl did not say that its server is not ready: $(tail -n 5 "$tmp/out")"
  if [ "$source_" = seed ]; then
    { [[ $said == *'PRIVATE-7159'* && $jobfiles == *' outbox-dump.json goroutines-*.log '* ]] && [[ $judge != *-no-statement-text* ]]; } ||
      fail "on a database from no dump, replay-mix lost the server's own lines, the goroutines logs or the statements' text: $said: $jobfiles: $judge"
  else
    log=$run_dir/logs/rollback-$commit_down.log
    { ! grep -qF PRIVATE-7159 "$tmp/out" && [[ $said == *"the refusal it logged: class schema-or-permission, stage replay-mix, image "*"; its private log is $log"* ]] &&
      grep -qF PRIVATE-7159 "$log" && [ "$(stat -c %a "$log")" = 600 ]; } ||
      fail "on a dump's database, --rollback-after-ddl printed its server's lines, or did not keep them in $log: $said: $(ls -l "$log" 2>&1)"
    { [[ $jobfiles == *' outbox-dump.json '* && $jobfiles != *goroutines* ]] && [[ $judge == *' -no-statement-text'* ]]; } ||
      fail "on a dump's database, job-files ships the Dispatch containers' logs, or judge-input keeps the statements' text: $jobfiles: $judge"
  fi
done
jq 'del(.from_snapshot)' "$run_dir/state.json" >"$run_dir/state.json.new" && mv -- "$run_dir/state.json.new" "$run_dir/state.json"
pass "after a replay-mix whose --rollback-after-ddl server is never ready, a run on a dump's database prints the class of what that server logged and its private log, and ships neither the Dispatch containers' logs nor a statement's text; a run on a database from no dump prints and ships them"

base=$(wc -l <"$fake/kubectl.log")
image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_step")
FAKE_MIGRATE_IMAGE=$(image_digest_of "$commit_step") FAKE_NO_FINAL_METRICS_IMAGE=$(image_digest_of "$commit_step") run_cluster replay-mix --namespace "$ns" rb-step --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_step"
((RC == 0)) || fail "replay-mix --rollback-after-ddl of a build that carries migrate exited $RC: $(cat "$tmp/out")"
jobfiles=$(rline 'job-files')
probe=$(jobs_created migrate-probe "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
job=$(jobs_created migrate-dispatch "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
done_=$(job_event poll migrate-dispatch "${job:-0}" Complete)
apply=$(awk -v d="${done_:-0}" 'NR > d && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
scale=$(awk -v a="${apply:-0}" 'NR > a && /scale deployment dispatch --replicas 1/ { print NR; exit }' "$fake/kubectl.log")
ready=$(awk -v s="${scale:-0}" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$jobfiles" ] && [ -n "$probe" ] && [ -n "$job" ] && [ -n "$done_" ] && [ -n "$apply" ] && [ -n "$scale" ] && [ -n "$ready" ] &&
  ((jobfiles < probe && probe < job && job < done_ && done_ < apply && apply < scale && scale < ready)); } ||
  fail "--rollback-after-ddl did not, once the run's own files were shipped, probe the older build's image $image, run its migrate Job of that image and see it complete, and only then render Dispatch, scale it to 1 and wait on /readyz (job-files $jobfiles, probe $probe, Job $job, complete $done_, render $apply, scale $scale, /readyz $ready)"
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $image" <<<"$dep" && grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "--rollback-after-ddl did not render Dispatch with the older build's image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
{ [ -z "$(final_metrics_of "$dep")" ] && [ -z "$(final_metrics_of "$(doc_of Job migrate-dispatch "$fake/jobs.yaml" "$image")")" ]; } ||
  fail "--rollback-after-ddl rendered DISPATCH_FINAL_METRICS_LOG into the Deployment or migrate Job of $image, whose settings list none: $(grep -F DISPATCH_FINAL_METRICS_LOG "$fake/jobs.yaml" "$fake/applied.yaml" | tail -n 4)"
jq -e --arg c "$commit_step" '.dispatch_commit == $c and .migrate_step == true' "$run_dir/state.json" >/dev/null ||
  fail "--rollback-after-ddl did not record the older build that carries migrate: $(jq -c '{dispatch_commit, migrate_step}' "$run_dir/state.json")"
grep -qF "the server of $commit_step serves the head-migrated copy (/readyz " "$tmp/out" ||
  fail "--rollback-after-ddl did not report that the older server serves, with its /readyz answer: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --rollback-after-ddl exited $RC: $(cat "$tmp/out")"
pass "replay-mix --rollback-after-ddl <sha>: once the run's own files are shipped, the older build's image is probed; one without migrate is rendered without the step's setting, scaled to 1 and read on /healthz, and one that carries it runs its migrate Job first and is rendered with DISPATCH_MIGRATE_STEP=on, scaled to 1 and waited for on /readyz; whether it serves is reported with that answer"
}

part_replay_mix_creds() {
replay_mix_setup "$tmp/root-replay-mix-creds"
run_cluster replay-mix --namespace "$ns" creds --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix (creds) exited $RC: $(cat "$tmp/out")"
for f in kubectl.log kubectl-calls.log runner-starts; do
  ! grep -qF -- "$cloudsql_pw" "$fake/$f" 2>/dev/null || fail "the clone's Secret password is in $f"
done
! grep -qF -- "$cloudsql_pw" "$tmp/out" || fail "the clone's Secret password reached the Job's log"
start=$(grep '^replay-mix-creds ' "$fake/runner-starts") || fail "the creds run started no loadgen run"
[[ $start == *"-pg-file /work/secrets/replay-mix-creds."* ]] || fail "the run does not read the DSN by -pg-file in its own secret dir: $start"
! grep -qE -- ' -pg ([^-]|$)' <<<"$start" || fail "the run passed -pg with a value on its command line: $start"
user_enc=%63%6f%70%79%75%73%65%72 pw_enc=%70%40%73%73%20%77%2f%6f%72%64%27%21
want_url="postgres:/"
want_url+="/$user_enc:$pw_enc@10.9.9.9:5432/dispatch?sslmode=require"
grep -qxF -- "replay-mix-creds pg-url 600 700 $want_url" "$fake/runner-credentials" ||
  fail "the composed pg-url is not the clone's postgres:// URL with the user and password percent-encoded: $(grep 'replay-mix-creds pg-url' "$fake/runner-credentials")"
grep -q 'replay-mix-creds dispatch-token ' "$fake/runner-credentials" || fail "the run's Dispatch token was not written in the runner"
grep -q 'replay-mix-creds listener-token ' "$fake/runner-credentials" || fail "the run's listener token was not written in the runner"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix (creds) exited $RC: $(cat "$tmp/out")"
pass "replay-mix leaves no credential in the log: the clone's Secret password is on no command line, in no runner-start and in no Job log line (runner-credentials holds it by design), the run reads the DSN and tokens by file from its own runner secret dir, and the composed pg-url is the clone's postgres:// URL with the user and password percent-encoded"
}

part_run_job() {

reset_fake
local image envimg
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
run_cluster run-job "${production_args[@]}" --name lt-20261203t010101-ab12 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- up --database cloudsql --dispatch-image "$envimg" --db-login-secret scratch1
((RC == 0)) || fail "run-job exited $RC: $(cat "$tmp/out")"
[ ! -s "$fake/kubectl.log" ] || fail "run-job made a kubectl call beside the reads of production's listeners: $(cat "$fake/kubectl.log")"
[ "$(cat "$fake/production-reads")" = "-n sessions-example get deployment envoy-listener -o json
-n dispatch-example get deployment dispatch-listener -o json" ] ||
  fail "run-job did not read each of production's two listeners once, with a get alone: $(cat "$fake/production-reads")"
yq() { PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$1"; }
local doc job; doc=$(yq "$tmp/out") || fail "run-job did not print valid YAML: $(cat "$tmp/out")"
go build -o "$tmp/sample-loadgen" ./loadtest
export LOADTEST_CLUSTER_LOADGEN=$tmp/sample-loadgen
jq -e '.apiVersion == "v1" and .kind == "List"' <<<"$doc" >/dev/null || fail "run-job did not print a v1 List: $doc"
[ "$(jq '.items | length' <<<"$doc")" = 1 ] || fail "run-job with no file args carried more than the Job: $(jq -c '[.items[].kind]' <<<"$doc")"
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
[ -n "$job" ] || fail "run-job's List names no Job: $doc"
jq -e '.apiVersion == "batch/v1"' <<<"$job" >/dev/null || fail "run-job's Job is not batch/v1: $job"
jq -e '.metadata.name == "lt-20261203t010101-ab12" and .metadata.namespace == "dispatch-scratch"' <<<"$job" >/dev/null ||
  fail "run-job's metadata is wrong: $(jq -c .metadata <<<"$job")"
jq -e '.spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 14400' <<<"$job" >/dev/null ||
  fail "run-job's backoffLimit/activeDeadlineSeconds is wrong: $(jq -c .spec <<<"$job")"
jq -e '.spec.template.spec.serviceAccountName == "dispatch-scratch-runner"
  and .spec.template.spec.automountServiceAccountToken == true
  and .spec.template.spec.restartPolicy == "Never"' <<<"$job" >/dev/null ||
  fail "run-job's pod spec does not name the ServiceAccount with its token mounted and restartPolicy Never: $(jq -c .spec.template.spec <<<"$job")"
jq -e '.spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"' <<<"$job" >/dev/null ||
  fail "run-job's pod is one the cluster autoscaler may evict to scale a node down, which ends the run: $(jq -c .spec.template.metadata <<<"$job")"
jq -e --arg i "$image" --arg e "$envimg" '.spec.template.spec.containers[0].image == $i
  and .spec.template.spec.containers[0].command == ["/usr/local/bin/cluster.sh"]
  and .spec.template.spec.containers[0].args == ["up","--database","cloudsql","--dispatch-image",$e,"--db-login-secret","scratch1"]' <<<"$job" >/dev/null ||
  fail "run-job's container does not run cluster.sh with the args after -- (including the --dispatch-image by digest): $(jq -c '.spec.template.spec.containers[0]' <<<"$job")"
jq -e '[.spec.template.spec.containers[0].env[] | select(.name == "LOADTEST_CLUSTER_IN_CLUSTER")][0].value == "1"' <<<"$job" >/dev/null ||
  fail "run-job's container does not set LOADTEST_CLUSTER_IN_CLUSTER=1 (in-cluster mode): $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e '[.spec.template.spec.containers[0].env[] | select(.name == "POD_UID")][0].valueFrom.fieldRef.fieldPath == "metadata.uid"' <<<"$job" >/dev/null ||
  fail "run-job's container does not take POD_UID from the downward API metadata.uid: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e --arg i "$LEGION_ISSUE" '[.spec.template.spec.containers[0].env[] | select(.name == "LEGION_ISSUE")][0].value == $i' <<<"$job" >/dev/null ||
  fail "run-job's container does not carry LEGION_ISSUE from the printing shell: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e '.spec.activeDeadlineSeconds as $d | [.spec.template.spec.containers[0].env[] | select(.name == "LOADTEST_JOB_DEADLINE_SECONDS")][0].value == ($d | tostring)' <<<"$job" >/dev/null ||
  fail "run-job's container does not carry the Job's activeDeadlineSeconds as LOADTEST_JOB_DEADLINE_SECONDS: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e '.spec.template.spec.containers[0].resources == {requests: {cpu: "500m", memory: "512Mi", "ephemeral-storage": "5Gi"}, limits: {cpu: "1", memory: "1Gi", "ephemeral-storage": "5Gi"}}' <<<"$job" >/dev/null ||
  fail "run-job's container does not ask for its CPU, its memory and 5Gi of ephemeral storage, which hold the Dispatch pods' logs: $(jq -c '.spec.template.spec.containers[0].resources' <<<"$job")"
[ "$(jq '[.. | objects | select(has("serviceAccountName"))] | length' <<<"$doc")" = 1 ] ||
  fail "run-job's manifest names a ServiceAccount more than once"
! grep -qiE 'secretKeyRef|BEGIN [A-Z ]*PRIVATE KEY|password:' "$tmp/out" || fail "run-job's YAML holds a secret value: $(cat "$tmp/out")"
run_job_kinds() {
  jq -e '[.items[] | "\(.apiVersion) \(.kind)"] | all(. == "batch/v1 Job" or . == "v1 ConfigMap")' <<<"$1" >/dev/null ||
    fail "run-job's List holds an item that is no batch/v1 Job or v1 ConfigMap: $(jq -c '[.items[] | [.apiVersion, .kind]]' <<<"$1")"
}
run_job_kinds "$doc"
local mixfile=$tmp/run-job-mix.json
{
  printf '{"schema": 1, "mix": "'
  head -c 900000 /dev/zero | tr '\0' x
  printf '"}\n'
} >"$mixfile"
run_cluster run-job "${production_args[@]}" --name lt-20261203t010101-cd34 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- tenfold --mix "$mixfile" --schedule "$replay_schedule_file" --schedule-start-minute 39 --warmup 5m --dump-bucket example-dump-bucket --dump-prefix dumps/2026-12-19T03:00:00Z/
((RC == 0)) || fail "run-job -- tenfold --mix exited $RC: $(cat "$tmp/out")"
doc=$(yq "$tmp/out") || fail "run-job -- tenfold --mix did not print valid YAML: $(cat "$tmp/out")"
local cm; cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
[ -n "$cm" ] || fail "run-job -- tenfold --mix printed no ConfigMap: $(jq -c '[.items[].kind]' <<<"$doc")"
[ "$(jq -r '.data.mix' <<<"$cm")" = "$(cat "$mixfile")" ] ||
  fail "the ConfigMap does not carry the mix file's bytes: its mix holds $(jq -r '.data.mix // "" | length' <<<"$cm") characters, the file $(wc -c <"$mixfile") bytes"
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
jq -e --arg cm "$(jq -r .metadata.name <<<"$cm")" '.spec.template.spec.volumes[0].configMap.name == $cm
  and .spec.template.spec.containers[0].volumeMounts[0].readOnly == true' <<<"$job" >/dev/null ||
  fail "the Job does not mount the ConfigMap read-only: $(jq -c '.spec.template.spec | {volumes, volumeMounts: .containers[0].volumeMounts}' <<<"$job")"
local mountdir; mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
[ "$mountdir" = /etc/loadtest-run-job ] || fail "run-job mounted files outside /etc/loadtest-run-job: $mountdir"
jq -e --arg p "$mountdir/mix/${mixfile##*/}" '.spec.template.spec.containers[0].args | index("--mix") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  fail "the Job's --mix arg does not keep the base name in its mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
local problems="" file_flags=(reuse-copy)
mapfile -t -O 1 file_flags < <(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  bash "$cluster" --help | grep -oE -- '--[a-z][a-z-]* FILE' | sed 's/^--//; s/ FILE$//' | sort -u |
    grep -xF -f <(tr ' ' '\n' <<<"$UP_VALUE_FLAGS $REPLAY_MIX_VALUE_FLAGS") | grep -vx ci-backfill-check
)
[ "$(printf '%s\n' "${file_flags[@]}" | grep -cxE 'mix|phase-mix|plan|schedule')" = 4 ] || fail "cluster.sh --help names not each file flag that tenfold takes as --FLAG FILE: ${file_flags[*]}"
[ "$(jq -r '.data.schedule' <<<"$cm")" = "$(cat "$replay_schedule_file")" ] ||
  problems+="the ConfigMap does not carry the schedule's bytes"$'\n'
jq -e --arg p "$mountdir/schedule/${replay_schedule_file##*/}" '.spec.template.spec.containers[0].args | index("--schedule") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  problems+="the Job's schedule path loses its base name"$'\n'
jq -e '.spec.template.spec.containers[0].args | index("--warmup") as $i | .[$i + 1] == "5m"' <<<"$job" >/dev/null ||
  problems+="the Job's args lose --warmup 5m"$'\n'
jq -e --arg p "schedule/${replay_schedule_file##*/}" '.spec.template.spec.volumes[0].configMap.items | any(.key == "schedule" and .path == $p)' <<<"$job" >/dev/null ||
  problems+="the schedule volume item does not map its unchanged key to its base name"$'\n'
[ -z "$problems" ] || fail "${problems%$'\n'}"
! grep -qF -- "$mixfile" "$tmp/out" || fail "run-job left the local mix path in the manifest: $(grep -F -- "$mixfile" "$tmp/out")"
run_job_kinds "$doc"
local chatfile=$tmp/run-job-chat-sample.json gwfile=$tmp/run-job-gateway-sample.json mwfile=$tmp/run-job-merge-window-sample.json flag file
echo '{"day": "2026-12-01", "source": "a test", "lines": ["chat"]}' >"$chatfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": ["gateway"]}' >"$gwfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": [{"message": "mw"}]}' >"$mwfile"
run_cluster run-job "${production_args[@]}" --name lt-20261203t010101-ef56 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 \
  -- tenfold --mix "$mixfile" --chat-sample "$chatfile" --gateway-sample "$gwfile" --merge-window-sample "$mwfile" --github-fake sample --dump-bucket example-dump-bucket
((RC == 0)) || fail "run-job -- tenfold --chat-sample --gateway-sample --merge-window-sample exited $RC: $(cat "$tmp/out")"
doc=$(yq "$tmp/out") || fail "run-job with the samples did not print valid YAML: $(cat "$tmp/out")"
cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
for flag in chat-sample gateway-sample merge-window-sample; do
  case $flag in
    chat-sample) file=$chatfile ;;
    gateway-sample) file=$gwfile ;;
    *) file=$mwfile ;;
  esac
  [ "$(jq -r --arg k "$flag" '.data[$k] | fromjson' <<<"$cm" | jq -Sc .)" = "$(jq -Sc '.lines |= map(if type == "object" then {time,message,duration} else . end)' "$file")" ] ||
    fail "the Job's ConfigMap does not carry the filtered --$flag timing fields"
  jq -e --arg f "--$flag" --arg p "$mountdir/$flag/${file##*/}" '.spec.template.spec.containers[0].args | index($f) as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
    fail "the Job's --$flag arg loses the original sample's base name: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
  jq -e --arg f "$flag" --arg p "$flag/${file##*/}" '.spec.template.spec.volumes[0].configMap.items | any(.key == $f and .path == $p)' <<<"$job" >/dev/null ||
    fail "the Job's --$flag volume item loses the original sample's base name"
done
local costs=$tmp/run-job-graphql-costs.json
printf '[\r\n  {"kind":"synthetic","query_sha256":"%064d","cost":7,"source":"synthetic wrapper fixture"}\r\n]\r\n\r\n' 0 >"$costs"
run_cluster run-job "${production_args[@]}" --name graphql-costs --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --github-fake sample --github-fake-graphql-costs "$costs"
((RC == 0)) || fail "run-job could not carry GraphQL costs: $(cat "$tmp/out")"
jq -j '.items[] | select(.kind == "ConfigMap")
  | if .binaryData["github-fake-graphql-costs"] != null then .binaryData["github-fake-graphql-costs"] else .data["github-fake-graphql-costs"] | @base64 end' \
  "$tmp/out" | base64 -d >"$tmp/run-job-graphql-costs-mounted.json"
cmp -s "$costs" "$tmp/run-job-graphql-costs-mounted.json" || fail "run-job changed the GraphQL costs file's bytes"
jq -e --arg p "$mountdir/github-fake-graphql-costs/${costs##*/}" '
  .items[] | select(.kind == "Job") | .spec.template.spec as $pod
  | ($pod.containers[0].args | index("--github-fake-graphql-costs") as $i | .[$i + 1] == $p)
    and ($pod.containers[0].volumeMounts | any(.name == "run-job-files" and .readOnly == true))
    and ($pod.volumes[0].configMap.items | any(.key == "github-fake-graphql-costs" and .path == ("github-fake-graphql-costs/" + ($p | split("/") | last))))' \
  "$tmp/out" >/dev/null || fail "run-job did not mount and forward GraphQL costs under their flag and original base name"
local -a all_files=(tenfold)
local all_input=$tmp/all-file-input.json
printf '%s\n' '{"day":"2026-11-30","source":"test","lines":["timing"]}' >"$all_input"
for flag in "${file_flags[@]}"; do
  all_files+=("--$flag" "$all_input")
done
run_cluster run-job "${production_args[@]}" --name all-files --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- "${all_files[@]}"
((RC == 0)) || fail "run-job carrying every file flag exited $RC: $(cat "$tmp/out")"
for flag in "${file_flags[@]}"; do
  jq -e --arg f "--$flag" --arg p "$mountdir/$flag/${all_input##*/}" '.items[] | select(.kind == "Job") | .spec.template.spec.containers[0].args | index($f) as $i | .[$i + 1] == $p' "$tmp/out" >/dev/null ||
    fail "run-job's --$flag path loses its declared base name"
  jq -e --arg f "$flag" --arg p "$flag/${all_input##*/}" '.items[] | select(.kind == "Job") | .spec.template.spec.volumes[0].configMap.items | any(.key == $f and .path == $p)' "$tmp/out" >/dev/null ||
    fail "run-job's --$flag volume item does not map its key to its declared base name"
done
local raw=$tmp/raw-chat.json source_before
printf '%s\n' '{"day":"2026-11-30","from":"2026-11-30T04:00:00Z","to":"2026-12-01T04:00:00Z","source":"operator","lines":["time=2026-11-30T10:00:00Z msg=\"going: the short answer\" steps=\"model 0-1\" caller=private address=private peer=private user_agent=private"]}' >"$raw"
source_before=$(sha256sum "$raw")
run_cluster run-job "${production_args[@]}" --name privacy --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- up --chat-sample "$raw"
((RC == 0)) || fail "run-job could not filter the raw sample: $(cat "$tmp/out")"
! grep -q private "$tmp/out" || fail "raw sample fields reached the ConfigMap"
jq -e '.items[] | select(.kind == "ConfigMap") | .data["chat-sample"] | fromjson | .from == "2026-11-30T04:00:00Z" and (.lines[0] | contains("steps="))' "$tmp/out" >/dev/null ||
  fail "filtered sample lost its window or timing fields"
[ "$(sha256sum "$raw")" = "$source_before" ] || fail "sample filtering rewrote the operator input"
FAKE_SAMPLE_FILTER_REFUSE=1 run_cluster run-job "${production_args[@]}" --name privacy --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- up --chat-sample "$raw"
{ ((RC != 0)) && ! grep -q '"kind":' "$tmp/out" && ! grep -q private "$tmp/out"; } ||
  fail "run-job printed a manifest or the refused sample after filtering failed: $(cat "$tmp/out")"
local bigmix=$tmp/run-job-bigmix.json
head -c 1048577 /dev/zero | tr '\0' x >"$bigmix"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$bigmix" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job accepted a --mix file over the ConfigMap's 1 MiB limit"
grep -qF '1 MiB' "$tmp/out" || fail "run-job's refusal of an over-limit file does not name the limit: $(cat "$tmp/out")"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --schedule "$bigmix"
{ ((RC != 0)) && grep -qF -- '--schedule' "$tmp/out" && grep -qF '1 MiB' "$tmp/out"; } ||
  fail "run-job accepted a schedule over 1 MiB or did not name its limit"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 up
((RC != 0)) || fail "run-job accepted args with no -- separator"
grep -qF -- '--' "$tmp/out" || fail "run-job's refusal of a missing -- does not name it: $(cat "$tmp/out")"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image not-a-digest --active-deadline-seconds 10 -- up
((RC != 0)) || fail "run-job accepted an --image that is not a digest"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" -- up
((RC != 0)) || fail "run-job accepted a missing --active-deadline-seconds"
run_job_sizes() {
  rm -f -- "$fake/production-reads"
  run_cluster run-job --name sizes --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 "$@"
}
run_job_refuses() {
  local what=$1 want
  shift
  { ((RC != 0)) && ! grep -q '"kind":' "$tmp/out"; } || fail "run-job printed a manifest for $what: exit $RC: $(tail -n 3 "$tmp/out")"
  for want in "$@"; do
    grep -qF -- "$want" "$tmp/out" || fail "run-job's refusal of $what does not say '$want': $(cat "$tmp/out")"
  done
}
FAKE_PRODUCTION_LISTENER="4 6Gi" FAKE_PRODUCTION_DISPATCH_LISTENER="500m 2Gi" run_job_sizes "${production_args[@]}" -- up
run_job_refuses "listeners smaller than production's" \
  "production's deployment envoy-listener has cpu 4 in requests and 4 in limits, and the copy's listener would have 2: give --listener-cpu 4 after --" \
  "production's deployment envoy-listener has memory 6Gi in requests and 6Gi in limits, and the copy's listener would have 3Gi: give --listener-memory 6Gi after --" \
  "production's deployment dispatch-listener has memory 2Gi in requests and 2Gi in limits, and the copy's dispatch-listener would have 1Gi: give --dispatch-listener-memory 2Gi after --"
! grep -qF -- '--dispatch-listener-cpu' "$tmp/out" || fail "run-job's refusal names a size that is production's: $(cat "$tmp/out")"
FAKE_PRODUCTION_LISTENER="4 6Gi" FAKE_PRODUCTION_DISPATCH_LISTENER="500m 2Gi" run_job_sizes "${production_args[@]}" \
  -- tenfold --listener-cpu 4 --listener-memory 6Gi --dispatch-listener-memory 2Gi
{ ((RC == 0)) && jq -e '.items[0].spec.template.spec.containers[0].args == ["tenfold", "--listener-cpu", "4", "--listener-memory", "6Gi", "--dispatch-listener-memory", "2Gi"]' "$tmp/out" >/dev/null; } ||
  fail "run-job refused the sizes production has, or did not hand them to the Job: exit $RC: $(cat "$tmp/out")"
FAKE_PRODUCTION_LISTENER="2000m 3072Mi" FAKE_PRODUCTION_DISPATCH_LISTENER="0.5 1024Mi" run_job_sizes "${production_args[@]}" --production-context context-example -- all
((RC == 0)) || fail "run-job took production's sizes written another way for other sizes: $(cat "$tmp/out")"
[ "$(grep -c -- ' --context context-example$' "$fake/production-reads")" = 2 ] ||
  fail "run-job did not read both listeners through --production-context: $(cat "$fake/production-reads")"
FAKE_PRODUCTION_REFUSED=1 run_job_sizes "${production_args[@]}" -- up
run_job_refuses "a production it may not read" "deployments.apps is forbidden" "could not read production's deployment envoy-listener in sessions-example" "--production-unread"
run_job_sizes -- up
run_job_refuses "a run whose production is not named" "--production-listener-namespace" "--production-dispatch-namespace" "--production-unread"
run_job_sizes "${production_args[@]}" --production-unread "no access from this pod" -- up
run_job_refuses "a read and the reason for none" "--production-unread was given with --production-listener-namespace"
run_job_sizes "${production_args[@]}" -- up --listener-cpu 2 --listener-cpu 4
run_job_refuses "a size given twice" "run-job: --listener-cpu appears twice in the cluster.sh args"
run_job_sizes "${production_args[@]}" -- up --listener-memory 3
run_job_refuses "a size of another form" "run-job: --listener-memory '3' is not a whole number of Gi from 1 to 96"
run_job_sizes --production-unread "no access from this pod" -- up
{ ((RC == 0)) && [ ! -e "$fake/production-reads" ] && grep -qF 'run-job: production'"'"'s listeners were not read, so their sizes are unchecked: no access from this pod' "$tmp/out" &&
  sed -n '/^{/,$p' "$tmp/out" | jq -e '.items[0].metadata.annotations == {"dispatch-loadtest/production-listeners-unread": "no access from this pod"}' >/dev/null; } ||
  fail "run-job --production-unread read production, or printed a Job that does not carry the reason: exit $RC: $(cat "$tmp/out")"
run_job_sizes -- status --namespace "$ns"
{ ((RC == 0)) && [ ! -e "$fake/production-reads" ]; } || fail "run-job held a command that starts no listener to production's sizes: exit $RC: $(cat "$tmp/out")"
pass "run-job reads production's two listeners before it prints a Job that starts a copy's, refuses each size that differs, naming both sizes and the option to give, takes the same size written another way, and refuses a production it cannot read unless --production-unread states why, which the printed Job carries"
run_cluster status --namespace "$ns"
((RC == 0)) || fail "status in the run-job part exited $RC: $(cat "$tmp/out")"
pass "run-job prints a v1 List in --namespace carrying a batch/v1 Job that runs cluster.sh <args...> in in-cluster mode, with serviceAccountName dispatch-scratch-runner (the one ServiceAccount) and its token mounted, backoffLimit 0, restartPolicy Never, the operator's activeDeadlineSeconds, POD_UID from the downward API, LEGION_ISSUE from the printing shell, the --image and resources for cluster.sh alone, and no secret value; it carries each local file flag's file, --schedule among them, in a ConfigMap mounted read-only under its flag's key, with the command line rewritten to /etc/loadtest-run-job/<flag>/<basename> and the volume item's path <flag>/<basename>, refuses a file over 1 MiB, holds no kind but a batch/v1 Job and a v1 ConfigMap, makes no kubectl call and refuses a missing --, a bad image and a missing deadline"
}

part_incluster_up() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-incluster-up
local incluster_loadgen=$tmp/incluster-loadgen
go build -o "$incluster_loadgen" ./loadtest
chmod +x "$incluster_loadgen"
local incluster_fixturebuckets=$tmp/incluster-fixturebuckets
go build -o "$incluster_fixturebuckets" ./internal/testnats/cmd/fixturebuckets
reset_fake
local envimg; envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
local listenerimg; listenerimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'c%.0s' {1..64})
local natsimg; natsimg=registry.example.com/hub/nats@sha256:$(printf 'e%.0s' {1..64})
rm -f "$fake/gh.log"
: >"$fake/go.log"
: >"$fake/curl.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image "$listenerimg" --nats-image "$natsimg" "${cloudsql_args[@]}"
((RC == 0)) || fail "up in in-cluster mode exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
[ ! -s "$fake/gh.log" ] || fail "up in in-cluster mode called gh: $(cat "$fake/gh.log")"
[ ! -s "$fake/git.log" ] || fail "up in in-cluster mode called git: $(cat "$fake/git.log")"
[ ! -s "$fake/go-dispatch.log" ] || fail "up in in-cluster mode built the stored-order checker: $(cat "$fake/go-dispatch.log")"
! grep -q '/manifests/' "$fake/curl.log" || fail "up in in-cluster mode read a registry: $(grep -m1 '/manifests/' "$fake/curl.log")"
[ "$(jq -r .images.listener "$run_dir/state.json")" = "$listenerimg" ] || fail "state.json does not record the --listener-image by its digest: $(jq -r .images.listener "$run_dir/state.json")"
! grep -qE -- '--kubeconfig|--context' "$fake/kubectl.log" || fail "up in in-cluster mode passed a kubeconfig or --context: $(grep -nE -- '--kubeconfig|--context' "$fake/kubectl.log" | head -n1)"
jq -e '.in_cluster == true' "$run_dir/state.json" >/dev/null || fail "state.json does not record in_cluster true: $(jq -c '{in_cluster, production_repo}' "$run_dir/state.json")"
[ "$(jq -r .images.nats "$run_dir/state.json")" = "$natsimg" ] && grep -qxF "        image: $natsimg" "$fake/applied.yaml" ||
  fail "in-cluster up does not run and record the --nats-image: $(jq -r .images.nats "$run_dir/state.json"), $(grep 'image: .*/nats@' "$fake/applied.yaml")"
[ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$envimg" ] || fail "state.json does not record the --dispatch-image by digest: $(jq -r .images.dispatch "$run_dir/state.json")"
jq -e '.stored_order == null' "$run_dir/state.json" >/dev/null || fail "in-cluster up recorded a stored_order checker: $(jq -c .stored_order "$run_dir/state.json")"
[ ! -e "$run_dir/envoy-dispatch" ] || fail "in-cluster up staged a stored-order checker binary"
! grep -q -- "cp $run_dir/envoy-dispatch " "$fake/kubectl.log" || fail "in-cluster up copied a stored-order checker into the runner"
cmp -s "$incluster_loadgen" "$run_dir/loadgen" || fail "the run's loadgen is not the baked in-cluster loadgen"
cmp -s "$incluster_fixturebuckets" "$run_dir/fixturebuckets" || fail "the run's fixturebuckets is not the baked in-cluster one"
! grep -q 'fixturebuckets' "$fake/go.log" 2>/dev/null || fail "up in in-cluster mode built fixturebuckets: $(cat "$fake/go.log")"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "in-cluster up ran no target guard: $(cat "$fake/guard-runs" 2>/dev/null)"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "in-cluster up scaled Dispatch above 0"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  FAKE_RC_FAIL_JOB=seed run_cluster seed --namespace "$ns"
{ ((RC != 0)) && grep -qF "loadgen seed ended with 1; see $run_dir/logs/seed.log" "$tmp/out" &&
  grep -qF "$run_dir/logs/seed.log is private and is not printed: class unclassified, stage seed, image $envimg, at " "$tmp/out"; } ||
  fail "in-cluster seed's stop did not name the class, stage and image of the failure its log holds (exit $RC): $(cat "$tmp/out")"
FAKE_RC_FAIL_JOB=seed run_cluster seed --namespace "$ns"
{ ((RC != 0)) && grep -qF "loadgen seed ended with 1" "$tmp/out" && ! grep -qF 'is private and is not printed' "$tmp/out"; } ||
  fail "seed's stop outside in-cluster mode named a log's facts or did not stop (exit $RC): $(cat "$tmp/out")"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets CLUSTER_TEST_JQ_FAULT='.hub_claim_gi' \
  run_cluster_override "$jq_fault" replay-mix --namespace "$ns" sf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix sf: reading the hub's claim from $run_dir/state.json failed" "$tmp/out" &&
  ! grep -qF "$(jq -r .secrets.pg_password "$run_dir/state.json")" "$tmp/out" && ! grep -qF 'the last 40 lines of' "$tmp/out"; } ||
  fail "in-cluster, a stop that names state.json printed its lines or did not stop (exit $RC): $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-image "$envimg" "${cloudsql_args[@]}"
((RC != 0)) || fail "up accepted --dispatch-image outside in-cluster mode"
grep -qF 'in-cluster mode' "$tmp/out" || fail "up's refusal of --dispatch-image outside in-cluster mode does not say so: $(cat "$tmp/out")"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image "$listenerimg" --stored-order-source "$commit_ok" "${cloudsql_args[@]}"
((RC != 0)) || fail "in-cluster up accepted --stored-order-source"
: >"$fake/curl.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image ghcr.io/cybermonklabs/legion/envoy:listener "${cloudsql_args[@]}"
((RC != 0)) || fail "in-cluster up accepted a --listener-image with no digest"
grep -qF "image 'ghcr.io/cybermonklabs/legion/envoy:listener' names no digest" "$tmp/out" || fail "in-cluster up's refusal of a listener image with no digest does not name it: $(cat "$tmp/out")"
! grep -q '/manifests/' "$fake/curl.log" || fail "in-cluster up read a registry for a listener image with no digest: $(grep -m1 '/manifests/' "$fake/curl.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the in-cluster run exited $RC: $(cat "$tmp/out")"
pass "up in in-cluster mode runs on the pod's ServiceAccount token (no kubeconfig, no --context), reads no gh, reads no registry (every image by its own digest, the --listener-image's recorded as given), builds no checker and runs no git, takes the head's image by digest as --dispatch-image and the hub's as --nats-image and requires --listener-image, uses the baked loadgen and fixturebuckets, records in_cluster true, stages no stored-order checker, still runs the target guard before any scale, prints the last lines of each log of the run a stop names, which outside the mode it names alone, and refuses --dispatch-image outside the mode, --stored-order-source inside it, and inside it an image with no digest, by name and with no registry read"
}

reuse_up() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  export "${dsn_sentinel_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
  ((RC == 0)) || fail "reuse setup: up --database cloudsql exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  reuse_file=$tmp/reuse-copy.json
  jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
  rm -f "$fake/guard-runs"
}

part_reuse() {

reuse_up "$tmp/root-reuse"
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects ACME,BETA
((RC == 0)) || fail "start --reuse-copy exited $RC: $(cat "$tmp/out")"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "start --reuse-copy ran no target guard: $(cat "$fake/guard-runs" 2>/dev/null)"
# shellcheck disable=SC2016 # The recorded command retains its positional parameter literally.
grep -qE -- '-private-projects "\$2" -copy-id "\$1" sh copy-20261201T040000Z-m10 ACME,BETA$' "$fake/reuse-checks" || fail "start --reuse-copy did not check the file's copy-id and the call's private projects: $(cat "$fake/reuse-checks" 2>/dev/null)"
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "start --reuse-copy did not scale the copy's Dispatch to 1"
guard_at=$(grep -n 'copy -check-target' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
check_at=$(grep -n 'copy -check-complete' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
scale_at=$(grep -n 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$guard_at" ] && [ -n "$check_at" ] && [ -n "$scale_at" ] && ((guard_at < check_at && check_at < scale_at)) ||
  fail "start --reuse-copy's order is not guard, completeness check, scale (lines $guard_at, $check_at, $scale_at)"
listener_up_before_dispatch 0 ||
  fail "start --reuse-copy on a database outside the pod, whose up started no listener, did not scale the listener to 1 and read ENVOY_NOTIFICATIONS before it scaled Dispatch up (kubectl.log: $(listener_lines 0))"
grep -q '^reuse-seed-finish setsid sh -c' "$fake/runner-starts" || fail "start --reuse-copy started no runner job reuse-seed-finish: $(cut -d' ' -f1-4 "$fake/runner-starts")"
grep -qE '/work/loadgen seed-finish -pg-file .* -skip-tree-fill' "$fake/runner-starts" ||
  fail "start --reuse-copy's reuse-seed-finish is not loadgen seed-finish -pg-file -skip-tree-fill: $(grep -- /work/loadgen "$fake/runner-starts")"
healthz_at=$(grep -n 'http://127.0.0.1:8766/healthz' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
finish_at=$(grep -n 'sh reuse-seed-finish setsid sh -c' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
waited_at=$(grep -n 'cat /work/logs/reuse-seed-finish.rc' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$healthz_at" ] && [ -n "$finish_at" ] && [ -n "$waited_at" ] && ((scale_at < healthz_at && healthz_at < finish_at && finish_at < waited_at)) ||
  fail "start --reuse-copy's order is not scale, /healthz, seed-finish's start, its wait (lines $scale_at, $healthz_at, $finish_at, $waited_at)"
finish_note_at=$(grep -n 'start --reuse-copy: finishing the seed on copy' "$tmp/out" | head -n1 | cut -d: -f1)
ready_note_at=$(grep -n "start --reuse-copy: the copy's Dispatch is up on copy" "$tmp/out" | head -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$finish_note_at" ] && [ -n "$ready_note_at" ] && ((finish_note_at < ready_note_at)) ||
  fail "start --reuse-copy said the copy is ready (line $ready_note_at of its output) before it finished the seed (line $finish_note_at): $(cat "$tmp/out")"
writers=$(grep -oE 'loadgen copy -[a-z-]+' "$fake/kubectl.log" | { grep -vE -- '-check-(target|complete)$' || true; } | sort -u)
[ -z "$writers" ] || fail "start --reuse-copy ran a loadgen copy that writes copy.json, and with it the copy's ready_at: $writers"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after start --reuse-copy exited $RC: $(cat "$tmp/out")"
pass "start --reuse-copy guards the target, checks the copy.json's copy-id is a complete copy on the run's database, and only then starts the listener, reads ENVOY_NOTIFICATIONS and scales Dispatch up; once Dispatch serves it runs loadgen seed-finish and waits for it before it says the copy is ready; it runs no loadgen copy that writes copy.json"
}

part_reuse_foreign() {

reuse_up "$tmp/root-reuse-foreign"
local malformed=$tmp/reuse-copy-malformed.json invalid
for invalid in '""' '7' 'null' '[]'; do
  jq --argjson id "$invalid" '.copy_id = $id' "$reuse_file" >"$malformed"
  run_cluster start --namespace "$ns" --reuse-copy "$malformed" --private-projects ACME,BETA
  ((RC != 0)) || fail "start --reuse-copy accepted a copy record without a nonempty string ID"
  { [ ! -s "$fake/reuse-checks" ] && [ ! -s "$fake/guard-runs" ] && ! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log"; } ||
    fail "start --reuse-copy ran a check or scaled Dispatch for a malformed copy ID"
done
FAKE_REUSE=foreign run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects ACME,BETA
((RC == 1)) || fail "start --reuse-copy of a foreign copy exited $RC, not 1: $(cat "$tmp/out")"
[ -s "$fake/reuse-checks" ] || fail "start --reuse-copy ran no completeness check"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "start --reuse-copy scaled Dispatch above 0 on a foreign copy: $(grep 'scale deployment dispatch' "$fake/kubectl.log")"
grep -qiF 'not a complete copy' "$tmp/out" || fail "start --reuse-copy's refusal does not say the copy is not complete: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused start exited $RC: $(cat "$tmp/out")"
pass "start --reuse-copy rejects malformed copy IDs before checks and refuses foreign or unfinished copies without starting Dispatch"
}

part_tenfold() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold
export FAKE_FAST_SLEEP=$replay_fast_sleep
export "${pod_dsn_env[@]}"
local mix_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf "${embed_args[@]}")
local fimg fake_args dump_args=(--dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20 --private-projects "ACME,BETA")
fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
fake_args=(--github-fake sample --github-fake-image "$fimg"
  --merge-window-no-record "the test's merge window worker has no record of the day"
  --webhook-no-record "the test's day holds no delivery")
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${dump_args[@]}" "${mix_args[@]}"
{ ((RC != 0)) && grep -qF -- "--github-fake" "$tmp/out"; } ||
  fail "tenfold on production's data without --github-fake did not refuse naming --github-fake: exit $RC: $(cat "$tmp/out")"
{ [ ! -s "$fake/kubectl.log" ] && [ ! -s "$fake/gh.log" ] && [ ! -e "$LOADTEST_CLUSTER_ROOT" ]; } ||
  fail "tenfold on production's data without --github-fake reached Kubernetes, GitHub or created its run directory"
for bad in "--private-projects ACME,BETA|--dump-bucket <bucket> is required" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --recovery-point $copy_recovery|--recovery-point is for a source no restore loaded" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --build-start $copy_build_start|--build-start is for a source no restore loaded" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --reuse-copy $replay_mix_file|--reuse-copy reuses a finished copy on a database outside the pod" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --merges-per-day 1450|--merges-per-day merges the open heads the GitHub fake's run seeds, so it needs --github-fake" \
  "${cloudsql_args[*]} --dump-bucket $restore_bucket --private-projects ACME,BETA --recovery-point $copy_recovery|a database outside the pod is not restored" \
  "${cloudsql_args[*]} --github-fake sample --github-fake-image $fimg --private-projects ACME,BETA --recovery-point $copy_recovery|--build-start <RFC3339 UTC> is required" \
  "${dump_args[*]} --github-fake sample --github-fake-image $fimg --multiple 5 --background-multiple 10 --phase-duration 5m --embed-pending 1500|tenfold: --background-multiple 10 is above the copy's multiple 5 (--multiple)" \
  "${dump_args[*]} --github-fake sample --github-fake-image $fimg|needs --webhook-rates FILE, the named day's deliveries to production's listener, or --webhook-no-record WHY" \
  "${dump_args[*]} ${fake_args[*]:0:4} --webhook-no-record none --merge-window-no-record none --background-multiple 10 --phase-duration 3h --embed-pending 1500 --nats-volume 40Gi|tenfold: --nats-volume 40Gi is below 47Gi: its window of" \
  "${dump_args[*]} --webhook-no-record none|tenfold: production's data needs --github-fake"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}" "${mix_args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "tenfold created something before refusing ${bad%%|*}"
done
jq '{day, source, lines}' "$legion_sample" >"$tmp/tenfold-legion-utc.json"
run_cluster tenfold "${up_args[@]/$legion_sample/$tmp/tenfold-legion-utc.json}" --dispatch-commit "$commit_ok" "${dump_args[@]}" "${fake_args[@]}" "${mix_args[@]}"
{ ((RC != 0)) && grep -qF -- "up: --legion-sample '$tmp/tenfold-legion-utc.json' is of 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z, not of the mix's named day, 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z (--mix '$replay_mix_file')" "$tmp/out"; } ||
  fail "tenfold took a Legion sample of the mix's UTC date: $(tail -n 3 "$tmp/out")"
no_create || fail "tenfold created something before refusing a sample of another day than the mix's"

local big_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 14h --probe both --name tf "${embed_args[@]}")
jq -n '{apiVersion: "v1", kind: "List", items: [{metadata: {name: "dispatch-scratch"},
  status: {hard: {"requests.storage": "7032Gi"}, used: {"requests.storage": "0"}}}]}' >"$tmp/quota-tenfold.json"
FAKE_QUOTA_JSON=$tmp/quota-tenfold.json run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20 \
  --private-projects ACME,BETA "${fake_args[@]}" "${big_args[@]}"
{ ((RC != 0)) && grep -qF "up: the run's claims (data-postgres-0 6426Gi, nats-js-nats-0 214Gi, nats-js-nats-1 214Gi, nats-js-nats-2 214Gi, the restore Job's stage 20Gi: 7088Gi) do not fit quota dispatch-scratch's requests.storage: 7032Gi hard, 0Gi used, 7032Gi free; nothing was created; its window of 30 + 50400 s at --rate-multiple 10 and its pre-window phase of 0 s at --background-multiple 0 write 364140 B/s × (10 × (30 + 50400) + 0 × 0) = 183635802000 B (171.0 GiB) into each hub pod, which under the store watch's 80% stop line need a claim of 214Gi" "$tmp/out"; } ||
  fail "tenfold took hub claims for a 14 h window and its restore's stage that the quota cannot hold beside its Postgres claim: $(cat "$tmp/out")"
no_create || fail "tenfold created something before refusing hub claims the quota cannot hold"
export FAKE_LOADGEN_FAIL=schedule-check
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20 \
  --private-projects ACME,BETA "${fake_args[@]}" "${mix_args[@]}" --schedule "$replay_schedule_file" --schedule-start-minute 39
unset FAKE_LOADGEN_FAIL
{ ((RC != 0)) && grep -qF "tenfold: loadgen schedule-check refused --schedule '$replay_schedule_file'; nothing was started: fake loadgen: schedule-check failed" "$tmp/out"; } ||
  fail "tenfold went on past its loadgen's refusal of the schedule: exit $RC: $(tail -n 3 "$tmp/out")"
grep -qxF -- "schedule-check -schedule $replay_schedule_file -schedule-start-minute 39 -duration 2m -mix $replay_mix_file -mix-hour peak" "$fake/loadgen.log" ||
  fail "tenfold did not give loadgen schedule-check the run's schedule, window, mix and hour: $(grep '^schedule-check' "$fake/loadgen.log")"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold created something or took the lock before loadgen schedule-check refused its schedule"
local before=0 from
[ ! -f "$fake/kubectl.log" ] || before=$(wc -l <"$fake/kubectl.log")
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20 \
  --private-projects ACME,BETA "${fake_args[@]}" "${mix_args[@]}" --accept-dump "$restore_snapshot" --accept-dump-reason "the first run's dump"
((RC == 0)) || fail "tenfold exited $RC: $(cat "$tmp/out")"
grep -qF -- " -copy-id" "$fake/runner-starts" && grep -qF -- " -accept-dump $restore_snapshot -accept-dump-reason 'the first run'\\''s dump'" "$fake/runner-starts" ||
  fail "tenfold's multiply does not take the accepted dump: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
[ "$(paste -sd' ' "$fake/max-wal-sizes")" = "1504MB 32GB 32GB 1504MB" ] ||
  fail "tenfold did not raise max_wal_size for the restore and the multiply alone: $(paste -sd' ' "$fake/max-wal-sizes")"
awk '/alter system set max_wal_size = .32GB/ { raised = NR } /copy-multiply/ && !multiply { multiply = NR } /alter system set max_wal_size = .1504MB/ { lowered = NR }
  /as tier\(name, want\)/ { checked = NR } lowered && checked > lowered && /scale deployment dispatch --replicas [1-9]/ { started = NR }
  END { exit !(raised < multiply && multiply < lowered && started) }' "$fake/kubectl.log" ||
  fail "tenfold did not set production's max_wal_size and check the tier's settings between the multiply and Dispatch's start: $(grep -nE 'max_wal_size|as tier|copy-multiply|scale deployment dispatch' "$fake/kubectl.log" | cut -c1-160)"
awk -v b="$before" 'NR <= b { next }
  /alter role dispatch set log_parameter_max_length = 0; alter role dispatch set log_parameter_max_length_on_error = 0/ { set[++n] = NR }
  /current_setting\(.log_parameter_max_length.\)/ && / -d dispatch / { read_at[++m] = NR }
  /current_setting\(.log_parameter_max_length.\)/ && / -d dispatch_rank / { rank = NR }
  /exec -i restore-q8x4m -c restore/ && !load { load = NR }
  / pg-log-end \/private-log\// && !log_at { log_at = NR }
  / sh copy-rank-make / && !make { make = NR }
  /scale deployment dispatch-rank --replicas 1/ { start = NR }
  END { exit !(n == 2 && m == 2 && set[1] < read_at[1] && read_at[1] < load && set[2] < read_at[2] && read_at[2] < log_at && log_at < make && make < rank && rank < start) }' "$fake/kubectl.log" ||
  fail "tenfold did not set role dispatch's log settings to 0 and read them on a new connection before the load and before the copy's log is read, then on dispatch_rank before its server starts: $(grep -nE 'log_parameter|exec -i restore|copy-rank-make|pg-log-end|deployment dispatch-rank' "$fake/kubectl.log" | cut -c1-200)"
{ grep -qxF '            - log_min_duration_statement=1s' "$fake/applied.yaml" && ! grep -q 'log_min_duration_statement' "$fake/kubectl.log"; } ||
  fail "tenfold's Postgres does not log its statements of 1 s and more, or the run changed that threshold"
from=$(awk -v b="$before" 'NR > b && index($0, "scale deployment listener --replicas 0") { print NR; exit }' "$fake/kubectl.log")
[ -n "$from" ] || fail "tenfold's restore did not stop the listener: $(listener_lines "$before")"
listener_up_before_dispatch "$from" ||
  fail "tenfold on a dump did not scale the listener its restore stopped back to 1 and read ENVOY_NOTIFICATIONS before the copy scaled a Dispatch up (kubectl.log: $(listener_lines "$from"))"
[ -n "$(doc_of StatefulSet postgres)" ] || fail "tenfold's up applied no Postgres StatefulSet"
grep -q '^ *storage: 6426Gi$' "$fake/applied.yaml" || fail "tenfold's claim is not 642.6 GiB at multiple 7 with 30% free (6426Gi): $(grep -n 'storage:' "$fake/applied.yaml")"
grep -q '^ *storage: 20Gi$' "$fake/applied.yaml" || fail "tenfold's 2 min window at multiple 10 did not take the hub claims' floor, 20Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" || fail "tenfold's restore did not load the dump: $(cat "$fake/restore-runs" 2>/dev/null)"
grep -qE "/work/loadgen copy -target incluster .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -max-multiple 7 -private-projects ACME,BETA -out /work/copy -copy-id [^ ]+ -accept-dump 2026-12-19T03:00:00.123456Z -accept-dump-reason .*dump.* -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply does not choose its multiple from the default counts within the claim's multiple: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "tenfold did not run the copy's ranking"
grep -q '^replay-mix-tf ' "$fake/runner-starts" || fail "tenfold did not run replay-mix"
grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold's replay-mix did not run the mix"
local scheduled_start
scheduled_start=$(grep '^replay-mix-tf ' "$fake/runner-starts")
[[ $scheduled_start != *" -schedule "* && $scheduled_start != *" -schedule-start-minute "* ]] ||
  fail "tenfold without a schedule shaped its run: $scheduled_start"
grep -q ':/work/steps/tf/db-cpu.json' "$fake/kubectl.log" || fail "tenfold's replay-mix wrote no db-cpu.json into the runner"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down (the lock is still there)"
restore_at=$(grep -n 'exec -i restore-q8x4m -c restore' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
mult_at=$(grep -n 'copy-multiply' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
run_at=$(grep -n 'run -source mix' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
down_at=$(grep -n -- 'delete ' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$restore_at" ] && [ -n "$mult_at" ] && [ -n "$run_at" ] && [ -n "$down_at" ] && ((restore_at < mult_at && mult_at < run_at && run_at < down_at)) ||
  fail "tenfold's order is not restore, copy, replay-mix, down (lines $restore_at, $mult_at, $run_at, $down_at)"
! grep -qE '/work/loadgen judge( |$)' "$fake/kubectl.log" "$fake/runner-starts" 2>/dev/null ||
  fail "tenfold ran loadgen judge; the judge runs in the issue pod, not in the Job"
grep -q 'loadgen judge-input' "$fake/kubectl.log" || fail "tenfold did not leave the judge's input in the Job's log (judge-input)"
grep -q 'job-files' "$fake/kubectl.log" || fail "tenfold did not run job-files to write the run's files to the Job's log"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-cloudsql
export "${dsn_sentinel_env[@]}"
started=$EPOCHSECONDS
LOADTEST_JOB_DEADLINE_SECONDS=216000 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${fake_args[@]}" "${mix_args[@]}" \
  --schedule "$replay_schedule_file" --schedule-start-minute 39 --warmup 5m --migrate-deadline 3600
ended=$EPOCHSECONDS
((RC == 0)) || fail "tenfold --database cloudsql exited $RC: $(cat "$tmp/out")"
end_by=$(grep -oE -- '-end-by [0-9TZ:-]+' "$fake/runner-starts" | tail -n 1 | cut -d' ' -f2) || end_by=""
end_s=$(date -u -d "$end_by" +%s 2>/dev/null) || end_s=0
reserve=$((3600 + 300 + 5400 + 14400 + 5400 + 120 + 270 + 1800))
((end_s >= started + 216000 - reserve && end_s <= ended + 216000 - reserve)) ||
  fail "tenfold in a run-job Job of 216000 s with --migrate-deadline 3600, a 2 min window and --warmup 5m, started at $started, did not pass the multiply -end-by $reserve s before the Job's deadline, its window among the steps after the multiply: '$end_by'"
scheduled_start=$(grep '^replay-mix-tf ' "$fake/runner-starts")
[[ $scheduled_start == *" -schedule /work/steps/tf/schedule/${replay_schedule_file##*/} "* &&
  $scheduled_start == *" -schedule-start-minute 39 "* ]] ||
  fail "tenfold lost the measured run's schedule flags: $scheduled_start"
cmp -s "$replay_schedule_file" "$fake/runner/work/steps/tf/schedule/${replay_schedule_file##*/}" ||
  fail "tenfold did not copy the declared schedule bytes"
grep -qxF -- "schedule-check -schedule $replay_schedule_file -schedule-start-minute 39 -duration 2m -mix $replay_mix_file -mix-hour peak" "$fake/loadgen.log" ||
  fail "tenfold did not have loadgen schedule-check check its schedule before up: $(grep '^schedule-check' "$fake/loadgen.log")"
grep -qF -- "replay-plan -source mix -schedule $replay_schedule_file -schedule-start-minute 39 -duration 2m -mix $replay_mix_file -mix-hour peak -copy " "$fake/loadgen.log" ||
  fail "tenfold did not have loadgen replay-plan check its schedule against the new copy's record: $(grep '^replay-plan' "$fake/loadgen.log")"
[ ! -s "$fake/restore-job.log" ] || fail "tenfold on a database outside the pod created the restore Job"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 10 -private-projects ACME,BETA .* -recovery-point $copy_recovery -build-start $copy_build_start -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply on the outside database lacks -multiple 10, -recovery-point and -build-start: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
[ ! -s "$fake/pod-cpu.log" ] || fail "tenfold on a database outside the pod ran loadgen pod-cpu"
[ ! -f "$fake/lock.json" ] || fail "tenfold --database cloudsql did not run down"
pass "tenfold refuses production's data without --github-fake before external work, requires the webhook rates or their no-record reason with the fake, and leaves --merges-per-day optional; it runs up, restore, copy, replay-mix and down in order on the copy's Postgres pod with the claim of production's size at multiple 7 and the copy choosing its multiple from production's counts, writes the database's CPU, leaves the judge's input in the Job's log and runs no judge; on a database outside the pod it restores nothing; its refusals come before anything is created, loadgen schedule-check's of the schedule among them; its measured run carries -schedule and -schedule-start-minute only when --schedule is given, with the schedule's bytes copied into the step, after loadgen replay-plan checked the schedule against the new copy's record; in a run-job Job its multiply ends before the Job's deadline by the time the steps after it may take, the replay's window among them"
}

part_tenfold_github_fake() {

local fake_image change pr_at fake_at scale_at run_at stub_at render_at creds_at settings_at replay_token mw_sample=$tmp/merge-window-sample.json
local costs=$tmp/tenfold-graphql-costs.json
printf '[\r\n  {"kind":"synthetic","query_sha256":"%064d","cost":7,"source":"synthetic wrapper fixture"}\r\n]\r\n\r\n' 0 >"$costs"
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
change='move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake
export FAKE_FAST_SLEEP=$replay_fast_sleep
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --mix-change 'move 0.5 GET /api/v1/issues/{key}/results' --github-fake sample --github-fake-image "$fake_image" \
  --merge-window-no-record "the test's merge window worker has no record of the day"
{ ((RC != 0)) && grep -q -- "--mix-change 'move 0.5 GET /api/v1/issues/{key}/results' is not" "$tmp/out"; } ||
  fail "tenfold took a --mix-change with no target: exit $RC"
for refused in 'redraw GET /api/v1/issues max-bytes=0' 'redraw GET /api/v1/issues max-rows=500' 'redraw GET /api/v1/issues?project=X max-issues=500'; do
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf --mix-change "$refused" \
    --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day"
  { ((RC != 0)) && grep -qF -- "--mix-change '$refused' is not" "$tmp/out"; } ||
    fail "tenfold took --mix-change '$refused': exit $RC: $(tail -3 "$tmp/out")"
done
for redraw in 'redraw GET /api/v1/issues max-bytes=5000000' 'redraw GET /api/v2/issues max-issues=2000'; do
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf --mix-change "$redraw" --merge-views 20 \
    --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day"
  { ((RC != 0)) && grep -qF -- "--merge-views belongs to --merges-per-day" "$tmp/out" && ! grep -qF -- "--mix-change" "$tmp/out"; } ||
    fail "tenfold refused --mix-change '$redraw', or did not go on to the check after it: exit $RC: $(tail -3 "$tmp/out")"
done
pass "tenfold takes a --mix-change 'redraw <METHOD> <route> max-bytes=<n>' or 'max-issues=<n>' and refuses one with no whole number above 0, another bound or a query"

reset_fake
printf '%s\n' '{'"$mix_day"', "source": "Cloud Logging, the worker'"'"'s container", "lines": [' \
  '{"time": "2026-11-30T09:00:00Z", "message": "merge window: answered conflict questions", "duration": "1.2s"},' \
  '{"time": "2026-11-30T09:01:00Z", "message": "merge window: answered forward-merge questions", "duration": "300ms"}]}' >"$mw_sample"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --mix-change "$change" --github-fake sample --github-fake-image "$fake_image" \
  --merges-per-day 1450 --merge-views 20 --merge-window-sample "$mw_sample" --webhook-no-record "the test's day holds no delivery" \
  --github-fake-graphql-costs "$costs"
((RC == 0)) || fail "tenfold --github-fake exited $RC: $(cat "$tmp/out")"
# shellcheck disable=SC2016 # "$f" is the runner's own shell variable, matched as written.
{ grep -q '^pr-heads setsid sh -c' "$fake/runner-starts" &&
  grep -qF '/work/loadgen pr-heads -pg-file "$f" -copy /work/copy/copy.json -out /work/copy/seeded-heads.json -seed-repos cybermonklabs/legion,theorem-labs/agent-infra' "$fake/runner-starts" &&
  ! grep -F '/work/loadgen pr-heads ' "$fake/runner-starts" | grep -qF -- '-delivery-settings'; } ||
  fail "tenfold --merges-per-day ran no loadgen pr-heads on the copy naming the merge window repositories, or gave it -delivery-settings: $(grep -- /work/loadgen "$fake/runner-starts")"
awk '/^# github-fake.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# github-fake.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/github-fake.yaml"
github_fake_reads_the_database "$tmp/github-fake.yaml" "$fake_image" "acme/gears,acme/widgets,cybermonklabs/legion"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
PATH=$real_path python3 - "$fake/applied.yaml" "$costs" "$run_dir/state.json" <<'PY' ||
import base64
import hashlib
import json
from pathlib import Path
import shlex
import sys
import yaml

documents = [doc for doc in yaml.safe_load_all(Path(sys.argv[1]).read_text()) if doc]
deployment = next(doc for doc in documents if doc.get("kind") == "Deployment" and doc["metadata"]["name"] == "github-fake")
pod = deployment["spec"]["template"]["spec"]
container = next(item for item in pod["containers"] if item["name"] == "github-fake")
args = shlex.split(container["args"][0].splitlines()[-1])
assert args[0:3] == ["exec", "/usr/local/bin/loadgen", "github-fake"], args
assert args.count("-graphql-costs") == 1, args
path = args[args.index("-graphql-costs") + 1]
assert path == "/etc/github-fake/graphql-costs.json", path
mount = next(item for item in container["volumeMounts"] if path.startswith(item["mountPath"] + "/"))
assert mount["readOnly"] is True, mount
volume = next(item for item in pod["volumes"] if item["name"] == mount["name"])
configmap = next(doc for doc in documents if doc.get("kind") == "ConfigMap" and doc["metadata"]["name"] == volume["configMap"]["name"])
key = path[len(mount["mountPath"]) + 1:]
if "items" in volume["configMap"]:
    key = next(item["key"] for item in volume["configMap"]["items"] if item["path"] == key)
expected = Path(sys.argv[2]).read_bytes()
actual = configmap.get("data", {}).get(key)
actual = actual.encode("utf-8") if actual is not None else base64.b64decode(configmap["binaryData"][key], validate=True)
assert actual == expected, "mounted GraphQL costs differ from the file"
state = json.loads(Path(sys.argv[3]).read_text())
assert configmap["metadata"]["namespace"] == state["namespace"], configmap["metadata"]
assert configmap["metadata"]["labels"]["dispatch-loadtest/run"] == state["run"], configmap["metadata"]
assert state["github_fake"]["graphql_costs"]["sha256"] == hashlib.sha256(expected).hexdigest(), state["github_fake"]
PY
  fail "tenfold did not mount the unchanged GraphQL cost file, name it in the fake command line, and record its sha256"
pr_at=$(grep -n -m1 'pr-heads' "$fake/kubectl.log" | cut -d: -f1)
fake_at=$(grep -n -m1 'rollout status deployment/github-fake' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'run -source mix' "$fake/kubectl.log" | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$pr_at" ] && [ -n "$fake_at" ] && [ -n "$scale_at" ] && [ -n "$run_at" ] &&
  ((pr_at < fake_at && fake_at < scale_at && scale_at < run_at)) ||
  fail "tenfold's order is not pr-heads, the fake's rollout, Dispatch up, the replay (kubectl.log lines $pr_at, $fake_at, $scale_at, $run_at)"
creds_at=$(grep -n -m1 'loadgen mix-credentials' "$fake/kubectl.log" | cut -d: -f1)
settings_at=$(grep -n -m1 'loadgen delivery-settings' "$fake/kubectl.log" | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$creds_at" ] && [ -n "$settings_at" ] && ((fake_at < settings_at && scale_at < settings_at && creds_at < settings_at && settings_at < run_at)) ||
  fail "tenfold's delivery settings are not given after the fake, Dispatch up and the replay's credentials, and before the replay (kubectl.log lines fake $fake_at, Dispatch $scale_at, credentials $creds_at, settings $settings_at, replay $run_at)"
replay_token=$(grep '^replay-mix-tf ' "$fake/runner-starts" | grep -o -- '-personal-token-file /work/secrets/mix-tf\.[^ ]*' | cut -d' ' -f2)
{ [ -n "$replay_token" ] && [ "$(cat "$fake/delivery-settings-runs" 2>/dev/null)" = "/work/loadgen delivery-settings -url http://dispatch.loadtest-test.svc:8766 -token-file $replay_token -out /work/copy/delivery-settings.json" ]; } ||
  fail "the delivery settings are not given once by loadgen delivery-settings through the copy's Dispatch as the replay's personal token ($replay_token), its record beside the copy: $(cat "$fake/delivery-settings-runs" 2>/dev/null)"
grep -qF -- '-github-fake http://github-fake.loadtest-test.svc:9022' "$fake/runner-starts" ||
  fail "the replay does not read the fake's counts (-github-fake)"
grep -qF -- "-mix-change $change" "$fake/runner-starts" || fail "the replay does not carry the mix change"
grep -qF -- '-merges-per-day 1450 -merge-heads /work/copy/seeded-heads.json -merge-settings /work/copy/delivery-settings.json -merge-views 20' "$fake/runner-starts" ||
  fail "the replay does not run the merges driver on the seeded heads and delivery-settings' record: $(grep '^replay-mix-tf ' "$fake/runner-starts")"
awk '/^# stub-merge-window.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# stub-merge-window.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/stub-merge-window.yaml"
{ grep -q "image: $fake_image" "$tmp/stub-merge-window.yaml" &&
  grep -qxF '            - "-sample=/etc/stub-merge-window/sample.json"' "$tmp/stub-merge-window.yaml" &&
  ! grep -qF -- '-no-record=' "$tmp/stub-merge-window.yaml" &&
  grep -A3 -- '- name: sample' "$tmp/stub-merge-window.yaml" | grep -q 'name: stub-merge-window-sample' &&
  grep -qx '      port: 8780' "$tmp/stub-merge-window.yaml"; } ||
  fail "tenfold --github-fake ran no loadgen stub-merge-window of $fake_image drawing from the mounted sample behind Service stub-merge-window:8780: $(cat "$tmp/stub-merge-window.yaml")"
awk '/^\{$/ { b = ""; o = 1 } o { b = b $0 "\n" } /^\}$/ && o { if (b ~ /"stub-merge-window-sample"/) printf "%s", b; o = 0 }' "$fake/applied.yaml" >"$tmp/stub-merge-window-sample.json"
[ "$(jq -r '.metadata.labels["dispatch-loadtest/run"] != null and (.data["sample.json"] | fromjson) == $s[0]' --slurpfile s "$mw_sample" "$tmp/stub-merge-window-sample.json" 2>/dev/null | head -n1)" = true ] ||
  fail "ConfigMap stub-merge-window-sample does not hold the run's --merge-window-sample under the run's label: $(cat "$tmp/stub-merge-window-sample.json")"
stub_at=$(grep -n -m1 'rollout status deployment/stub-merge-window' "$fake/kubectl.log" | cut -d: -f1)
render_at=$(awk -v s="${stub_at:-0}" 'NR > s && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$stub_at" ] && [ -n "$render_at" ] && ((fake_at < stub_at && stub_at < render_at && render_at < scale_at)); } ||
  fail "tenfold did not roll out the stand-in after the fake and render Dispatch again before it started (fake $fake_at, stand-in $stub_at, render $render_at, scale $scale_at)"
dispatch=$(doc_of Deployment dispatch)
for want in '{name: DISPATCH_MERGE_WINDOW_REPOS, value: "cybermonklabs/legion"}' \
  '{name: DISPATCH_MERGE_WINDOW_WORKER_URL, value: "http://stub-merge-window.loadtest-test.svc:8780"}' \
  '{name: DISPATCH_MERGE_BOT_MODES, value: "cybermonklabs/legion=off"}' '{name: DISPATCH_MERGE_BOT_GROUP_SIZES, value: "cybermonklabs/legion=8"}'; do
  grep -qxF -- "            - $want" <<<"$dispatch" || fail "the copy's Dispatch does not set $want: $(grep -n 'DISPATCH_MERGE' <<<"$dispatch")"
done
! grep -q 'DISPATCH_MERGE_WINDOW_QUEUE_CAPS' <<<"$dispatch" || fail "the copy's Dispatch sets a merge queue cap, which production sets for no repository"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
jq -e '.stub_merge_window == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, the worker'"'"'s container", answers: 2, p50_seconds: 1.2, p95_seconds: 3.4}
  and .github_fake.merge_window == {repos: "cybermonklabs/legion", bot_modes: "cybermonklabs/legion=off", bot_group_sizes: "cybermonklabs/legion=8"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not name the stand-in's answer time, loadgen stub-merge-window -describe's of the sample, and the merge window: $(jq -c '{stub_merge_window, github_fake}' "$run_dir/state.json")"
jq -e --slurpfile st "$run_dir/state.json" '{alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0} as $s | . == {merge_window: ($st[0].stub_merge_window + {served: $s}),
    chat: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s answerer has no record of the day", served: $s},
    model_gateway: {answer_time: "fallback", latency: "5s", why: "the test'"'"'s model gateway has no record of the day", served: $s},
    identity: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s sign-in has no record of the day", served: $s},
    secrets_broker: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s broker has no record of the day", served: $s},
    embed: {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day", served: $s},
    embed_documents: {answer_time: "fallback", latency: "100ms", why: "production logs no line of a document embedding call", served: $s},
    legion: ($st[0].stub_legion + {served: $s}), file_store: ($st[0].stub_file_store + {served: $s})}' \
  "$run_dir/steps/tf/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name the merge window's sample, the other stand-ins' fallbacks, and the Legion daemons' and the file store's, each with what it served: $(cat "$run_dir/steps/tf/stand-ins.json" 2>/dev/null)"
grep -q 'job-files .* rollout.json stand-ins.json ' "$fake/kubectl.log" || fail "replay-mix did not ship stand-ins.json with the step's files"
grep -qF "the copy holds no head of production's merge window repository theorem-labs/agent-infra under that name" "$tmp/out" ||
  fail "tenfold did not name theorem-labs/agent-infra, which the copy holds no head of, as left out of the merge window: $(grep -F 'merge window' "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake-settings-refused
FAKE_DELIVERY_SETTINGS_FAIL=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merges-per-day 1450 --merge-window-sample "$mw_sample" \
  --webhook-no-record "the test's day holds no delivery"
{ ((RC != 0)) && grep -qF 'loadgen delivery-settings gave the copy no delivery settings: ' "$tmp/out" &&
  grep -qF 'refused the delivery settings of theorem-labs/agent-infra: 409 {"code":"DELIVERY_SETTINGS_ACCESS"}' "$tmp/out"; } ||
  fail "tenfold went on after loadgen delivery-settings was refused, or did not name its message: exit $RC: $(grep -F delivery "$tmp/out")"
! grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold ran the replay after loadgen delivery-settings was refused"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake-none
FAKE_SEEDED_HEADS_EMPTY=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery"
{ ((RC != 0)) && grep -q 'name no repository the fake can serve' "$tmp/out"; } || fail "tenfold went on with a copy that holds no head: exit $RC"
! grep -q 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "tenfold started the copy's Dispatch with no fake to answer it"
pass "tenfold --github-fake writes the copy's heads (loadgen pr-heads) and rolls out the fake on their repositories, then loadgen stub-merge-window drawing from the run's --merge-window-sample (ConfigMap stub-merge-window-sample), and renders the copy's Dispatch with production's merge window for the repositories of it the fake serves, the stand-in as its worker and production's bot settings, before Dispatch starts; it replays with the fake's counts, the mix change and the merges driver on the seeded heads, its stand-ins.json naming the sample's answer time; loadgen delivery-settings gives the copy delivery settings through Dispatch's route as the replay's personal token before the replay, whose merges driver reads its record; a refusal of it, a malformed change and a copy with no head stop it"
}

github_fake_reads_the_database() {
  grep -q "image: $2" "$1" || fail "the fake's Deployment does not run $2"
  # shellcheck disable=SC2016 # "$f" is the pod's own shell variable, matched as written.
  grep -qF "exec /usr/local/bin/loadgen github-fake -listen :9022 -latency \"sample\" -repos \"$3\" -pg-file \"\$f\"" "$1" ||
    fail "the fake does not serve $3 at the sampled delay from the copy's database (-pg-file): $(grep -n 'loadgen' "$1")"
  { grep -A1 -- '- name: DSN_HOST' "$1" | grep -qF "value: \"$cloudsql_host\"" &&
    grep -A3 -- '- name: DSN_USER' "$1" | grep -qF "name: $cloudsql_secret" &&
    grep -A3 -- '- name: DSN_PASSWORD' "$1" | grep -qF "name: $cloudsql_secret"; } ||
    fail "the fake's pod does not read the run's database by its address and login Secret $cloudsql_secret: $(grep -n -A3 'DSN_' "$1")"
  ! grep -qF 'github-fake-heads' "$fake/applied.yaml" || fail "a ConfigMap of the heads was applied"
}

part_github_fake_heads() {

local fake_image list
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-heads
export FAKE_FAST_SLEEP=$replay_fast_sleep
export "${dsn_sentinel_env[@]}"
FAKE_SEEDED_HEADS_LARGE=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "tenfold --github-fake on a copy whose list of heads is past 1 MiB exited $RC: $(cat "$tmp/out")"
list=$(find "$LOADTEST_CLUSTER_ROOT" -name seeded-heads.json -print -quit)
{ [ -n "$list" ] && (($(wc -c <"$list") > 1048576)); } || fail "UNKNOWN: the copy's list of heads ($list) is not past 1 MiB, so this run proves nothing"
awk '/^# github-fake.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# github-fake.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/github-fake.yaml"
github_fake_reads_the_database "$tmp/github-fake.yaml" "$fake_image" "acme/widgets"
! grep -qF -- '-graphql-costs' "$tmp/github-fake.yaml" || fail "the fake without --github-fake-graphql-costs names a cost file"
! grep -qF -- 'github-fake-graphql-costs' "$fake/applied.yaml" || fail "the fake without GraphQL costs applied their ConfigMap or mount"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
jq -e '.github_fake.graphql_costs == null' "$run_dir/state.json" >/dev/null ||
  fail "the fake without GraphQL costs recorded a cost file in state.json"
{ grep -q 'rollout status deployment/github-fake' "$fake/kubectl.log" && grep -q 'scale deployment dispatch --replicas 1' "$fake/kubectl.log"; } ||
  fail "tenfold did not roll out the fake and start the copy's Dispatch on a copy whose list of heads is past 1 MiB"
pass "tenfold --github-fake rolls out the fake reading the copy's open and merged heads from the copy's database through a DSN its pod composes from the run's address and login Secret, with no ConfigMap of the heads, so a copy whose list of heads is past 1 MiB starts"
}

part_merge_group_cancel() {

local fake_image dispatch run_dir cc app_pem cancel_pem
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-merge-group-cancel
export FAKE_FAST_SLEEP=$replay_fast_sleep
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "tenfold --github-fake exited $RC: $(cat "$tmp/out")"
dispatch=$(doc_of Deployment dispatch)
grep -qxF -- '            - {name: DISPATCH_MERGE_GROUP_CANCELS, value: "cybermonklabs/legion/ci.yaml"}' <<<"$dispatch" ||
  fail "the copy's Dispatch does not cancel production's merge-group entry of the repository the fake serves: $(grep -n 'MERGE_GROUP\|CANCEL' <<<"$dispatch")"
for key in DISPATCH_CANCEL_APP_CLIENT_ID DISPATCH_CANCEL_APP_PEM_B64; do
  grep -q "key: $key$" <<<"$dispatch" || fail "the copy's Dispatch reads no $key from the run's Secret"
done
grep -A1 -- '- name: DISPATCH_CANCEL_APP_ID' <<<"$dispatch" | grep -qF 'value: "5341240"' ||
  fail "the copy's Dispatch does not name production's cancel App id: $(grep -A1 CANCEL_APP_ID <<<"$dispatch")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
cc=$(jq -r .github_fake.cancel_client_id "$run_dir/state.json")
[[ $cc =~ ^Iv1\.[0-9a-f]{16}$ ]] && [ "$cc" != "$(jq -r .github_fake.client_id "$run_dir/state.json")" ] ||
  fail "state.json holds no throwaway cancel App client id of its own: '$cc'"
grep -qxF "  DISPATCH_CANCEL_APP_CLIENT_ID: $cc" "$fake/applied.yaml" || fail "the run's Secret does not hold state.json's cancel App client id"
app_pem=$(awk '$1 == "DISPATCH_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
cancel_pem=$(awk '$1 == "DISPATCH_CANCEL_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
{ [ -n "$cancel_pem" ] && [ "$cancel_pem" != "$app_pem" ] && base64 -d <<<"$cancel_pem" | openssl pkey -noout -text 2>/dev/null | grep -q 'Private-Key: (2048 bit'; } ||
  fail "the run's Secret holds no 2048-bit RSA key of its own as DISPATCH_CANCEL_APP_PEM_B64"
! grep -qF -- "$cancel_pem" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the cancel App's key is on a recorded command line or in the output"
grep -qF "the copy's Dispatch cancels the merge-group runs of cybermonklabs/legion/ci.yaml" "$tmp/out" ||
  fail "tenfold did not say the copy's merge-group cancel: $(grep -F 'merge-group' "$tmp/out")"
jq -e '.github_fake.merge_group_cancels == "cybermonklabs/legion/ci.yaml"' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the copy's merge-group cancels: $(jq -c .github_fake "$run_dir/state.json")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-merge-group-cancel-none
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up with no fake exited $RC: $(cat "$tmp/out")"
! grep -qE 'DISPATCH_MERGE_GROUP_CANCELS|DISPATCH_CANCEL_APP_' "$fake/applied.yaml" || fail "a run that names no fake applied the merge-group cancel or its App"
run_cluster down --namespace "$ns"
pass "under --github-fake the copy's Dispatch runs production's merge-group cancel for its entry of the repository the fake serves, under production's cancel App id with a throwaway client id and 2048-bit key of the run's Secret kept off every command line; a run with no fake gets none of it"
}

part_incluster_replay_mix_fleet() {

local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb
local img_a img_b
img_a=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '1%.0s' {1..64})
img_b=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '2%.0s' {1..64})
replay_mix_setup "$tmp/root-incluster-fleet"
rm -f "$fake/gh.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" iflt --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --fleet-image "$sha_a=$img_a,$sha_b=$img_b"
((RC == 0)) || fail "in-cluster replay-mix --fleet exited $RC: $(cat "$tmp/out")"
grep -qF "image: $img_a" "$fake/applied.yaml" || fail "build $dep_a was not applied with its --fleet-image digest: $(grep -F 'image:' "$fake/applied.yaml" | head)"
grep -qF "image: $img_b" "$fake/applied.yaml" || fail "build $dep_b was not applied with its --fleet-image digest"
[ ! -s "$fake/gh.log" ] || fail "in-cluster replay-mix --fleet walked gh for a build image: $(cat "$fake/gh.log")"
jq -e --arg a "$sha_a" --arg b "$sha_b" --arg ia "$img_a" --arg ib "$img_b" '.[$a] == $ia and .[$b] == $ib' \
  "$run_dir/steps/iflt/images.json" >/dev/null ||
  fail "images.json does not map both fleet builds to their --fleet-image digests: $(cat "$run_dir/steps/iflt/images.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after in-cluster replay-mix --fleet exited $RC: $(cat "$tmp/out")"
replay_mix_setup "$tmp/root-incluster-fleet-missing"
rm -f "$fake/applied.yaml"
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" iflm --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --fleet-image "$sha_a=$img_a"
((RC != 0)) || fail "in-cluster replay-mix --fleet accepted a build with no --fleet-image"
grep -qF "$sha_b" "$tmp/out" || fail "the refusal does not name the build with no --fleet-image: $(cat "$tmp/out")"
! grep -q "name: $dep_b\$" "$fake/applied.yaml" || fail "a build with no --fleet-image was applied before the refusal"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused in-cluster fleet exited $RC: $(cat "$tmp/out")"
pass "in-cluster replay-mix --fleet takes each build's image by digest from --fleet-image (no gh walk), applies and maps both, and refuses by name a fleet build with no image before anything is applied"
}

part_tenfold_reuse() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-reuse
export FAKE_FAST_SLEEP=$replay_fast_sleep
local reuse_file=$tmp/tenfold-reuse-copy.json
local fake_args=(--github-fake sample --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})"
  --merge-window-no-record "the test's merge window worker has no record of the day"
  --webhook-no-record "the test's day holds no delivery")
jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
local reuse5=$tmp/tenfold-reuse-copy-m5.json phase_args=(--background-multiple 10 --phase-duration 5m --embed-pending 1500)
jq '. + {multiple: 5}' "$reuse_file" >"$reuse5"
for bad in "$reuse_file|tenfold: --reuse-copy '$reuse_file' records no multiple, which --background-multiple is held to" \
  "$reuse5|tenfold: --background-multiple 10 is above the copy's multiple 5 (--reuse-copy '$reuse5')"; do
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" --reuse-copy "${bad%%|*}" --private-projects ACME,BETA "${phase_args[@]}" \
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tfr
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold --reuse-copy took a phase it cannot hold to the copy's multiple: $(tail -n 3 "$tmp/out")"
  no_create || fail "tenfold created something before refusing a phase above the reused copy's multiple"
done
export FAKE_LOADGEN_FAIL=replay-plan
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" --reuse-copy "$reuse_file" --private-projects ACME,BETA \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tfr --schedule "$replay_schedule_file"
unset FAKE_LOADGEN_FAIL
{ ((RC != 0)) && grep -qF "tenfold: loadgen replay-plan -source mix refused --schedule '$replay_schedule_file' with the copy's record $reuse_file; nothing was started: fake loadgen: replay-plan failed" "$tmp/out"; } ||
  fail "tenfold --reuse-copy went on past its loadgen's refusal of the schedule against the reused copy: exit $RC: $(tail -n 3 "$tmp/out")"
grep -qxF -- "replay-plan -source mix -schedule $replay_schedule_file -schedule-start-minute 0 -duration 2m -mix $replay_mix_file -mix-hour peak -copy $reuse_file -rate-multiple 10 -session-multiple 1" "$fake/loadgen.log" ||
  fail "tenfold --reuse-copy did not give loadgen replay-plan the reused copy's record: $(grep '^replay-plan' "$fake/loadgen.log")"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --reuse-copy created something or took the lock before loadgen replay-plan refused its schedule"
local other_plan=$tmp/reuse-plan-other-share.json
echo '{"share": 0.25}' >"$other_plan"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" --reuse-copy "$reuse_file" --private-projects ACME,BETA \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tfr --plan "$other_plan"
{ ((RC != 0)) && grep -qF "tenfold: loadgen replay-plan -source mix refused --plan '$other_plan' with the copy's record $reuse_file; nothing was started: fake loadgen: -plan $other_plan is of another share than 1" "$tmp/out"; } ||
  fail "tenfold --reuse-copy went on with a --plan of another load than its own on the reused copy: exit $RC: $(tail -n 3 "$tmp/out")"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --reuse-copy created something or took the lock before loadgen replay-plan refused its --plan"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" \
  --reuse-copy "$reuse_file" --private-projects ACME,BETA \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tfr
((RC == 0)) || fail "tenfold --reuse-copy exited $RC: $(cat "$tmp/out")"
[ -n "$(doc_of Deployment dispatch)" ] || fail "tenfold --reuse-copy's up applied no Dispatch Deployment"
[ -s "$fake/reuse-checks" ] || fail "tenfold --reuse-copy ran no completeness check"
# shellcheck disable=SC2016 # The recorded command retains its positional parameter literally.
grep -qE -- '-private-projects "\$2" -copy-id "\$1" sh copy-20261201T040000Z-m10 ACME,BETA$' "$fake/reuse-checks" || fail "tenfold --reuse-copy did not check the file's copy-id and the call's private projects: $(cat "$fake/reuse-checks")"
! grep -q '^copy-multiply ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy multiply; it must reuse the finished copy"
! grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy ranking; it must reuse the finished copy"
grep -q '^replay-mix-tfr ' "$fake/runner-starts" || fail "tenfold --reuse-copy did not run replay-mix"
grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold --reuse-copy's replay-mix did not run the mix"
visibility_before_the_run private "tenfold --reuse-copy --probe both"
[ ! -f "$fake/lock.json" ] || fail "tenfold --reuse-copy did not run down (the lock is still there)"
check_at=$(grep -n 'copy -check-complete' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
scale_at=$(grep -n 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
run_at=$(grep -n 'run -source mix' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
down_at=$(grep -n -- 'delete ' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$check_at" ] && [ -n "$scale_at" ] && [ -n "$run_at" ] && [ -n "$down_at" ] &&
  ((check_at < scale_at && scale_at < run_at && run_at < down_at)) ||
  fail "tenfold --reuse-copy's order is not check, reuse scale, replay-mix, down (lines $check_at, $scale_at, $run_at, $down_at)"
! grep -qE '/work/loadgen judge( |$)' "$fake/kubectl.log" "$fake/runner-starts" 2>/dev/null ||
  fail "tenfold --reuse-copy ran loadgen judge; the judge runs in the issue pod, not in the Job"
pass "tenfold --reuse-copy runs up, start --reuse-copy (its guard and completeness check) with no copy step, then replay-mix and down, in that order, running no judge; with --schedule or --plan, loadgen replay-plan checks it against the reused copy's record before up makes anything"
}


env_block() { awk '/^          env:$/ { on = 1; next } on && /^          [a-z]/ { exit } on && !/^ *#/' <<<"$1"; }
final_metrics_of() { sed -n 's/^ *- {name: DISPATCH_FINAL_METRICS_LOG, value: "\(.*\)"}$/\1/p' <<<"$1"; }

job_event() {
  awk -v k="$1" -v n="$2" -v a="${3:-0}" -v e="${4:-}" '$1 == k && $2 == n && $3 > a && (e == "" || $4 == e) { print $3; exit }' \
    "$fake/job-events.log" 2>/dev/null || true
}

part_migrate_order() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd image new probe job dep env_job env_dep
local create complete running scale readyz roll_create roll_complete roll_apply roll_status
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-order
export FAKE_MIGRATE=carries FAKE_MIGRATE_POLLS=2
for f in pods.json pods.role.dispatch.json; do
  jq '.items |= map(if .metadata.labels["dispatch-loadtest/role"] == "dispatch" then .status.startTime = "2026-12-20T10:00:05Z" else . end)' \
    "$fake/$f" >"$fake/$f.new" && mv -- "$fake/$f.new" "$fake/$f"
done
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image that carries envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
image=$(jq -r .images.dispatch "$run_dir/state.json")
probe=$(doc_of Job migrate-probe "$fake/jobs.yaml")
# shellcheck disable=SC2016 # the probe's script line, matched as the manifest writes it
{ grep -qxF "          image: $image" <<<"$probe" && grep -qxF '          command: [/bin/sh, -c]' <<<"$probe" &&
  grep -qxF -- '              if listing=$(/usr/local/bin/envoy-dispatch settings 2>&1); then' <<<"$probe" &&
  grep -qxF '              exec /usr/local/bin/envoy-dispatch migrate --help' <<<"$probe" &&
  ! grep -qE '^ +(env|volumeMounts|volumes):' <<<"$probe"; } || fail "the probe is not settings and then migrate --help of $image with no env: $probe"
jq -e '.migrate_step == true' "$run_dir/state.json" >/dev/null || fail "up did not record that the image carries envoy-dispatch migrate"
{ [ "$(final_metrics_of "$(doc_of Job migrate-dispatch "$fake/jobs.yaml" "$image")")" = 1 ] && [ "$(final_metrics_of "$(doc_of Deployment dispatch)")" = 1 ]; } ||
  fail "up's migrate Job or Deployment of $image, whose settings list DISPATCH_FINAL_METRICS_LOG, does not set it"
job=$(doc_of Job migrate-dispatch "$fake/jobs.yaml")
# shellcheck disable=SC2016 # the Job's script line, matched as the manifest writes it
for want in "          image: $image" '              /usr/local/bin/envoy-dispatch migrate >"$HOME/migrate-$n.log" 2>&1 &' '  backoffLimit: 2' \
  '      restartPolicy: OnFailure' '          terminationMessagePolicy: File'; do
  grep -qxF -- "$want" <<<"$job" || fail "the migrate Job lacks '$want': $job"
done
! grep -q 'serviceAccountName' <<<"$job" || fail "the migrate Job names a ServiceAccount; it runs as the namespace's default"
dep=$(doc_of Deployment dispatch)
env_job=$(env_block "$job") env_dep=$(env_block "$dep")
{ [ -n "$env_dep" ] && [ "$env_job" = "$env_dep" ]; } ||
  fail "the migrate Job's env is not the copy's Dispatch env:"$'\n'"$(diff <(printf '%s\n' "$env_dep") <(printf '%s\n' "$env_job") || true)"
grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$env_dep" || fail "the build's servers do not run with DISPATCH_MIGRATE_STEP=on"
grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep" || fail "the build's servers are not ready on /readyz: $dep"
{ grep -qxF '            initialDelaySeconds: 2' <<<"$dep" && grep -qxF '            periodSeconds: 5' <<<"$dep" &&
  grep -qxF '            timeoutSeconds: 2' <<<"$dep"; } || fail "the /readyz probe's timings are not production's: $dep"
create=$(job_event create migrate-dispatch)
complete=$(job_event poll migrate-dispatch 0 Complete)
running=$(awk '$1 == "poll" && $2 == "migrate-dispatch" && $4 == "running"' "$fake/job-events.log" | wc -l)
scale=$(grep -n -m1 -E -- 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] && ((running == 2 && create < complete && complete < scale)); } ||
  fail "up did not create the migrate Job, wait out its two polls with no end and see it complete before it scaled a server (create $create, polls with no end $running, complete $complete, scale $scale)"
readyz=$(awk -v s="$scale" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$readyz" ] && grep -qF 'deployment dispatch: 1 pod(s) ready on /readyz' "$tmp/out"; } ||
  fail "up did not wait for the build's server on /readyz: $(cat "$tmp/out")"
! grep -qF 'http://127.0.0.1:8766/healthz' "$fake/kubectl.log" || fail "up waited on /healthz for a build with the migrate step"
grep -qxF "cluster.sh: migrate step: the Job migrate-dispatch completed at 2026-12-20T10:00:00Z; the build's server pods started at: dispatch-5d9c 2026-12-20T10:00:05Z" "$tmp/out" ||
  fail "up's log does not give the migrate Job's completion beside each server pod's start: $(grep -F 'migrate step' "$tmp/out")"
pass "up runs the probe of the image (settings, then migrate --help, no env), then the migrate Job of production's image and command with the copy's Dispatch env as the default account, waits until it completes, and only then scales the build's servers, which run DISPATCH_MIGRATE_STEP=on and are waited for on /readyz; its log gives the Job's completion beside each server pod's start"

base=$(wc -l <"$fake/kubectl.log")
FAKE_NO_FINAL_METRICS_IMAGE=$(image_digest_of "$commit_roll") run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout to a build with the migrate step exited $RC: $(cat "$tmp/out")"
new=$(jq -r .images.dispatch "$run_dir/state.json")
[ "$new" != "$image" ] || fail "rollout kept the image $image"
grep -qxF "          image: $new" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" || fail "the rollout's migrate Job does not run the to-build's image $new"
roll_create=$(job_event create migrate-dispatch "$base")
roll_complete=$(job_event poll migrate-dispatch "$base" Complete)
roll_apply=$(awk -v b="$base" 'NR > b && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
roll_status=$(awk -v a="${roll_apply:-0}" 'NR > a && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$roll_create" ] && [ -n "$roll_complete" ] && [ -n "$roll_apply" ] && [ -n "$roll_status" ] &&
  ((roll_create < roll_complete && roll_complete < roll_apply && roll_apply < roll_status)); } ||
  fail "rollout did not complete the to-build's migrate Job before it rolled (create $roll_create, complete $roll_complete, roll $roll_apply, wait $roll_status)"
grep -qxF "          image: $new" <<<"$(doc_of Deployment dispatch)" || fail "rollout did not roll dispatch to $new"
{ [ -z "$(final_metrics_of "$(doc_of Job migrate-dispatch "$fake/jobs.yaml" "$new")")" ] && [ -z "$(final_metrics_of "$(doc_of Deployment dispatch)")" ]; } ||
  fail "the rollout's migrate Job or rolled Deployment of $new, whose settings list no DISPATCH_FINAL_METRICS_LOG, sets it: $(grep -F DISPATCH_FINAL_METRICS_LOG "$fake/jobs.yaml" "$fake/applied.yaml" | tail -n 4)"
jq -e '.migrate_job == {name: "migrate-dispatch", completed_at: "2026-12-20T10:00:00Z"}' "$run_dir/rollout-$commit_roll.json" >/dev/null ||
  fail "the rollout's record does not name its migrate Job and its completion: $(cat "$run_dir/rollout-$commit_roll.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the migrate rollout exited $RC: $(cat "$tmp/out")"
pass "rollout runs the to-build's probe and migrate Job of its image and sees the Job complete before it rolls Dispatch, and its record names the Job and its completion"
}

part_migrate_failed() {

local problems err='migrate: migrate database: 20261219120000_split_roles: column "roles" of relation "server_processes" already exists'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-failed
export FAKE_MIGRATE=carries
FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step that failed: $(cat "$tmp/out")"
problems=$(migrate_stop_problems migrate-dispatch unclassified "$err")
[ -z "$problems" ] || fail "up's stop on a failed migrate step: $problems: $(cat "$tmp/out")"
! grep -qE -- 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "up scaled a server of a build whose migrate step failed"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed step exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-pod-gone
FAKE_MIGRATE_POD_GONE=1 FAKE_MIGRATE_POLLS=2 FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step whose pod the Job controller deleted: $(cat "$tmp/out")"
problems=$(migrate_stop_problems migrate-dispatch unclassified "$err")
[ -z "$problems" ] || fail "up's stop on a migrate step whose pod was deleted, which left its message and exit status while the Job ran: $problems: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed step exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-skipped
FAKE_READYZ_MISSING=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --no-migrate-job
((RC != 0)) || fail "up --no-migrate-job went on with servers never ready on /readyz: $(cat "$tmp/out")"
[ -z "$(job_event create migrate-dispatch)" ] || fail "up --no-migrate-job ran the migrate Job"
grep -qF '/readyz answers {"ready":false,"missing":["migration 20261222175000_release_pass_receipts","pass parent-status-repair"]}' "$tmp/out" ||
  fail "up's stop does not name /readyz's answer: $(cat "$tmp/out")"
grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$(doc_of Deployment dispatch)" ||
  fail "up --no-migrate-job did not start the build's servers with the migrate step's setting"
jq -e '.migrate_job == false' "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not record --no-migrate-job"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after --no-migrate-job exited $RC: $(cat "$tmp/out")"
pass "a migrate Job that fails stops up, naming the failure's class, exit status, end and private log and printing none of its text, with no server scaled, also where the Job controller deleted its pod; --no-migrate-job runs no Job and stops on /readyz's answer"
}

part_migrate_failed_rolls() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_fleet=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb old jobfiles
local problems err='migrate: migrate database: 20261219120000_split_roles: column "roles" of relation "server_processes" already exists'
export FAKE_MIGRATE=carries
replay_mix_setup "$tmp/root-migrate-failed-roll"
old=$(jq -r .images.dispatch "$run_dir/state.json")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollout-at 30s --to-commit "$commit_roll"
((RC != 0)) || fail "replay-mix went on past the to-build's migrate step that failed: $(cat "$tmp/out")"
problems=$(migrate_stop_problems migrate-dispatch unclassified "$err")
{ grep -qF -- '--rollout-at stopped the run' "$tmp/out" && [ -z "$problems" ]; } ||
  fail "replay-mix's stop on a failed migrate step: $problems: $(cat "$tmp/out")"
{ [ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$old" ] && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ]; } ||
  fail "state.json moved to the build whose migrate step failed: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qxF "          image: $old" <<<"$(doc_of Deployment dispatch)" || fail "a Deployment was rolled to the build whose migrate step failed"
grep -qx 'replay-mix-mf' "$fake/runner-stops" || fail "the run's loadgen run was not stopped: $(cat "$fake/runner-stops" 2>/dev/null)"

base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-fleet --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$commit_ok:1,$commit_fleet:1"
((RC != 0)) || fail "replay-mix --fleet went on past a build's migrate step that failed: $(cat "$tmp/out")"
problems=$(migrate_stop_problems migrate-dispatch-aaaaaaaaaaaa unclassified "$err")
{ grep -qF -- '--fleet stopped the run' "$tmp/out" && [ -z "$problems" ]; } ||
  fail "replay-mix --fleet's stop on a failed migrate step: $problems: $(cat "$tmp/out")"
[ -n "$(jobs_created migrate-dispatch-aaaaaaaaaaaa "$base")" ] || fail "replay-mix --fleet ran no migrate Job of its first build"
! grep -q '^  name: dispatch-[0-9a-f]\{12\}$' "$fake/applied.yaml" || fail "replay-mix --fleet rendered a build Deployment although the first build's migrate step failed"
! awk -v b="$base" 'NR > b && /scale deployment dispatch-[0-9a-f]+ --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "replay-mix --fleet scaled a build up although the first build's migrate step failed"
[ -z "$(rline 'run -source mix')" ] || fail "replay-mix --fleet started the replay although a build's migrate step failed"

base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-rb --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_roll"
((RC != 0)) || fail "replay-mix --rollback-after-ddl went on past the older build's migrate step that failed: $(cat "$tmp/out")"
problems=$(migrate_stop_problems migrate-dispatch unclassified "$err")
{ grep -qF -- '--rollback-after-ddl stopped the run' "$tmp/out" && [ -z "$problems" ]; } ||
  fail "replay-mix --rollback-after-ddl's stop on a failed migrate step: $problems: $(cat "$tmp/out")"
jobfiles=$(rline 'job-files')
{ [ -n "$jobfiles" ] && [ -n "$(jobs_created migrate-dispatch "$jobfiles")" ]; } ||
  fail "replay-mix --rollback-after-ddl did not ship the run's own files and then run the older build's migrate Job (job-files $jobfiles)"
! awk -v j="$jobfiles" 'NR > j && /scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "replay-mix --rollback-after-ddl started a server of the older build whose migrate step failed"
{ [ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$old" ] && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ]; } ||
  fail "state.json moved to the older build whose migrate step failed: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qxF "          image: $old" <<<"$(doc_of Deployment dispatch)" || fail "Dispatch was rendered with the older build whose migrate step failed"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed roll exited $RC: $(cat "$tmp/out")"
pass "a migrate Job that fails stops replay-mix --rollout-at and its loadgen jobs, naming it, with nothing rolled, replay-mix --fleet before any build is rendered, scaled or loaded, and replay-mix --rollback-after-ddl with no server of the older build started"
}

part_migrate_absent() {

local dep scale healthz
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-absent
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image without envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
{ [ -n "$(job_event create migrate-probe)" ] && [ -n "$(job_event delete migrate-probe)" ]; } || fail "up did not probe the image and delete its probe"
grep -qF 'carries no envoy-dispatch migrate' "$tmp/out" || fail "up did not say the image carries no migrate: $(cat "$tmp/out")"
jq -e '.migrate_step == false' "$run_dir/state.json" >/dev/null || fail "state.json does not record that the image carries no migrate"
[ -z "$(job_event create migrate-dispatch)" ] || fail "up ran a migrate Job for an image that carries no migrate"
dep=$(doc_of Deployment dispatch)
! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" || fail "a build without migrate runs with DISPATCH_MIGRATE_STEP"
grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep" || fail "a build without migrate is not ready on /healthz: $dep"
{ grep -qxF '            initialDelaySeconds: 5' <<<"$dep" && grep -qxF '            periodSeconds: 10' <<<"$dep" &&
  grep -qxF '            timeoutSeconds: 3' <<<"$dep"; } || fail "the /healthz probe's timings are not production's step-off ones: $dep"
scale=$(line_of 'scale deployment dispatch --replicas 1')
healthz=$(awk -v s="$scale" 'NR > s && /8766\/healthz/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$healthz" ] || fail "up did not wait for a build without migrate on /healthz"
! grep -qF '8766/readyz' "$fake/kubectl.log" || fail "up read /readyz of a build without migrate"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "an image whose probe refuses migrate as an unknown subcommand runs no migrate command: its servers start as before, without DISPATCH_MIGRATE_STEP, ready on /healthz and waited for there"
}

part_migrate_probe_settings() {

local case_ dep
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-probe-settings
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up whose probe lists the build's settings exited $RC: $(tail -n 5 "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
jq -e '.final_metrics_log == true' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record that the build's probe lists DISPATCH_FINAL_METRICS_LOG: $(jq -c '{final_metrics_log}' "$run_dir/state.json")"
dep=$(doc_of Deployment dispatch)
[ "$(sed -n 's/^ *- {name: DISPATCH_FINAL_METRICS_LOG, value: "\(.*\)"}$/\1/p' <<<"$dep")" = 1 ] ||
  fail "the Deployment dispatch of a build whose probe lists DISPATCH_FINAL_METRICS_LOG does not set it: $(grep -F DISPATCH_FINAL_METRICS_LOG <<<"$dep")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-probe-settings-unknown
FAKE_SETTINGS=unknown run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up whose build refuses envoy-dispatch settings as an unknown subcommand exited $RC: $(tail -n 5 "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
jq -e '.final_metrics_log == false' "$run_dir/state.json" >/dev/null ||
  fail "state.json records DISPATCH_FINAL_METRICS_LOG for a build with no settings subcommand: $(jq -c '{final_metrics_log}' "$run_dir/state.json")"
dep=$(doc_of Deployment dispatch)
[ -z "$(sed -n 's/^ *- {name: DISPATCH_FINAL_METRICS_LOG, value: "\(.*\)"}$/\1/p' <<<"$dep")" ] ||
  fail "the Deployment dispatch of a build with no settings subcommand sets DISPATCH_FINAL_METRICS_LOG: $(grep -F DISPATCH_FINAL_METRICS_LOG <<<"$dep")"
grep -qF 'refuses envoy-dispatch settings as an unknown subcommand' "$tmp/out" ||
  fail "up did not say the build has no settings subcommand: $(grep -F DISPATCH_FINAL_METRICS_LOG "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"

for case_ in "fail|envoy-dispatch settings exited 1: envoy-dispatch: settings: write /dev/stdout: broken pipe, so whether the build defines DISPATCH_FINAL_METRICS_LOG is unknown" \
  "empty|envoy-dispatch settings exited 0 and listed no setting, so whether the build defines DISPATCH_FINAL_METRICS_LOG is unknown"; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-probe-settings-${case_%%|*}
  FAKE_SETTINGS=${case_%%|*} run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  { ((RC != 0)) && grep -qF -- "${case_#*|}" "$tmp/out"; } ||
    fail "up went on past a probe whose settings listing is ${case_%%|*}, or did not name why: exit $RC: $(tail -n 5 "$tmp/out")"
  { [ -z "$(doc_of Deployment dispatch)" ] && ! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log"; } ||
    fail "up rendered or started Dispatch past a probe whose settings listing is ${case_%%|*}"
  run_cluster down --namespace "$ns"
  ((RC == 0)) || fail "down after the stopped up exited $RC: $(cat "$tmp/out")"
done
pass "the migrate probe marks the end of its envoy-dispatch settings listing in its log: a build that lists DISPATCH_FINAL_METRICS_LOG runs with it, a build that refuses settings as an unknown subcommand, one from before the settings table, runs without it and is named, and a listing that fails or lists no setting stops the command before any Dispatch is rendered, naming it"
}

start_sites_problems() {
  local lines sites helpers=" " guarded=" " used=" " called=" " f line fn what text
  lines=$(mktemp "$tmp/start-site-lines.XXXXXX") sites=$(mktemp "$tmp/start-sites.XXXXXX")
  for f in "${!classes[@]}"; do
    case ${classes[$f]} in
      helper) helpers+="$f " ;;
      guarded) guarded+="$f " ;;
      "exempt: "?*) ;;
      *) printf '%s\n' "$f is classified '${classes[$f]}', which is none of helper, guarded, or exempt with a reason" ;;
    esac
  done
  awk '
    function kind_of(c,   n, parts, i, p) {
      sub(/^(el)?if +/, "", c); sub(/; *then$/, "", c)
      gsub(/&&|\|\|/, "\034", c)
      n = split(c, parts, "\034")
      for (i = 1; i <= n; i++) {
        p = parts[i]; gsub(/^[ \t]+|[ \t]+$/, "", p)
        if (p ~ /^!/ || p !~ /MIGRATE_CARRIES|\.migrate_step|\.migrate_job != false/) return "x"
      }
      return "p"
    }
    function chain(   s, i) { s = ""; for (i = 1; i <= depth; i++) s = s (i > 1 ? "," : "") open[i] ":" branch[i] ":" kind[i]; return s }
    FNR == 1 { fn = ""; depth = 0; file = FILENAME; sub(/^.*\//, "", file) }
    /^[a-z_][a-z0-9_]*\(\) \{.*\}$/ { body = $0; sub(/^[^{]*\{/, "", body); print file ":" FNR "\t" substr($0, 1, index($0, "(") - 1) "\t" body "\t"; next }
    /^[a-z_][a-z0-9_]*\(\) \{/ { fn = substr($0, 1, index($0, "(") - 1); depth = 0; next }
    /^}$/ { fn = ""; depth = 0; next }
    {
      text = $0; sub(/^[[:space:]]+/, "", text)
      if (text == "" || substr(text, 1, 1) == "#") next
      print file ":" FNR "\t" (fn == "" ? "(top level)" : fn) "\t" text "\t" chain()
      if (fn == "") next
      if (text ~ /^if / && text ~ /; *then$/) { depth++; open[depth] = FNR; branch[depth] = "then"; kind[depth] = kind_of(text) }
      else if (text ~ /^elif / && depth > 0) { open[depth] = FNR; branch[depth] = "then"; kind[depth] = "x" }
      else if (text == "else" && depth > 0) { branch[depth] = "else" }
      else if (text ~ /^fi($|[ ;)|&])/ && depth > 0) { depth-- }
    }' "$@" >"$lines"
  awk -F'\t' -v helpers="$helpers" '
    BEGIN { n = split(helpers, h, " ") }
    {
      text = $3; what = ""
      if (text ~ /(^|[^A-Za-z0-9_$-])kube(ctl|_[a-z]+)?([^A-Za-z0-9_-][^|;&]*)? (scale|set image|rollout (restart|undo)|patch "?deploy)/) what = "kubectl"
      else if (text ~ /(apply_manifest|render_manifest)[^|;&]*[ \/"]dispatch\.yaml/) what = "dispatch.yaml"
      else for (i = 1; i <= n; i++) if (text ~ ("(^|[^A-Za-z0-9_$/.-])" h[i] "([ \t;)]|$)")) { what = h[i]; break }
      if (what == "") next
      if (text ~ /(scale_to|dispatch_scale_ready) +("[^"]*"|[^ ]+) +0([ ;)]|$)/ || text ~ /--replicas +0([ ;)]|$)/) next
      if (text ~ /scale_to +(dispatch-)?listener([ ;)]|$)/) next
      print $1 "\t" $2 "\t" what "\t" $4 "\t" text
    }' "$lines" >"$sites"
  grep -qP '\tkubectl\t' "$sites" && grep -qP '\tdispatch\.yaml\t' "$sites" ||
    printf '%s\n' "the start-site inventory found no kubectl scale or no render of dispatch.yaml in $*, so its reading of the lines is broken"
  while IFS=$'\t' read -r line fn what text; do
    [[ $helpers != *" $what "* ]] || called+="$what "
    if [ -z "${classes[$fn]:-}" ]; then
      printf '%s\n' "$line in $fn, which no class names, so it is neither guarded nor exempt with a reason: $text"
      continue
    fi
    used+="$fn "
  done < <(cut -f1-3,5- "$sites")
  awk -F'\t' -v fns="$guarded" '
    function at(where) { sub(/^.*:/, "", where); return where + 0 }
    NR == FNR {
      if ($3 ~ /migrate_probe_result|\.migrate_step/ && !(($2) in probe)) probe[$2] = $1
      if ($3 ~ /(^|[^A-Za-z0-9_])migrate_job_run( |$)/) { nm[$2]++; mline[$2, nm[$2]] = $1; mchain[$2, nm[$2]] = $4 }
      next
    }
    index(fns, " " $2 " ") {
      ok = 0
      if (($2 in probe) && at(probe[$2]) < at($1)) {
        n = split($4, c, ",")
        for (i = 1; i <= n; i++) { split(c[i], e, ":"); if (e[2] == "else" && e[3] == "p") ok = 1 }
        for (k = 1; !ok && k <= nm[$2]; k++) {
          if (at(mline[$2, k]) >= at($1)) continue
          m = split(mchain[$2, k], mc, ","); good = 1
          for (j = 1; j <= m; j++) if (index("," $4 ",", "," mc[j] ",") == 0) { split(mc[j], e, ":"); if (e[2] != "then" || e[3] != "p") good = 0 }
          ok = good
        }
      }
      if (!ok) printf "%s in %s, which is classified guarded, starts where a build that carries migrate can reach it without the probe of its image and then its migrate step (migrate_job_run): %s\n", $1, $2, $5
    }' "$lines" "$sites"
  for f in "${!classes[@]}"; do
    [[ $used == *" $f "* ]] || printf '%s\n' "$f is classified ${classes[$f]%%:*}, but holds no start site of cluster.sh or a file it sources"
    [ "${classes[$f]}" != helper ] || [[ $called == *" $f "* ]] || printf '%s\n' "$f is classified helper, but no start site of cluster.sh or a file it sources calls it"
  done
  printf 'sites %s\n' "$(wc -l <"$sites")" >&3
}

part_start_sites() {

local -A classes=(
  [scale_to]=helper
  [dispatch_scale_ready]=helper
  [apply_dispatch_one]=helper
  [apply_dispatch]=helper
  [dispatch_roll]=helper
  [apply_dispatch_rank]=helper
  [apply_dispatch_fleet]=helper
  [postgres_up]="exempt: it scales the copy's Postgres, which holds no Dispatch server"
  [dispatch_start]=guarded
  [dispatch_rollout]=guarded
  [copy_run]=guarded
  [replay_prepare_start_dispatch]=guarded
  [replay_fleet_build_up]=guarded
  [replay_rollback_after_ddl]=guarded
  [up_run]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [redeploy_apply]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [github_fake_start]="exempt: it renders each Deployment at 0 replicas again with the merge window, of the build state.json names, whose probe set its migrate step setting and readiness path; dispatch_start, which its callers run next, runs the migrate step before it scales any of them"
  [session_list_drop]="exempt: it renders each Deployment at 0 replicas again with the copy's own listener in place of the session list's front, of the build state.json names, whose probe set its migrate step setting and readiness path; dispatch_start, which calls it first, runs the migrate step before it scales any of them"
  [held_bus_up]="exempt: it renders each Deployment at 0 replicas again with the listener Dispatch calls, of the build state.json names, whose probe set its migrate step setting and readiness path; dispatch_start, which the start step runs next, runs the migrate step before it scales any of them"
  [stub_embed_up]="exempt: it rolls the run's own Deployments, of the build whose probe and migrate step ran before its servers first started, to a render that adds the stub embedder"
  [session_list_roll]="exempt: it rolls the run's own Deployments, of the build whose probe and migrate step ran before its servers first started, to a render that names the session list's front, or the copy's own listener again"
  [access_accounts_give]="exempt: it rolls the run's own Deployments, of the build whose probe and migrate step ran before its servers first started, to a render that adds DISPATCH_ACCESS_ACCOUNTS"
  [replay_phase_stop_pods]="exempt: it scales the run's own api and rooms Deployments, of the build whose probe and migrate step ran before its servers first started, back to their replicas once step 4 of the pre-window phase, which runs on layout split and so beside no --fleet build, has seen their pods gone"
  [replay_prewindow]="exempt: it scales the run's own dispatch-worker, of the build whose probe and migrate step ran before its servers first started, back to its replicas at step 7 of the pre-window phase, which runs on layout split and so beside no --fleet build, after its step 2 scaled it to 0"
)
local problems count mutated=$tmp/cluster-mutated.sh s
local -a sourced=()
# shellcheck disable=SC2016 # cluster.sh's source lines, matched as written
while IFS= read -r s; do
  [ -f "${cluster%/*}/$s" ] || fail "cluster.sh sources $s, which is not beside it"
  sourced+=("${cluster%/*}/$s")
done < <(sed -n 's|^source "\$here/\([^"]*\)"$|\1|p' "$cluster")
((${#sourced[@]} > 0)) || fail "the start-site inventory found no file that cluster.sh sources, so its reading of the source lines is broken"
problems=$(start_sites_problems "$cluster" "${sourced[@]}" 3>"$tmp/start-sites-count")
[ -z "$problems" ] || fail "$(printf '%s\n' "R18's start sites of $cluster and the files it sources:" "$problems")"
count=$(awk '{ print $2 }' "$tmp/start-sites-count")
pass "each of the $count start sites of cluster.sh and the files it sources (${sourced[*]##*/}) (a scale above 0 of a Deployment other than the two listeners, a set image, or a render of dispatch.yaml, each a helper's or the call of one) is a helper's, guarded by the probe of its build's image and then, on every path a build that carries migrate takes, its migrate step, or exempt with its reason"

awk '/^replay_fleet_build_up\(\) \{/ { f = 1 } f && /migrate_job != false/ { sub(/; then$/, " \\&\\& [ -z \"${FAST:-}\" ]; then") } /^}$/ { f = 0 } 1' "$cluster" >"$mutated"
# shellcheck disable=SC2016 # cluster.sh's own text, matched as written
grep -qF '&& [ -z "${FAST:-}" ]; then' "$mutated" || fail "the start-site case could not put a second condition on replay_fleet_build_up's migrate step"
problems=$(start_sites_problems "$mutated" "${sourced[@]}" 3>/dev/null)
# shellcheck disable=SC2016 # the problem quotes cluster.sh's line as written
grep -qF 'in replay_fleet_build_up, which is classified guarded, starts where a build that carries migrate can reach it without the probe of its image and then its migrate step (migrate_job_run): apply_dispatch_fleet "$d" "$image" on /readyz' <<<"$problems" ||
  fail "a fleet build's start after a migrate step a second condition can skip was not named: $problems"
pass "a start after a migrate step that a condition beside the probe's answer can skip is named, although it comes after that step in the function's lines"
}

selects() {
  local kv
  local -a sel=() labels=()
  mapfile -t sel < <(awk '/^  selector:$/ { on = 1; next } on && /^    [^ ]/ { sub(/^ +/, ""); print; next } on { exit }' <<<"$1")
  mapfile -t labels < <(awk '/^  template:$/ { t = 1 } t && /^      labels:$/ { on = 1; next } on && /^        [^ ]/ { sub(/^ +/, ""); print; next } on { exit }' <<<"$2")
  ((${#sel[@]} > 0)) || return 1
  for kv in "${sel[@]}"; do
    printf '%s\n' "${labels[@]}" | grep -qxF -- "$kv" || return 1
  done
}

part_layout_split() {

local api worker want svc bad flags
# shellcheck disable=SC2054 # each --*-pools value is one comma-separated flag value, not two elements
local split_args=(--layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi --api-pools DISPATCH_POOL_SIZE_SHARED=48,DISPATCH_POOL_SIZE_LEASES=40
  --worker-cpu 4 --worker-memory 8Gi --worker-pools DISPATCH_POOL_SIZE_OUTBOX=4,DISPATCH_POOL_SIZE_SHARED=16)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-split
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split_args[@]}"
((RC == 0)) || fail "up --layout split exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
jq -e '.layout == "split" and .deployments == [
  {name: "dispatch", roles: ["api", "rooms"], replicas: 2, cpu: "8", memory: "16Gi", pools: {DISPATCH_POOL_SIZE_SHARED: "48", DISPATCH_POOL_SIZE_LEASES: "40"}},
  {name: "dispatch-worker", roles: ["worker"], replicas: 1, cpu: "4", memory: "8Gi", pools: {DISPATCH_POOL_SIZE_OUTBOX: "4", DISPATCH_POOL_SIZE_SHARED: "16"}}]' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not keep the layout and its Deployments: $(jq -c '{layout, deployments}' "$run_dir/state.json")"
api=$(doc_of Deployment dispatch) worker=$(doc_of Deployment dispatch-worker)
for want in '            - {name: DISPATCH_ROLES, value: "api,rooms"}' '            - {name: DISPATCH_POOL_SIZE_SHARED, value: "48"}' \
  '            - {name: DISPATCH_POOL_SIZE_LEASES, value: "40"}' '              cpu: "8"' '              memory: 16Gi' \
  "              value: http://dispatch.$ns.svc:8766"; do
  grep -qxF -- "$want" <<<"$api" || fail "the Deployment dispatch lacks '$want': $api"
done
for want in '            - {name: DISPATCH_ROLES, value: "worker"}' '            - {name: DISPATCH_POOL_SIZE_OUTBOX, value: "4"}' \
  '            - {name: DISPATCH_POOL_SIZE_SHARED, value: "16"}' '              cpu: "4"' '              memory: 8Gi' \
  "              value: http://dispatch.$ns.svc:8766"; do
  grep -qxF -- "$want" <<<"$worker" || fail "the Deployment dispatch-worker lacks '$want': $worker"
done
! grep -q 'DISPATCH_POOL_SIZE_OUTBOX' <<<"$api" || fail "the api Deployment sizes the worker's outbox pool"
{ grep -q -- 'scale deployment dispatch --replicas 2' "$fake/kubectl.log" && grep -q -- 'scale deployment dispatch-worker --replicas 1' "$fake/kubectl.log"; } ||
  fail "up did not start each Deployment at its replicas: $(grep 'scale deployment' "$fake/kubectl.log")"
for svc in dispatch dispatch-pprof; do
  selects "$(doc_of Service "$svc")" "$api" || fail "Service $svc does not select the pods of dispatch: $(doc_of Service "$svc")"
  ! selects "$(doc_of Service "$svc")" "$worker" || fail "Service $svc selects the pods of dispatch-worker: $(doc_of Service "$svc")"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --layout split exited $RC: $(cat "$tmp/out")"
pass "up --layout split renders the Deployment dispatch of api,rooms and dispatch-worker of worker, each with its roles, size, pool sizes and replicas, keeps them in state.json, and the Services the load calls select the api pods alone"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-all
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-cpu 9 --dispatch-memory 24Gi
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
api=$(doc_of Deployment dispatch)
{ [ -n "$api" ] && [ -z "$(doc_of Deployment dispatch-worker)" ]; } || fail "layout all does not render one Deployment of Dispatch"
! grep -q 'DISPATCH_ROLES' <<<"$api" || fail "layout all sets DISPATCH_ROLES"
selects "$(doc_of Service dispatch)" "$api" || fail "layout all's Service does not select its pods"
{ [ "$(grep -cxF '              cpu: "9"' <<<"$api")" = 2 ] && [ "$(grep -cxF '              memory: 24Gi' <<<"$api")" = 2 ]; } ||
  fail "layout all's Deployment does not request and limit --dispatch-cpu 9 and --dispatch-memory 24Gi: $api"
jq -e '.layout == "all" and .deployments == [{name: "dispatch", roles: ["all"], replicas: 1, cpu: "9", memory: "24Gi", pools: {}}]' \
  "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not keep layout all with its --dispatch-cpu and --dispatch-memory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"

for bad in "--layout both|--layout 'both' is not all" "--api-replicas 2|--api-replicas is only for --layout split" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_OUTBOX=2|sizes DISPATCH_POOL_SIZE_OUTBOX, a pool the api,rooms Deployment does not open" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_NOPE=2|holds 'DISPATCH_POOL_SIZE_NOPE=2', which is not SETTING=SIZE" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_SHARED=0|gives DISPATCH_POOL_SIZE_SHARED '0', not a whole number" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_SHARED=8,DISPATCH_POOL_SIZE_SHARED=9|gives DISPATCH_POOL_SIZE_SHARED twice" \
  "--layout split --worker-cpu 0|--worker-cpu '0' is not whole cores" "--dispatch-cpu 100|--dispatch-cpu '100' is not whole cores"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing ${bad%%|*}"
done
pass "layout all still renders the one Deployment of every role with no roles setting, and every malformed layout flag is refused by name before anything is created"
}

part_layout_split_settings() {

local image split_args=(--layout split --api-pools DISPATCH_POOL_SIZE_SHARED=48 --worker-pools DISPATCH_POOL_SIZE_OUTBOX=4)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-split-settings-refused
FAKE_SETTINGS_OMIT="DISPATCH_ROLES DISPATCH_POOL_SIZE_OUTBOX" run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split_args[@]}"
image=$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/state.json")
{ [ -z "$(doc_of Deployment dispatch)" ] && [ -z "$(doc_of Deployment dispatch-worker)" ] && [ -z "$(job_creates migrate-dispatch 0)" ]; } ||
  fail "up --layout split created a Dispatch Deployment or migrate Job on an image that reads no role settings"
{ ((RC != 0)) &&
  grep -qF "up: --layout split sets DISPATCH_ROLES DISPATCH_POOL_SIZE_OUTBOX DISPATCH_POOL_SIZE_SHARED, and the image $image lists no DISPATCH_ROLES DISPATCH_POOL_SIZE_OUTBOX in its settings table" "$tmp/out" &&
  grep -qF 'The run has made the lock dispatch-loadtest-lock, the run'"'"'s Secrets, the Postgres StatefulSet, the NATS hub, the token issuer and the two listeners: cluster.sh down' "$tmp/out"; } ||
  fail "up --layout split on an image whose settings table lacks DISPATCH_ROLES and DISPATCH_POOL_SIZE_OUTBOX did not stop naming the image, each name and what the run made: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused up exited $RC: $(cat "$tmp/out")"
pass "up --layout split on an image whose settings table lacks DISPATCH_ROLES and a pool it sets stops after its probe and before any Dispatch Deployment or migrate Job, naming the image, each name and what the run had made"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-split-settings
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split_args[@]}"
((RC == 0)) || fail "up --layout split on an image that lists every role setting exited $RC: $(tail -n 5 "$tmp/out")"
{ [ -n "$(doc_of Deployment dispatch)" ] && [ -n "$(doc_of Deployment dispatch-worker)" ]; } ||
  fail "up --layout split on an image that lists every role setting did not apply both Deployments"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --layout split exited $RC: $(cat "$tmp/out")"
pass "up --layout split on an image that lists DISPATCH_ROLES and each pool it sets applies both Deployments"
}

part_layout_samples() {

# shellcheck disable=SC2030,SC2031 # cluster.sh's run state (LOADTEST_CLUSTER_ROOT, RUN_DIR) stays in this part's subshell
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  NS=$ns
  LOADTEST_CLUSTER_ROOT=$tmp/root-layout-samples
  # shellcheck disable=SC2034 # set_run, which cluster.sh defines, reads it
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run lt-20261028t120000-abcd
  mkdir -p "$RUN_DIR/tmp"
  write_pods 0
  split_pods
  mkdir -p "$fake/cgroup"
  printf 'usage_usec 123456\nuser_usec 100000\nsystem_usec 23456\nnr_periods 0\nnr_throttled 0\nthrottled_usec 0\n' >"$fake/cgroup/cpu.stat"
  echo '1600000 100000' >"$fake/cgroup/cpu.max"
  echo 1048576 >"$fake/cgroup/memory.current"
  printf 'anon 1040384\nfile 8192\nactive_file 4096\ninactive_file 4096\n' >"$fake/cgroup/memory.stat"
  echo 34359738368 >"$fake/cgroup/memory.max"
  printf '%s\n' \
    '   7       0 loop0 52 0 2104 5 3 0 24 1 0 20 6 0 0 0 0 0 0' \
    '   8       0 sda 9821 301 610922 4012 51234 20871 3022176 88123 0 60001 92135 0 0 0 0 1200 120' \
    '   8       1 sda1 9700 300 600000 4000 51000 20800 3000000 88000 0 60000 92000 0 0 0 0 0 0' \
    '   8      15 sda15 21 0 168 1 2 0 16 0 0 3 1 0 0 0 0 0 0' \
    ' 259       0 nvme0n1 312 0 2496 40 880412 0 7043296 9123 0 81234 9163 0 0 0 0 0 0' \
    ' 259       1 nvme0n1p1 300 0 2400 39 880000 0 7040000 9120 0 81200 9159 0 0 0 0 0 0' \
    ' 253       0 dm-0 9500 0 600000 4100 0 0 0 0 0 4100 4100 0 0 0 0 0 0' \
    '   1       0 ram0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0' \
    ' 252       0 zram0 40 0 320 1 77 0 616 2 0 3 3 0 0 0 0 0 0' >"$fake/diskstats"
  printf '4321.50 9000.00\n' >"$fake/uptime"
  printf 'processor\t: 0\nmodel name\t: Intel(R) Xeon(R) CPU @ 2.20GHz\nprocessor\t: 1\nmodel name\t: Intel(R) Xeon(R) CPU @ 2.20GHz\n' >"$fake/cpuinfo"
  rm -f -- "$fake/sample-every"
  out=$RUN_DIR/cgroup.jsonl
  FAKE_SAMPLE=1 sample_dispatch_loop dispatch "$out" &
  loop=$!
  # shellcheck disable=SC2329 # wait_for calls it by name
  sampled() { [ "$(jq -r 'select(.error == "") | .pod' "$out" 2>/dev/null | sort -u | wc -l)" -ge 3 ]; }
  wait_for "a good sample of each of the three Dispatch pods in $out" sampled
  kill "$loop" 2>/dev/null || true
  [ "$(jq -r 'select(.error == "") | "\(.pod) \(.deployment) \(.role) \(.container)"' "$out" | sort -u)" = "$(printf '%s\n' \
    'dispatch-a1 dispatch dispatch envoy-dispatch' 'dispatch-a2 dispatch dispatch envoy-dispatch' \
    'dispatch-worker-w1 dispatch-worker dispatch envoy-dispatch')" ] ||
    fail "the sampler's lines do not name each Dispatch pod's Deployment: $(jq -c 'select(.error == "")' "$out" | sort -u)"
  ! jq -e 'select(.error == "" and .pod == "dispatch-worker-w1" and .deployment != "dispatch-worker")' "$out" >/dev/null ||
    fail "a line of the worker pod names another Deployment"
  [ "$(jq -c 'select(.error == "") | .diskstats' "$out" | sort -u)" = '[{"device":"sda","writes":51234,"sectors_written":3022176},{"device":"nvme0n1","writes":880412,"sectors_written":7043296},{"device":"dm-0","writes":0,"sectors_written":0}]' ] ||
    fail "the sampler's lines do not hold the writes and sectors written of each whole disk of the node's /proc/diskstats alone, with no partition, loop or ram device: $(jq -c 'select(.error == "") | .diskstats' "$out" | sort -u)"
  jq -s -e 'map(select(.error == "")) | length > 0 and all(.uptime_s == 4321.5 and .cpu_model == "Intel(R) Xeon(R) CPU @ 2.20GHz")' "$out" >/dev/null ||
    fail "the sampler's lines do not hold the node's uptime and processor model: $(jq -c 'select(.error == "") | [.uptime_s, .cpu_model]' "$out" | sort -u)"
  [ "$(sort -u "$fake/sample-every")" = "$(printf '%s\n' 'dispatch-a1 envoy-dispatch 1' 'dispatch-a2 envoy-dispatch 1' 'dispatch-worker-w1 envoy-dispatch 5')" ] ||
    fail "the sampler does not read each api pod's envoy-dispatch every second and the worker's every 5 s: $(sort -u "$fake/sample-every" 2>/dev/null)"
)
pass "the sampler streams every Dispatch pod of every Deployment, the worker's among them, each api pod's every second and the worker's every 5 s, and each line names the pod's Deployment and holds the node's uptime, processor model and writes of each whole disk"
}

part_layout_json() {

replay_mix_setup "$tmp/root-layout-json" --layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi \
  --api-pools DISPATCH_POOL_SIZE_SHARED=48 --worker-cpu 4 --worker-memory 8Gi
split_pods
printf '{"at":"2026-12-20T10:00:00.000000Z","role":"dispatch","deployment":"dispatch-worker","pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,"throttled_usec":0,"cpu_max":"400000 100000","memory_current":1,"inactive_file":0,"memory_max":"max","error":""}\n' >>"$run_dir/cgroup.jsonl"
printf '{"at":"2099-01-01T00:00:00.000000Z","role":"dispatch","deployment":"dispatch-worker","pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":7,"throttled_usec":0,"cpu_max":"400000 100000","memory_current":1,"inactive_file":0,"memory_max":"max","error":""}\n' >>"$run_dir/cgroup.jsonl"
FAKE_CP_GROWING=$run_dir/cgroup.jsonl run_cluster replay-mix --namespace "$ns" lj --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --goroutine-interval 60s "${embed_args[@]}"
((RC == 0)) || fail "replay-mix on layout split exited $RC: $(cat "$tmp/out")"
jq -e --arg nats "$(jq -r .images.nats "$run_dir/state.json")" --arg listener "$(jq -r .images.listener "$run_dir/state.json")" --arg dispatch "$(jq -r .images.dispatch "$run_dir/state.json")" '. == {layout: "split",
  deployments: [{name: "dispatch", roles: ["api", "rooms"], replicas: 2, cpu: "8", memory: "16Gi", pools: {DISPATCH_POOL_SIZE_SHARED: "48"}},
    {name: "dispatch-worker", roles: ["worker"], replicas: 1, cpu: "4", memory: "8Gi", pools: {}}],
  pods: [{pod: "dispatch-a1", deployment: "dispatch", roles: ["api", "rooms"]}, {pod: "dispatch-a2", deployment: "dispatch", roles: ["api", "rooms"]},
    {pod: "dispatch-worker-w1", deployment: "dispatch-worker", roles: ["worker"]}],
  bus: {image: $nats, servers: 3, claim_gib: 31, storage_class: "premium-rwo"},
  listeners: [{name: "listener", image: $listener}, {name: "dispatch-listener", image: $dispatch}]}' "$run_dir/steps/lj/layout.json" >/dev/null ||
  fail "layout.json does not give the layout, each Deployment, each pod's Deployment and roles, the hub and both listeners: $(cat "$run_dir/steps/lj/layout.json" 2>/dev/null)"
grep -qF -- " -goroutine-interval 60s " <(grep '^replay-mix-lj ' "$fake/runner-starts") ||
  fail "the replay did not take --goroutine-interval 60s: $(grep '^replay-mix-lj ' "$fake/runner-starts")"
grep -qF -- " -dispatch-pods http://dispatch-pods.$ns.svc:8766 " <(grep '^replay-mix-lj ' "$fake/runner-starts") ||
  fail "a split run's replay does not read each Dispatch pod by name: $(grep '^replay-mix-lj ' "$fake/runner-starts")"
cmp -s "$run_dir/steps/lj/layout.json" "$fake/runner/work/steps/lj/layout.json" || fail "layout.json did not reach the runner's step directory"
grep -qF '"pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,' "$fake/runner/work/steps/lj/cgroup.jsonl" 2>/dev/null ||
  fail "the run's cgroup samples did not reach the runner's step directory"
{ gzip -dc "$fake/runner/work/steps/lj/cgroup-step.jsonl.gz" >"$tmp/cgroup-step.jsonl" 2>/dev/null &&
  grep -qF '"at":"2099-01-01T00:00:00.000000Z"' "$tmp/cgroup-step.jsonl" && ! grep -qF '"at":"2026-12-20T10:00:00.000000Z"' "$tmp/cgroup-step.jsonl"; } ||
  fail "the runner's step directory does not hold the run's cgroup samples from the step's start on, and none before it, in cgroup-step.jsonl.gz"
grep -qE 'job-files .* cgroup-step\.jsonl\.gz cgroup\.json ' "$fake/kubectl.log" || fail "job-files does not ship cgroup-step.jsonl.gz and cgroup.json"
put=$(rline ':/work/steps/lj/layout.json'); judge=$(rline 'loadgen judge-input')
{ [ -n "$put" ] && [ -n "$judge" ] && ((put < judge)); } || fail "layout.json reached the runner after judge-input ran (put $put, judge-input $judge)"
list=$(rline "get deployments,pods -l dispatch-loadtest/run=$run -L dispatch-loadtest/deployment,dispatch-loadtest/api -o wide")
slices=$(rline "get endpointslices.discovery.k8s.io -l kubernetes.io/service-name=dispatch -o custom-columns=")
runat=$(rline 'run -source mix')
{ [ -n "$list" ] && [ -n "$slices" ] && [ -n "$runat" ] && ((list < runat && slices < runat)) &&
  grep -qxF "cluster.sh: replay-mix lj: the copy's Deployments and pods at the window's start:" "$tmp/out" &&
  grep -qxF 'pod/dispatch-worker-w1 2/2 Running dispatch-worker false' "$tmp/out" &&
  grep -qxF "cluster.sh: replay-mix lj: the endpoints of Service dispatch at the window's start:" "$tmp/out" &&
  grep -q '^dispatch-x1y2 dispatch' "$tmp/out" && ! grep -q '^dispatch-x1y2 .*dispatch-worker' "$tmp/out"; } ||
  fail "replay-mix did not log the copy's Deployments and pods, and Service dispatch's endpoints of its api pods alone, before the window's run (listing $list, slices $slices, run $runat): $(cat "$tmp/out")"
for dep in dispatch dispatch-worker; do
  { grep -q -- "scale deployment $dep --replicas 0" "$fake/kubectl.log" &&
    grep -qF -- "dispatch-loadtest/run=$run,dispatch-loadtest/deployment=$dep -o name" "$fake/kubectl.log"; } ||
    fail "replay-mix's final stop did not scale $dep to 0 and wait on its pods"
done
FAKE_SLICES_FORBIDDEN=1 run_cluster replay-mix --namespace "$ns" lk --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC == 0)) && grep -qxF "cluster.sh: replay-mix lk: the copy's Deployments and pods at the window's start:" "$tmp/out" &&
  grep -qxF 'pod/dispatch-worker-w1 2/2 Running dispatch-worker false' "$tmp/out" &&
  grep -q "^the Service's endpoints were not read: .*forbidden" "$tmp/out"; } ||
  fail "a refused EndpointSlices read did not leave the Deployments and pods logged and say the Service's endpoints were not read (exit $RC): $(cat "$tmp/out")"
run_cluster replay-mix --namespace "$ns" lf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --fleet "$commit_ok:1,dddddddddddddddddddddddddddddddddddddddd:1"
{ ((RC != 0)) && grep -qF -- '--fleet and --rollback-after-ddl run a build as one Deployment of every role' "$tmp/out"; } ||
  fail "replay-mix took --fleet on layout split: $(cat "$tmp/out")"
[ ! -d "$run_dir/steps/lf" ] || fail "the refused --fleet made its step directory"
cp -- "$run_dir/state.json" "$tmp/layout-state.json"
jq 'del(.listeners)' "$tmp/layout-state.json" >"$run_dir/state.json"
run_cluster replay-mix --namespace "$ns" l1 --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix on a run whose state.json names no listeners exited $RC: $(tail -n 5 "$tmp/out")"
jq -e '[.listeners[].name] == ["listener"]' "$run_dir/steps/l1/layout.json" >/dev/null ||
  fail "layout.json names a second listener for a run made with one: $(jq -c .listeners "$run_dir/steps/l1/layout.json")"
jq '.listeners = ["listener", "dispatch-listener"]' "$run_dir/state.json" >"$run_dir/state.json.new" && mv -- "$run_dir/state.json.new" "$run_dir/state.json"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on layout split exited $RC: $(cat "$tmp/out")"
pass "replay-mix writes layout.json (the layout, each Deployment's roles, replicas, pod size and pool sizes, each pod's Deployment and roles), puts it and the cgroup samples in the runner's step directory before judge-input, ships the samples from the step's start on as cgroup-step.jsonl.gz, logs the copy's Deployments, pods and endpoints at the window's start, stops each Deployment, and refuses --fleet on layout split"
}

part_rollout_split() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd d dep new create complete apply_w status_w apply_a status_a pgstop hist_w
export FAKE_MIGRATE=carries
replay_mix_setup "$tmp/root-rollout-split" --layout split --api-replicas 2 --grace-seconds 0 --prestop-seconds 0
split_pods "$(jq -r .images.dispatch "$run_dir/state.json")"
for d in dispatch dispatch-worker; do
  dep=$(doc_of Deployment "$d")
  { grep -qxF '      terminationGracePeriodSeconds: 0' <<<"$dep" && grep -qxF '                command: [sleep, "0"]' <<<"$dep" &&
    grep -qxF '      maxSurge: 1' <<<"$dep" && grep -qxF '      maxUnavailable: 0' <<<"$dep"; } ||
    fail "the Deployment $d is not rolled one pod at a time with the grace and preStop wait of 0: $dep"
done
jq -e '.grace_seconds == 0 and .prestop_seconds == 0' "$run_dir/state.json" >/dev/null || fail "state.json does not keep the grace and preStop seconds"
run_cluster replay-mix --namespace "$ns" rs --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --rollout-at 30s --to-commit "$commit_roll"
((RC == 0)) || fail "replay-mix --rollout-at on layout split exited $RC: $(cat "$tmp/out")"
new=$(jq -r .images.dispatch "$run_dir/state.json")
create=$(job_event create migrate-dispatch "$base"); complete=$(job_event poll migrate-dispatch "$base" Complete)
apply_w=$(kube_after "${complete:-0}" ' apply --server-side ')
status_w=$(kube_after "${complete:-0}" 'rollout status deployment/dispatch-worker ')
apply_a=$(kube_after "${status_w:-0}" ' apply --server-side ')
status_a=$(kube_after "${complete:-0}" 'rollout status deployment/dispatch --timeout')
pgstop=$(rline2 pg-rs 'kill -TERM')
{ [ -n "$create" ] && [ -n "$complete" ] && [ -n "$apply_w" ] && [ -n "$status_w" ] && [ -n "$apply_a" ] && [ -n "$status_a" ] &&
  ((create < complete && complete < apply_w && apply_w < status_w && status_w < apply_a && apply_a < status_a && status_a < pgstop)); } ||
  fail "the roll is not the migrate Job, then dispatch-worker rolled and waited for, then dispatch, inside the window (create $create, complete $complete, worker $apply_w/$status_w, api $apply_a/$status_a, pg-statements stop $pgstop)"
for d in dispatch dispatch-worker; do
  grep -qxF "          image: $new" <<<"$(doc_of Deployment "$d")" || fail "the Deployment $d was not rolled to $new"
done
jq -e --arg old "$commit_ok" '.migrate_job == {name: "migrate-dispatch", completed_at: "2026-12-20T10:00:00Z"}
  and ([.pods[] | "\(.pod) \(.deployment) \(.build)"] | sort) == ["dispatch-a1 dispatch \($old)", "dispatch-a2 dispatch \($old)", "dispatch-worker-w1 dispatch-worker \($old)"]' \
  "$run_dir/steps/rs/rollout.json" >/dev/null || fail "rollout.json does not name the migrate Job and each pod's Deployment and build: $(cat "$run_dir/steps/rs/rollout.json" 2>/dev/null)"
for d in dispatch-worker dispatch; do
  grep -A1 -F "cluster.sh: deployment $d rolled to $new," "$tmp/out" | grep -qxF "deployment.apps/$d" ||
    fail "replay-mix did not log the rollout history of $d after its roll to $new: $(cat "$tmp/out")"
done
hist_w=$(kube_after "${complete:-0}" 'rollout history deployment/dispatch-worker')
{ [ -n "$hist_w" ] && ((status_w < hist_w && hist_w < apply_a)); } ||
  fail "the rollout history of dispatch-worker was not read after its roll and before dispatch's (status $status_w, history $hist_w, next apply $apply_a)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the split roll exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a roll of layout split runs the to-build's migrate Job to completion, then rolls dispatch-worker and then dispatch, each waited for and its rollout history logged, inside the window, and rollout.json names the Job and each pod; --grace-seconds 0 --prestop-seconds 0 render in each Deployment"

reset_fake
# shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
export LOADTEST_CLUSTER_ROOT=$tmp/root-rollout-defaults
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
dep=$(doc_of Deployment dispatch)
{ grep -qxF '      terminationGracePeriodSeconds: 35' <<<"$dep" && grep -qxF '                command: [sleep, "5"]' <<<"$dep"; } ||
  fail "the default render is not production's 35 s of grace and 5 s of preStop wait: $dep"
run_cluster down --namespace "$ns"
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --grace-seconds 3 --prestop-seconds 5
{ ((RC != 0)) && grep -qF -- '--prestop-seconds 5 is above --grace-seconds 3' "$tmp/out"; } || fail "up took a preStop wait above the grace: $(cat "$tmp/out")"
no_create || fail "up created something before refusing a preStop wait above the grace"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  listings=$tmp/rollout-listings.jsonl
  printf '%s\n' \
    '{"at":"T0","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":null},{"pod":"dispatch-worker-x","deployment":"dispatch-worker","image":"img-old","started_at":"S9","ready_at":"R9","deleted_at":null}]}' \
    '{"at":"T1","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":null},{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":null,"deleted_at":null},{"pod":"dispatch-worker-x","deployment":"dispatch-worker","image":"img-old","started_at":"S9","ready_at":"R9","deleted_at":null}]}' \
    '{"at":"T2","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":"D2"},{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":"R2","deleted_at":null}]}' \
    '{"at":"T3","pods":[{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":"R2","deleted_at":null}]}' >"$listings"
  got=$(rollout_json "$listings" '{"name":"migrate-dispatch","completed_at":"C"}' '{"img-old":"aaa","img-new":"ddd"}') || fail "rollout_json failed"
  jq -e '. == {migrate_job: {name: "migrate-dispatch", completed_at: "C"}, pods: [
    {pod: "dispatch-old", deployment: "dispatch", build: "aaa", started_at: "S0", ready_at: "R0", deleted_at: "D2"},
    {pod: "dispatch-worker-x", deployment: "dispatch-worker", build: "aaa", started_at: "S9", ready_at: "R9", deleted_at: "T2"},
    {pod: "dispatch-new", deployment: "dispatch", build: "ddd", started_at: "S1", ready_at: "R2", deleted_at: null}]}' <<<"$got" >/dev/null ||
    fail "rollout_json did not give each pod's build, start, readiness and deletion: $got"
)
pass "the grace and preStop wait default to production's 35 s and 5 s and a wait above the grace is refused; rollout.json gives each pod's build, its start and readiness, and its deletion from its deletionTimestamp or the first listing it was gone from"
}

tenfold_seed_setup() {
local incluster_loadgen=$tmp/incluster-loadgen incluster_fixturebuckets=$tmp/incluster-fixturebuckets
go build -o "$incluster_loadgen" ./loadtest
chmod +x "$incluster_loadgen"
go build -o "$incluster_fixturebuckets" ./internal/testnats/cmd/fixturebuckets
export LOADTEST_CLUSTER_IN_CLUSTER=1 "LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets"
envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
oldimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'a%.0s' {1..64})
incluster_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}"
  --dispatch-image "$envimg" --listener-image "ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'c%.0s' {1..64})"
  --legion-sample "$legion_sample")
mix_args=(--mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 2m --name ts "${embed_args[@]}")
seed_fake_args=(--github-fake sample --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})"
  --merge-window-no-record "the test's merge window worker has no record of the day" --merges-per-day 100)
}

part_tenfold_seed() {

local envimg oldimg mix_args incluster_args seed_fake_args bad seed_flags flags run_dir created seedfin_at mult_at run_at created_at trigger_at heads_at given_at served_at asked_at
tenfold_seed_setup

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-refusals
for bad in "--seed --dump-bucket $restore_bucket --dump-prefix $restore_prefix|are two sources of the copy's data" \
  "--seed ${cloudsql_args[*]}|not into --database cloudsql" \
  "--seed --multiple 2|it takes no --multiple" \
  "--seed --private-projects ACME|it takes no --multiple" \
  "--seed --build-start $copy_build_start|it takes no --multiple" \
  "--seed --seed-image ghcr.io/cybermonklabs/legion/envoy:old|is not registry/repository@sha256:<digest>" \
  "--seed --seed-multiple 0|--seed-multiple '0' is not a whole number >= 1" \
  "--seed --background-multiple 2 --phase-duration 5m --embed-pending 1500|give a --seed-multiple of at least 2" \
  "--seed-multiple 2 --dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects none|belong to --seed" \
  "--seed-image $oldimg --dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects none|belong to --seed"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" "${flags[@]}" "${mix_args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "tenfold created something before refusing ${bad%%|*}"
done
for flags in "" "--github-fake sample --github-fake-image ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})"; do
  read -r -a seed_flags <<<"$flags"
  run_cluster tenfold "${incluster_args[@]}" --merge-window-no-record "the test's merge window worker has no record of the day" ${seed_flags[@]+"${seed_flags[@]}"} --seed "${mix_args[@]}"
  { ((RC != 0)) && grep -qF -- "tenfold: --seed stages stored pull requests for delivery reconcile's attribution pass in the window, which runs only on a copy with a GitHub App and delivery settings: give --github-fake and --merges-per-day" "$tmp/out"; } ||
    fail "tenfold --seed ${flags:-with neither} was not refused naming --github-fake and --merges-per-day: $(tail -n 3 "$tmp/out")"
  no_create || fail "tenfold created something before refusing --seed ${flags:-with neither}"
done

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed
export FAKE_FAST_SLEEP=$replay_fast_sleep
export "${pod_dsn_env[@]}"
rm -f "$fake/gh.log"
export FAKE_COPY_SOURCE=seed
run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
[ ! -s "$fake/gh.log" ] || fail "in-cluster tenfold --seed called gh: $(cat "$fake/gh.log")"
for job in seed seed-refs seed-finish; do
  grep -q "^$job " "$fake/runner-starts" || fail "tenfold --seed ran no loadgen $job: $(cut -d' ' -f1 "$fake/runner-starts" | tr '\n' ' ')"
done
{ [ ! -s "$fake/restore-job.log" ] && [ ! -s "$fake/restore-runs" ]; } || fail "tenfold --seed restored a dump"
grep -q '^ *storage: 100Gi$' "$fake/applied.yaml" || fail "tenfold --seed's claim is not up's 100Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
created=$(jq -r .created_at "$run_dir/seed.meta.json")
jq -e --arg c "$commit_ok" --arg i "$envimg" '.build_commit == $c and .build_image == $i' "$run_dir/seed.meta.json" >/dev/null ||
  fail "seed.meta.json does not name the head's build as the seed's: $(cat "$run_dir/seed.meta.json")"
seed_seconds=$(jq -r '.seed_seconds | floor' "$run_dir/seed.meta.json")
seed_to=$(date -u -d "@$(($(date -u -d "$created" +%s) + seed_seconds + 1))" +%Y-%m-%dT%H:%M:%SZ)
grep -qE "/work/loadgen copy -target incluster .* -multiple 1 -private-projects none -out /work/copy -copy-id [^ ]+ -recovery-point $seed_to -write-targets-from 1970-01-01T00:00:00Z -write-targets-to $seed_to( |$)" "$fake/runner-starts" ||
  fail "tenfold --seed's multiply is not at multiple 1, with no private project, from the seed's end $seed_to, with the seed's own events before it as its write targets: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
seedfin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
mult_at=$(grep -n -m1 'copy-multiply' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'run -source mix' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$seedfin_at" ] && [ -n "$mult_at" ] && [ -n "$run_at" ] && ((seedfin_at < mult_at && mult_at < run_at)); } ||
  fail "tenfold --seed's order is not the seed, the copy, replay-mix (kubectl.log lines $seedfin_at, $mult_at, $run_at)"
grep '^replay-mix-ts ' "$fake/runner-starts" | grep -qF -- ' -attribution-stage 120 -attribution-repos cybermonklabs/legion,theorem-labs/agent-infra ' ||
  fail "tenfold --seed's replay does not stage the attribution pass as its window opens: $(grep '^replay-mix-ts ' "$fake/runner-starts")"
heads_at=$(grep -n -m1 ' sh pr-heads ' "$fake/kubectl.log" | cut -d: -f1)
given_at=$(grep -n -m1 'update issues set repo = null' "$fake/kubectl.log" | cut -d: -f1)
served_at=$(awk -v from="${given_at:-0}" 'NR > from && /rollout status deployment\/dispatch( |$)/ { print NR; exit }' "$fake/kubectl.log")
asked_at=$(grep -n -m1 'with recursive subjects as (select key from issues)' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$heads_at" ] && [ -n "$given_at" ] && [ -n "$served_at" ] && [ -n "$asked_at" ] &&
  ((heads_at < given_at && given_at < served_at && served_at < asked_at && asked_at < run_at)); } ||
  fail "tenfold --seed did not take the repository from one issue between loadgen pr-heads and Dispatch's start, and ask for it before the replay (kubectl.log: heads $heads_at, taken $given_at, Dispatch $served_at, asked $asked_at, replay $run_at)"
[ "$(jq -r .attribution_issue "$run_dir/state.json")" = LGA-1 ] || fail "state.json does not name the issue the staged pull requests credit"
visibility_before_the_run public "tenfold --seed"
grep -q 'create database dispatch template dispatch_seed' "$fake/kubectl.log" || fail "tenfold --seed did not make database dispatch again from the seed"
created_at=$(awk '/create database dispatch template dispatch_seed/ { print NR; exit }' "$fake/kubectl.log")
trigger_at=$(awk -v t='psql -X -U dispatch -d dispatch -v ON_ERROR_STOP=1 -At -c -- the commit-time trigger of loadgen trigger-sql' 'index($0, t) { n = NR } END { print n }' "$fake/kubectl.log")
{ [ -n "$trigger_at" ] && ((created_at < trigger_at)); } ||
  fail "tenfold --seed did not install loadgen trigger-sql's commit trigger on database dispatch once it made it again (create at kubectl.log line $created_at, trigger at ${trigger_at:-none})"
seed_span=$run_dir/stage-logs/postgres-seed.json copy_span=$run_dir/stage-logs/postgres-copy.json window_span=$fake/runner/work/steps/ts/postgres-window.json
seed_to=$(jq -r '.to // empty' "$seed_span" 2>/dev/null) || seed_to=""
copy_since=$(jq -r '.from // empty' "$copy_span" 2>/dev/null) || copy_since=""
mapfile -t log_at < <(grep -n -- ' pg-log-end /private-log/postgres\.log$' "$fake/kubectl.log" | cut -d: -f1)
last_rc() { grep -n -F -- "cat /work/logs/$1.rc" "$fake/kubectl.log" | tail -n1 | cut -d: -f1; }
seed_at=$(grep -n -m1 ' sh seed ' "$fake/kubectl.log" | cut -d: -f1) seedfin_rc=$(last_rc seed-finish)
rankmake_at=$(grep -n -m1 ' sh copy-rank-make ' "$fake/kubectl.log" | cut -d: -f1) rankcopy_rc=$(last_rc copy-rank-copy)
replay_rc=$(last_rc replay-mix-ts) judge_at=$(grep -n -m1 'loadgen judge-input' "$fake/kubectl.log" | cut -d: -f1)
{ jq -e --arg c "$created" '.stage == "seed" and .from == $c and .log == "postgres-seed.log"' "$seed_span" >/dev/null 2>&1 &&
  jq -e '.stage == "copy" and .log == "postgres-copy.log"' "$copy_span" >/dev/null 2>&1 && [ -n "$seed_to" ] && [ -n "$copy_since" ] && [[ ! $copy_since < $seed_to ]] &&
  jq -e '.stage == "window" and .log == "postgres.log"' "$window_span" >/dev/null 2>&1 &&
  ((${#log_at[@]} == 6)) &&
  [ -n "$seed_at" ] && [ -n "$seedfin_rc" ] && [ -n "$rankmake_at" ] && [ -n "$rankcopy_rc" ] && [ -n "$replay_rc" ] && [ -n "$judge_at" ] &&
  ((log_at[0] < seed_at && seedfin_rc < log_at[1] && log_at[1] < mult_at)) &&
  ((log_at[2] < rankmake_at && rankcopy_rc < log_at[3] && log_at[3] < run_at)) &&
  ((log_at[4] < run_at && replay_rc < log_at[5] && log_at[5] < judge_at)) &&
  [ "$(gzip -dc -- "$run_dir/stage-logs/postgres-seed.log")" = "$pg_stage_lines" ] && [ "$(gzip -dc -- "$run_dir/stage-logs/postgres-copy.log")" = "$pg_stage_lines" ] &&
  cmp -s "$run_dir/stage-logs/postgres-seed.log" "$fake/runner/work/stage-logs/postgres-seed.log" &&
  cmp -s "$run_dir/stage-logs/postgres-copy.log" "$fake/runner/work/stage-logs/postgres-copy.log" &&
  cmp -s "$run_dir/steps/ts/postgres.log" "$fake/runner/work/steps/ts/postgres.log" &&
  cmp -s "$copy_span" "$fake/runner/work/stage-logs/postgres-copy.json"; } ||
  fail "tenfold --seed did not read the end of Postgres's log at each stage's start, before its first job, and at its end, after its last, and save the stage's own lines with its span into the runner (kubectl.log lines: log ends ${log_at[*]:-none}; seed ${seed_at:-none}, seed-finish's last rc ${seedfin_rc:-none}, multiply ${mult_at:-none}; copy-rank-make ${rankmake_at:-none}, copy-rank-copy's last rc ${rankcopy_rc:-none}; replay ${run_at:-none}, its last rc ${replay_rc:-none}, judge-input ${judge_at:-none}): $(cat "$seed_span" "$copy_span" "$window_span" 2>&1)"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed did not run down (the lock is still there)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-log-short
FAKE_PG_LOG_SHORT=1 run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed whose Postgres logs came back short exited $RC: $(tail -n 5 "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
for span in "$run_dir/stage-logs/postgres-seed.json" "$run_dir/stage-logs/postgres-copy.json" "$fake/runner/work/stage-logs/postgres-seed.json" \
  "$fake/runner/work/stage-logs/postgres-copy.json" "$fake/runner/work/steps/ts/postgres-window.json"; do
  jq -e '.log == null and (.reason | test("^the stage.s [0-9]+ bytes of postgres-0.s log did not come back whole$"))' "$span" >/dev/null 2>&1 ||
    fail "${span#"$tmp"/} does not name the loss of its stage's bytes as its reason: $(cat "$span" 2>&1)"
done
for f in "$fake/runner/work/stage-logs/postgres-seed.log" "$fake/runner/work/stage-logs/postgres-copy.log" "$fake/runner/work/steps/ts/postgres.log" \
  "$run_dir/stage-logs/postgres-seed.log" "$run_dir/stage-logs/postgres-copy.log" "$run_dir/steps/ts/postgres.log"; do
  [ ! -e "$f" ] || fail "tenfold --seed kept ${f#"$tmp"/}, a log that lacks a line of its stage"
done

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034
  NS=$ns RUN=lt-20261220t100000-abcd STATE=$tmp/restart-state.json
  printf '{"database": "incluster"}\n' >"$STATE"
  write_pods
  local file=$tmp/restart/postgres-copy.log live=$fake/private-log/postgres.log pods=$fake/pods.role.postgres.json change
  pg_log_start "$file"
  pg_log_read "$file" || fail "a stage of one Postgres pod is unmeasured: $PG_LOG_WHY"
  [ "$(gzip -dc -- "$file")" = "$pg_stage_lines" ] || fail "a stage's log is not the bytes it gained: $(gzip -dc -- "$file")"
  for change in 'restarted during the stage (restartCount 0 to 1)|(.items[] | select(.metadata.name == "postgres-0") | .status.containerStatuses[] | select(.name == "postgres") | .restartCount) = 1' \
    'was replaced during the stage|(.items[] | select(.metadata.name == "postgres-0") | .metadata.uid) = "another"'; do
    write_pods
    pg_log_start "$file"
    jq "${change#*|}" "$pods" >"$pods.new" && mv -- "$pods.new" "$pods"
    ! pg_log_read "$file" || fail "a stage was measured though postgres-0 ${change%%|*}"
    { [[ $PG_LOG_WHY == "postgres-0 ${change%%|*}"* ]] && [ ! -e "$file" ]; } || fail "a stage whose postgres-0 ${change%%|*} is unmeasured for '$PG_LOG_WHY', or kept its log"
  done
  write_pods
  for change in cut replaced; do
    pg_log_start "$file"
    if [ "$change" = cut ]; then : >"$live"; else cp -- "$live" "$live.new" && mv -- "$live.new" "$live"; fi
    ! pg_log_read "$file" || fail "a stage whose log was $change was measured"
    [ "$PG_LOG_WHY" = "postgres-0's log was replaced or cut during the stage" ] || fail "a stage whose log was $change is unmeasured for '$PG_LOG_WHY'"
  done
  pg_log_start "$file"
  printf 'half a line' >>"$live"
  ! pg_log_read "$file" || fail "a stage whose log ends inside a line was measured"
  [ "$PG_LOG_WHY" = "where postgres-0's log ended at the stage's end was not read" ] || fail "a stage whose log ends inside a line is unmeasured for '$PG_LOG_WHY'"
  ! pg_log_read "$file" || fail "a stage whose start was not read was measured"
  [ "$PG_LOG_WHY" = "where postgres-0's log ended at the stage's start was not read" ] || fail "a stage whose start was not read is unmeasured for '$PG_LOG_WHY'"
)
pass "in-cluster tenfold --seed runs up, the seed (loadgen seed, seed-refs, seed-finish) and no restore, copies what Postgres's private log gained in the seed, the copy and the replay's window, each from its start, before its first job, to its end, after its last, and saves each log with its span, makes database dispatch again from it with loadgen trigger-sql's commit trigger, copies at multiple 1 with no private project from the seed's end, then replay-mix, whose run stages the attribution pass as its window opens, and down, leaving no follower running; a follower that ends early, a restart of postgres-0 or a failed last read of its log leaves its stage unmeasured with the reason in its span and no log in the runner; it refuses the dump's flags, --database cloudsql and copy's flags beside it, --seed-image without it, --seed with no --github-fake or no --merges-per-day, and a --background-multiple above --seed-multiple, before anything is created"
}

part_tenfold_seed_stops() {

local envimg oldimg mix_args incluster_args seed_fake_args attribution_case attribution_name attribution_env attribution_words held_pid
tenfold_seed_setup
export FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_COPY_SOURCE=seed
export "${pod_dsn_env[@]}"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-term
FAKE_TERM_ON=' sh seed ' run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
((RC == 143)) || fail "tenfold --seed stopped by a TERM mid-seed exited $RC, not 143: $(tail -n 5 "$tmp/out")"
[ -e "$fake/term-sent" ] || fail "the fake kubectl sent no TERM: no call held ' sh seed '"
grep -qF 'tenfold: exiting with status 143; tearing run' "$tmp/out" || fail "tenfold's exit after a TERM does not say status 143: $(grep -F 'tenfold: exiting' "$tmp/out")"
! grep -q '^seed-refs ' "$fake/runner-starts" || fail "tenfold went on to loadgen seed-refs after the TERM"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed stopped by a TERM did not run down (the lock is still there)"
pass "a TERM mid-seed ends tenfold with 143, starts nothing after the seed, and tears the run down"

for attribution_case in "given|FAKE_ATTRIBUTION_GIVEN=|holds no issue whose repository can be taken" \
  "none|FAKE_ATTRIBUTION_STAGED=|holds no issue of no repository, so the run could stage no attribution pass" \
  "other|FAKE_ATTRIBUTION_STAGED=LGA-7|would stage its pull requests for LGA-7, not for LGA-1"; do
  IFS='|' read -r attribution_name attribution_env attribution_words <<<"$attribution_case"
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-attribution-$attribution_name
  export "${attribution_env?}"
  run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
  unset "${attribution_env%%=*}"
  { ((RC != 0)) && grep -qF -- "$attribution_words" "$tmp/out" && ! grep -q '^replay-mix-ts ' "$fake/runner-starts"; } ||
    fail "a seed's copy with attribution case $attribution_name was not stopped before the load naming it (exit $RC): $(tail -n 5 "$tmp/out")"
done
pass "a seed's copy on which the run could stage no attribution pass, or would stage it for another issue than the one the copy gave, stops before the load"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-hold LOADTEST_HOLD_ON_FAILURE=$tmp/hold-on-failure
: >"$LOADTEST_HOLD_ON_FAILURE"
FAKE_ATTRIBUTION_STAGED= bash "$cluster" tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}" >"$tmp/held-out" 2>&1 &
held_pid=$!
until grep -qF "stays up while $LOADTEST_HOLD_ON_FAILURE is there" "$tmp/held-out"; do
  kill -0 "$held_pid" 2>/dev/null || fail "tenfold did not hold a copy whose step stopped before its load: $(tail -n 5 "$tmp/held-out")"
  sleep 0.2
done
[ -f "$fake/lock.json" ] || fail "tenfold holds a copy whose lock is gone"
run_cluster replay-mix --namespace "$ns" ts2 --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 2m --merges-per-day 100 "${embed_args[@]}"
{ ((RC == 0)) && grep -q '^replay-mix-ts2 ' "$fake/runner-starts" && ! grep -q '^replay-mix-ts ' "$fake/runner-starts"; } ||
  fail "a second step did not run on the held copy (exit $RC): $(tail -n 5 "$tmp/out")"
[ -f "$fake/lock.json" ] || fail "the second step took the held copy down"
rm -f -- "$LOADTEST_HOLD_ON_FAILURE"
unset LOADTEST_HOLD_ON_FAILURE
if wait "$held_pid"; then fail "a held tenfold whose step had stopped exited 0"; fi
{ [ ! -f "$fake/lock.json" ] && grep -qF 'tearing run' "$tmp/held-out"; } || fail "a held tenfold did not run down once its file was gone: $(tail -n 5 "$tmp/held-out")"
pass "with LOADTEST_HOLD_ON_FAILURE's file there, a tenfold whose step stopped keeps its copy, on which a second step runs, and runs down once the file is gone"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-runner-log
FAKE_STAND_IN_DOWN=stub-broker run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
{ ((RC != 0)) && grep -qF 'its log is /work/logs/stub-broker.log in the runner pod' "$tmp/out" &&
  grep -qF '/work/logs/stub-broker.log in the runner pod is private and is not printed: class constraint, stage tenfold, image ' "$tmp/out" &&
  ! grep -qF 'fake runner log tail' "$tmp/out"; } ||
  fail "in-cluster, the stop that names the stand-in's log in the runner pod did not name its failure's class, or printed its lines (exit $RC): $(tail -n 5 "$tmp/out")"
pass "in-cluster, a stop of tenfold --seed that names a stand-in's log in the runner pod gives its failure's class, stage and image and prints none of its lines"
}

part_tenfold_seed_image() {

local envimg oldimg mix_args incluster_args seed_fake_args run_dir seed_create seedfin_at head_create head_complete head_scale readyz
tenfold_seed_setup
export FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_COPY_SOURCE=seed
export "${pod_dsn_env[@]}"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-image
export FAKE_MIGRATE_IMAGE=${envimg#*@}
run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed --seed-image "$oldimg" --seed-multiple 2 "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed --seed-image exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
grep -qE "/work/loadgen copy -target incluster .* -multiple 2 -private-projects none " "$fake/runner-starts" ||
  fail "tenfold --seed-multiple 2 did not multiply the seed twice: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
jq -e --arg o "$oldimg" '.build_commit == null and .build_image == $o' "$run_dir/seed.meta.json" >/dev/null ||
  fail "seed.meta.json does not name the older build's image as the seed's: $(cat "$run_dir/seed.meta.json")"
jq -e --arg o "$oldimg" --arg h "$envimg" '.seed_image == $o and .images.dispatch == $h and .migrate_step == true' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the seed image and run the head's: $(jq -c '{seed_image, images: .images.dispatch, migrate_step}' "$run_dir/state.json")"
grep -qxF "          image: $envimg" <<<"$(doc_of Deployment dispatch)" || fail "the head's build $envimg was not applied after the seed"
{ [ -n "$(doc_of Deployment dispatch-listener "" "$oldimg")" ] && grep -qxF "          image: $envimg" <<<"$(doc_of Deployment dispatch-listener)"; } ||
  fail "dispatch-listener did not run the seed's older build and then the head's: $(grep 'image:' <<<"$(doc_of Deployment dispatch-listener)")"
seed_create=$(grep -n -m1 ' sh seed ' "$fake/kubectl.log" | cut -d: -f1)
seedfin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
head_create=$(job_event create migrate-dispatch)
head_complete=$(job_event poll migrate-dispatch 0 Complete)
head_scale=$(awk -v c="${head_create:-0}" 'NR > c && /scale deployment dispatch --replicas [1-9]/ { print NR; exit }' "$fake/kubectl.log")
readyz=$(awk -v s="${head_scale:-0}" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$seed_create" ] && [ -n "$seedfin_at" ] && [ -n "$head_create" ] && [ -n "$head_complete" ] && [ -n "$head_scale" ] && [ -n "$readyz" ] &&
  ((seed_create < seedfin_at && seedfin_at < head_create && head_create < head_complete && head_complete < head_scale)); } ||
  fail "the head's migrate Job did not run on the seed and complete before any pod of the head's build was scaled (seed $seed_create, seed-finish $seedfin_at, Job create $head_create, complete $head_complete, scale $head_scale, /readyz $readyz)"
grep -qxF "          image: $envimg" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" || fail "the migrate Job does not run the head's image $envimg"
awk -v c="$head_create" 'NR < c && /scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "the older build served no seed before the head's migrate Job"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed --seed-image did not run down"
pass "tenfold --seed --seed-image makes the seed with the older build, then applies the head's build in its place, whose migrate Job runs on the seed and completes before any pod of the head's build is scaled, and the head's servers are waited for on /readyz; --seed-multiple 2 multiplies the seed twice"
}

part_tenfold_seed_image_settings() {

local envimg oldimg mix_args incluster_args seed_fake_args build img want doc kind name file rendered got lists
tenfold_seed_setup
export FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_COPY_SOURCE=seed
export "${pod_dsn_env[@]}"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-image-settings
export FAKE_MIGRATE=carries FAKE_NO_FINAL_METRICS_IMAGE=${oldimg#*@}
run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed --seed-image "$oldimg" "${mix_args[@]}"
((RC == 0)) ||
  fail "tenfold --seed --seed-image $oldimg, a build with the migrate step whose probe lists no DISPATCH_FINAL_METRICS_LOG, exited $RC: $(grep -m1 -F 'the migrate step failed' "$tmp/out" || tail -n 5 "$tmp/out")"
for build in "$oldimg|" "$envimg|1"; do
  img=${build%|*} want=${build#*|} lists="lists no DISPATCH_FINAL_METRICS_LOG"
  [ -z "$want" ] || lists="lists DISPATCH_FINAL_METRICS_LOG"
  for doc in "Deployment dispatch $fake/applied.yaml" "Job migrate-dispatch $fake/jobs.yaml"; do
    read -r kind name file <<<"$doc"
    rendered=$(doc_of "$kind" "$name" "$file" "$img")
    [ -n "$rendered" ] || fail "no $kind $name of the build $img was rendered"
    got=$(sed -n 's/^ *- {name: DISPATCH_FINAL_METRICS_LOG, value: "\(.*\)"}$/\1/p' <<<"$rendered")
    [ "$got" = "$want" ] ||
      fail "the $kind $name of the build $img renders DISPATCH_FINAL_METRICS_LOG as '$got', and that build's probe $lists"
  done
done
grep -qF "the image $oldimg lists no DISPATCH_FINAL_METRICS_LOG" "$tmp/out" ||
  fail "tenfold's log does not name the older build $oldimg as one whose pods and Jobs run without DISPATCH_FINAL_METRICS_LOG: $(grep -F DISPATCH_FINAL_METRICS_LOG "$tmp/out")"
! grep -qF "the image $envimg lists no DISPATCH_FINAL_METRICS_LOG" "$tmp/out" ||
  fail "tenfold's log names the head's build $envimg, whose probe lists DISPATCH_FINAL_METRICS_LOG, as one without it"
pass "each build's Deployment and migrate Job of tenfold --seed --seed-image carry DISPATCH_FINAL_METRICS_LOG only where that build's own probe lists it, so an older build whose migrate step refuses the setting makes the seed, and the log names that build"
}

part_seed_embed() {

local envimg oldimg mix_args incluster_args seed_fake_args run_dir stub stub_at roll_at seed_at fin_at rename_at base psql_lines
local delays=$tmp/seed-query-delays.txt other_delays=$tmp/other-query-delays.txt sha other_sha
printf '%s\n' pairs 0 180000 912345 >"$delays"
printf '%s\n' 0 180000 912346 >"$other_delays"
sha=$(sha256sum "$delays" | cut -d' ' -f1) other_sha=$(sha256sum "$other_delays" | cut -d' ' -f1)
tenfold_seed_setup
export FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_COPY_SOURCE=seed
export "${pod_dsn_env[@]}"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-seed-embed
run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}" --embed-query-delays "$delays"
((RC == 0)) || fail "tenfold --seed exited $RC: $(tail -n 5 "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
stub=$(grep '^stub-embed-seed ' "$fake/runner-starts") || fail "tenfold --seed started no stub embedder for the seed: $(cut -d' ' -f1 "$fake/runner-starts" | tr '\n' ' ')"
[[ $stub == *"/work/loadgen stub-embed -listen 0.0.0.0:8443 -host stub-embed.$ns.svc -cert-out /work/stub-embed/seed/cert.pem -no-record no record of production's embedding calls holds the test's day -latency 250ms -documents-latency 100ms -query-delays /work/stub-embed/seed/query-delays.txt -key-file /work/secrets/stub-embed-seed."*"/stub-embed-key"* ]] ||
  fail "the seed's stub embedder does not answer at the run's stated times beside a draw of --embed-query-delays: $stub"
grep -qE -- "^-n $ns cp $delays [^ ]+:/work/stub-embed/seed/query-delays.txt " "$fake/kubectl.log" || fail "tenfold --seed did not put --embed-query-delays into the runner"
stub_at=$(grep -n -m1 ' sh stub-embed-seed ' "$fake/kubectl.log" | cut -d: -f1)
roll_at=$(awk -v s="${stub_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
seed_at=$(grep -n -m1 ' sh seed ' "$fake/kubectl.log" | cut -d: -f1)
fin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
rename_at=$(grep -n -m1 'alter database dispatch rename to dispatch_seed' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$stub_at" ] && [ -n "$roll_at" ] && [ -n "$seed_at" ] && [ -n "$fin_at" ] && [ -n "$rename_at" ] &&
  ((stub_at < roll_at && roll_at < seed_at && seed_at < fin_at && fin_at < rename_at)); } ||
  fail "the order is not the stub embedder, Dispatch's roll to it, the seed, seed-finish, the template (kubectl.log lines: stub ${stub_at:-none}, roll ${roll_at:-none}, seed ${seed_at:-none}, seed-finish ${fin_at:-none}, template ${rename_at:-none})"
grep '^seed-finish ' "$fake/runner-starts" | grep -qF -- ' -timeout 30m -new-database -embed-drain 7200s' ||
  fail "the seed's seed-finish does not wait up to 2 h for the embedding queue to drain: $(grep '^seed-finish ' "$fake/runner-starts")"
! grep -q '^stub-embed-ts ' "$fake/runner-starts" || fail "replay-mix started a second stub embedder beside the seed's"
grep -qF "replay-mix ts: the copy's Dispatch embeds through the run's running stub embedder (runner job stub-embed-seed)" "$tmp/out" ||
  fail "replay-mix does not say it reuses the seed's stub embedder: $(grep -F 'stub embedder' "$tmp/out")"
grep -qx 'stub-embed-seed' "$fake/runner-stops" || fail "the seed's stub embedder was not stopped at the run's end: $(cat "$fake/runner-stops" 2>/dev/null)"
jq -e --arg sha "$sha" '.stub_embed_job == null and .stub_embed.latency == "250ms" and .stub_embed_documents.latency == "100ms"
  and .stub_embed.query_delays == {sha256: $sha, lines: 4} and .stub_embed_documents.query_delays == null' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the seed's stub embedder's answer times with its job cleared once stopped: $(jq -c '{stub_embed, stub_embed_documents, stub_embed_job}' "$run_dir/state.json")"
pass "tenfold --seed starts the stub embedder at the run's stated answer times and rolls Dispatch to it before the seed writes anything, waits in seed-finish up to 2 h for the embedding queue to drain before the template is taken, and its replay-mix reuses that stub embedder, starting no second one, and stops it at the run's end"
psql_lines=$(grep -F 'exec postgres-0 -c postgres -- ' "$fake/kubectl.log" | grep -F ' psql -X -U dispatch ' | grep -vF -- '-c set statement_timeout') || true
{ [ -n "$psql_lines" ] && ! grep -qvF -- '-- env PGOPTIONS=-c statement_timeout=0 psql -X -U dispatch ' <<<"$psql_lines"; } ||
  fail "a psql of the Postgres pod as the server's role that sets no statement_timeout of its own keeps that role's 30 s: $(grep -vF -- '-- env PGOPTIONS=-c statement_timeout=0 psql ' <<<"$psql_lines" | head -n 3)"
pass "each psql of the Postgres pod as the server's role that sets no statement_timeout of its own starts with none (PGOPTIONS), as loadgen's sessions do"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-seed-embed-undrained
FAKE_RC_FAIL_JOB=seed-finish run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
{ ((RC != 0)) && grep -qF "loadgen seed-finish ended with 1: fake runner log (see " "$tmp/out"; } ||
  fail "a seed-finish whose drain stopped did not stop tenfold with its log's last line (exit $RC): $(tail -n 3 "$tmp/out")"
{ ! grep -qF 'rename to dispatch_seed' "$fake/kubectl.log" && ! grep -q '^copy-multiply ' "$fake/runner-starts"; } ||
  fail "tenfold took the template or copied it after a seed-finish whose drain stopped"
pass "a seed-finish whose wait for the drain stops ends tenfold --seed before the template, naming its last log line"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-seed-embed-plain
run_cluster up "${incluster_args[@]}"
((RC == 0)) || fail "in-cluster up exited $RC: $(tail -n 5 "$tmp/out")"
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "cluster.sh seed with no stub embedder's flags exited $RC: $(tail -n 5 "$tmp/out")"
{ ! grep -q '^stub-embed-' "$fake/runner-starts" && ! grep '^seed-finish ' "$fake/runner-starts" | grep -qF -- '-embed-drain' &&
  grep -qF 'seed: no stub embedder'"'"'s flags, so no embedder runs' "$tmp/out"; } ||
  fail "cluster.sh seed with no stub embedder's flags started one or waited for a drain, or did not say so: $(grep -E '^(stub-embed|seed-finish)' "$fake/runner-starts")"
run_cluster seed --namespace "$ns" --stub-embed-documents-latency 100ms
{ ((RC != 0)) && grep -qF 'seed: give --embed-sample FILE' "$tmp/out"; } || fail "cluster.sh seed took a partial set of the stub embedder's flags (exit $RC): $(tail -n 3 "$tmp/out")"
pass "cluster.sh seed with no stub embedder's flags, as all runs it, starts none and waits for no drain, saying so, refuses a partial set of those flags, and ends a follower of postgres-0's log that keeps on after its TERM"

run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
jq --arg k "$(printf 'e%.0s' {1..64})" '.stub_embed_job = "stub-embed-seed" | .secrets.stub_embed_key = $k
  | .stub_embed = {answer_time: "fallback", latency: "300ms", why: "the seed'"'"'s words"}
  | .stub_embed_documents = {answer_time: "fallback", latency: "100ms", why: "production logs no line of a document embedding call"}' \
  "$run_dir/state.json" >"$tmp/seed-embed-state.json" && mv "$tmp/seed-embed-state.json" "$run_dir/state.json"
base=$(wc -l <"$fake/kubectl.log")
FAKE_COPY_SOURCE=dump run_cluster replay-mix --namespace "$ns" other --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) &&
  grep -qF "replay-mix other: the run's running stub embedder (runner job stub-embed-seed) answers at a meaning search's answer time the fallback 300ms, since the seed's words" "$tmp/out" &&
  grep -qF "this replay-mix states a meaning search's answer time the fallback 250ms, since no record of production's embedding calls holds the test's day" "$tmp/out" &&
  grep -qF 'Give replay-mix the answer times that stub embedder was started with; nothing was started' "$tmp/out"; } ||
  fail "replay-mix reused a running stub embedder at answer times other than its own, or its refusal does not name both (exit $RC): $(tail -n 3 "$tmp/out")"
{ [ ! -d "$run_dir/steps/other" ] && ! grep -qE '^[a-z-]+-other ' "$fake/runner-starts" &&
  ! awk -v b="$base" 'NR > b && / (create|apply) /' "$fake/kubectl.log" | grep -q .; } ||
  fail "replay-mix made its step, started a runner job or applied something before refusing the running stub embedder's answer times: $(grep -E -- '-other ' "$fake/runner-starts")"
jq --arg sha "$sha" '.stub_embed = {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day", query_delays: {sha256: $sha, lines: 4}}' \
  "$run_dir/state.json" >"$tmp/seed-embed-state.json" && mv "$tmp/seed-embed-state.json" "$run_dir/state.json"
FAKE_COPY_SOURCE=dump run_cluster replay-mix --namespace "$ns" other --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --embed-query-delays "$other_delays"
{ ((RC != 0)) && grep -qF "4 lines of SHA-256 $sha" "$tmp/out" && grep -qF "3 lines of SHA-256 $other_sha" "$tmp/out" &&
  grep -qF 'Give replay-mix the answer times that stub embedder was started with; nothing was started' "$tmp/out" && [ ! -d "$run_dir/steps/other" ]; } ||
  fail "replay-mix reused a running stub embedder that draws its query delays from another file, or its refusal does not name both (exit $RC): $(tail -n 3 "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(tail -n 5 "$tmp/out")"
pass "replay-mix refuses to reuse a running stub embedder at answer times other than its own, naming both, and starts nothing"
}

cat >"$tmp/cluster-override.sh" <<EOF
source "$cluster"
eval "\$CLUSTER_TEST_OVERRIDE"
main "\$@"
EOF
run_cluster_override() {
  local code=$1
  shift
  set +e
  CLUSTER_TEST_OVERRIDE=$code bash "$tmp/cluster-override.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
readonly jq_fault='jq() { local a; for a in "$@"; do [[ $a != *"$CLUSTER_TEST_JQ_FAULT"* ]] || { echo "jq: the read the test fails" >&2; return 5; }; done; command jq "$@"; }'

kube_after() { awk -v b="$1" -v p="$2" 'NR > b && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }
job_creates() { awk -v n="$1" -v a="$2" '$1 == "create" && $2 == n && $3 > a { print $3 }' "$fake/job-events.log" 2>/dev/null || true; }

part_replay_prepare_migrate() {

local refusal='20261111210103 refuses: ' mark restore creates create complete scale prepare err problems log
local other='migrate: migrate database: apply migration 20261219120000: ERROR: relation "server_processes" does not exist (SQLSTATE 42P01)'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-replay-prepare-migrate
export FAKE_MIGRATE=carries
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image that carries envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"

mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare on a build that carries migrate exited $RC: $(cat "$tmp/out")"
restore=$(kube_after "$mark" '-- env PGOPTIONS=-c max_parallel_maintenance_workers=0 pg_restore --no-owner --no-privileges ')
[ -n "$restore" ] ||
  fail "replay-prepare's restore did not run pg_restore with PGOPTIONS='-c max_parallel_maintenance_workers=0', --no-owner and --no-privileges: $(grep -F pg_restore "$fake/kubectl.log" | tail -n 1)"
prepare=$(kube_after "$mark" '-- replay fixture preparation ')
creates=$(job_creates migrate-dispatch "$mark")
create=$(head -n1 <<<"$creates")
complete=$(job_event poll migrate-dispatch "$mark" Complete)
scale=$(kube_after "$mark" 'scale deployment dispatch --replicas 1')
{ [ -n "$restore" ] && [ -n "$prepare" ] && [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] &&
  ((restore < prepare && prepare < create && create < complete && complete < scale)); } ||
  fail "replay-prepare order was not restore, fixture preparation, one migrate Job, completion, scale"
[ "$(wc -l <<<"$creates")" = 1 ] || fail "replay-prepare ran the migrate Job $(wc -l <<<"$creates") times on a seed it migrates in one step"
pass "replay-prepare restores the seed with pg_restore --no-owner --no-privileges under PGOPTIONS='-c max_parallel_maintenance_workers=0', then runs the migrate Job of the run's build on the restored seed and sees it complete before it scales Dispatch on the seed"

for err in "$refusal" "$other"; do
  rm -f -- "$fake/replay-template"
  mark=$(wc -l <"$fake/kubectl.log")
  FAKE_QUIET=1 FAKE_MIGRATE_FAIL=$err run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
  ((RC != 0)) || fail "replay-prepare went on past the first migrate failure: $(cat "$tmp/out")"
  creates=$(job_creates migrate-dispatch "$mark")
  [ "$(grep -c . <<<"$creates")" = 1 ] || fail "replay-prepare retried a failed migrate Job"
  problems=$(migrate_stop_problems migrate-dispatch "$([[ $err == *SQLSTATE* ]] && echo schema-or-permission || echo unclassified)" "${err% }")
  [ -z "$problems" ] || fail "replay-prepare's stop on a failed migrate step: $problems: $(cat "$tmp/out")"
  [ -z "$(kube_after "$mark" 'scale deployment dispatch --replicas 1')" ] || fail "replay-prepare scaled Dispatch after a failed migration"
done
rm -f -- "$fake/replay-template"
FAKE_QUIET=1 FAKE_EXEC_RAW='pg_restore --no-owner' run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
log=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/logs/replay-restore.log
{ ((RC != 0)) && grep -qF 'pg_restore of the replay seed failed (class constraint, stage replay-prepare, image ' "$tmp/out" && grep -qF "its private log is $log" "$tmp/out" &&
  ! grep -qF PRIVATE-5be1 "$tmp/out" && grep -qF '(title)=(PRIVATE-5be1)' "$log"; } ||
  fail "replay-prepare prints what a failed pg_restore said, or does not name its class and log: exit $RC: $(tail -n 5 "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-prepare exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "replay-prepare prepares the restored fixture before one fail-fast migrate Job and never repairs or retries a failed migration"
}

part_copy_rank_migrate() {

local mark job create complete scale clone make dep image problems
local err='migrate: migrate database: apply migration 20261219120000: ERROR: relation "server_processes" does not exist (SQLSTATE 42P01)'
export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-rank-migrate
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql of a build that carries migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
image=$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")
mark=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy of a build that carries migrate exited $RC: $(cat "$tmp/out")"
job=$(doc_of Job migrate-dispatch-rank "$fake/jobs.yaml")
[ -n "$job" ] || fail "copy ran no migrate Job of the ranking Dispatch dispatch-rank"
{ grep -qxF "          image: $image" <<<"$job" && grep -qF 'dbname=dispatch_rank sslmode=require' <<<"$job"; } ||
  fail "the ranking Dispatch's migrate Job does not run the run's build $image on the ranking copy dispatch_rank: $job"
make=$(kube_after "$mark" 'loadgen copy -make-rank-copy')
create=$(head -n1 <<<"$(job_creates migrate-dispatch-rank "$mark")")
complete=$(job_event poll migrate-dispatch-rank "$mark" Complete)
scale=$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')
clone=$(kube_after "$mark" '-rank -rank-side clone')
{ [ -n "$make" ] && [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] && [ -n "$clone" ] &&
  ((make < create && create < complete && complete < scale && scale < clone)); } ||
  fail "copy step 2 did not make the ranking copy, run its migrate Job and see it complete before it scaled dispatch-rank and ranked through it (make ${make:-none}, Job ${create:-none}, complete ${complete:-none}, scale ${scale:-none}, rank ${clone:-none})"
dep=$(doc_of Deployment dispatch-rank)
{ grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" && grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "dispatch-rank of a build that carries migrate is not rendered with DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
pass "copy step 2 runs the migrate Job of the run's build on the ranking copy dispatch_rank and sees it complete before dispatch-rank, ready on /readyz, is scaled and ranks the source"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-rank-migrate-failed
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql of a build that carries migrate exited $RC: $(cat "$tmp/out")"
mark=$(wc -l <"$fake/kubectl.log")
rm -f -- "$fake/applied.yaml"
FAKE_MIGRATE_FAIL=$err run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC != 0)) || fail "copy went on past the ranking copy's migrate step that failed: $(cat "$tmp/out")"
problems=$(migrate_stop_problems migrate-dispatch-rank schema-or-permission "$err")
{ tail -n1 "$tmp/out" | grep -qF 'copy: the migrate step failed: the Job migrate-dispatch-rank of ' && [ -z "$problems" ]; } ||
  fail "copy's stop on the ranking copy's failed migrate step: $problems: $(tail -n1 "$tmp/out")"
[ -z "$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')" ] || fail "copy scaled dispatch-rank on a ranking copy whose migrate step failed"
! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null || fail "copy applied dispatch-rank on a ranking copy whose migrate step failed"
[ ! -s "$fake/rank-clone-runs" ] || fail "copy ranked the source through a dispatch-rank whose migrate step failed"
unset FAKE_MIGRATE
pass "a failed migrate step of the ranking copy stops copy, naming the failure's class and private log and printing none of its text, before dispatch-rank is applied, scaled or ranked through"
}

part_copy_rank_contained() {

local mark scale delete image i said filter why
local raw='loadgen copy: rank clone largest: ERROR: duplicate key value (SQLSTATE 23505) DETAIL: Key (title)=(a private title) already exists.'
# shellcheck disable=SC2016 # $n is jq's variable
local env='def env($n; f): .spec.template.spec.containers[0].env |= map(if .name == $n then f else . end); '
local -a wrong=(
  '.spec.template.spec.containers[0].image = "example.io/other@sha256:00"' "its image is example.io/other@sha256:00, not the run's "
  "$env"'env("DISPATCH_ROLES"; empty)' 'DISPATCH_ROLES is unset, not api,rooms'
  "$env"'env("DISPATCH_ROLES"; .value = "worker")' 'DISPATCH_ROLES is worker, not api,rooms'
  "$env"'env("DSN_HOST"; .value = "203.0.113.9")' "its database is not dispatch_rank on the run's server"
  '.spec.template.spec.containers[0].args[0] |= sub("dbname=dispatch_rank"; "dbname=dispatch")' "its database is not dispatch_rank on the run's server"
  "$env"'env("NATS_URLS"; .value += ",nats://hub.example.com:4222")' 'NATS_URLS names the host hub.example.com, which is outside the run'
  "$env"'env("ENVOY_URL"; .value = "http://dispatch-listener.'"$ns"'.svc:9020@listener.example.com/")' 'ENVOY_URL names the host listener.example.com, which is outside the run'
  "$env"'env("GOOGLE_CLOUD_UNIVERSE_DOMAIN"; empty)' "GOOGLE_CLOUD_UNIVERSE_DOMAIN is not $ns.svc.cluster.local, so its file store is outside the run"
  '.spec.template.spec.containers[0].env += [{name: "DISPATCH_APP_CLIENT_ID", valueFrom: {secretKeyRef: {name: "dispatch-credentials", key: "DISPATCH_APP_CLIENT_ID"}}}]' 'DISPATCH_GITHUB_API_BASE is unset beside its GitHub App'
  '.spec.template.spec.hostAliases = []' "accounts.google.com has no host alias to the run's stub-identity"
  '.spec.template.spec.hostAliases[0].ip = "203.0.113.7"' 'its host alias of accounts.google.com leads to 203.0.113.7, which is no stand-in of the run'
  "$env"'env("DISPATCH_SIGNING_KEY"; .valueFrom.secretKeyRef.name = "production-credentials")' "it reads the Secret production-credentials, which is not one of the run's"
  '.spec.template.spec.volumes += [{name: "more", secret: {secretName: "production-token"}}]' "it reads the Secret production-token, which is not one of the run's"
  '.spec.template.spec.automountServiceAccountToken = true' 'it holds a Kubernetes service account token')

# rank_output_private WHERE: the command of the dispatch-rank applied last, run with a stand-in for
# envoy-dispatch, gives its own process to it and its output to the private file alone.
rank_output_private() {
  local dir=$tmp/rank-output script pid rc=0
  mkdir -p "$dir"
  rm -f -- "$dir/dispatch-rank.log"
  # shellcheck disable=SC2016 # the stand-in's own process id
  printf '#!/bin/sh\necho "PRIVATE-7d41 out $$"\necho "PRIVATE-7d41 err" >&2\nexit 3\n' >"$dir/envoy-dispatch"
  chmod +x "$dir/envoy-dispatch"
  script=$(awk '/^        - name: / { ours = $3 == "envoy-dispatch" }
    !ours { next }
    /^          args: \["/ { sub(/^          args: \["/, ""); sub(/"\]$/, ""); print; exit }
    /^            - \|$/ { on = 1; next }
    on && !/^              / { exit }
    on { print substr($0, 15) }' <<<"$(doc_of Deployment dispatch-rank)")
  script=${script//\/usr\/local\/bin\/envoy-dispatch/$dir/envoy-dispatch}
  sh -ec "${script//\/home\/envoy/$dir}" >"$dir/out" 2>&1 &
  pid=$!
  wait "$pid" || rc=$?
  { ((rc == 3)) && [ ! -s "$dir/out" ] && [ "$(cat "$dir/dispatch-rank.log")" = "PRIVATE-7d41 out $pid"$'\n''PRIVATE-7d41 err' ]; } ||
    fail "dispatch-rank on $1 does not run envoy-dispatch as its own process with its output in the private file alone: exit $rc, output '$(cat "$dir/out")', file '$(cat "$dir/dispatch-rank.log" 2>&1)'"
}

# rank_gone WHY: the copy's end removed what it applied of dispatch-rank and made, dropped and
# multiplied nothing after it.
rank_gone() {
  [ -n "$(kube_after "$mark" 'delete deployment/dispatch-rank service/dispatch-rank service/dispatch-rank-pprof ')" ] ||
    fail "$1: copy left the Deployment and Services of dispatch-rank"
  ! grep -qE '^copy-(rank-drop|multiply) ' "$fake/runner-starts" || fail "$1: copy went on to a later step"
}

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-rank-contained
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --layout split --api-pools DISPATCH_POOL_SIZE_SHARED=48
((RC == 0)) || fail "up --layout split --database cloudsql exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
image=$(jq -r .images.dispatch "$run_dir/state.json")

mark=$(wc -l <"$fake/kubectl.log")
FAKE_RANK_CLONE_FAILS=$raw run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 1)) || fail "copy whose source's ranking failed exited $RC, not 1: $(cat "$tmp/out")"
grep -qxF '            - {name: DISPATCH_ROLES, value: "api,rooms"}' <<<"$(doc_of Deployment dispatch-rank)" ||
  fail "dispatch-rank of layout split does not run api,rooms alone: $(doc_of Deployment dispatch-rank | grep DISPATCH_ROLES || echo 'no DISPATCH_ROLES')"
scale=$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')
delete=$(kube_after "${scale:-0}" 'delete deployment/dispatch-rank service/dispatch-rank service/dispatch-rank-pprof ')
{ [ -n "$scale" ] && [ -n "$delete" ]; } || fail "copy whose source's ranking failed did not delete dispatch-rank after it had started it (scale ${scale:-none}, delete ${delete:-none})"
rank_gone "a failed ranking"
said=$(tail -n 1 "$tmp/out")
[[ $said == "cluster.sh: copy: ranking the source failed (exit 7, class constraint, stage copy, image $image, at "*"its private logs are $run_dir/logs/copy-rank-clone.log and, of dispatch-rank, $run_dir/logs/dispatch-rank.log" ]] ||
  fail "copy's last line is not the ranking's own failure: $said"
{ ! grep -qF 'a private title' "$tmp/out" && grep -qF 'a private title' "$run_dir/logs/copy-rank-clone.log" && grep -qF 'a private title of dispatch-rank' "$run_dir/logs/dispatch-rank.log"; } ||
  fail "copy printed what the ranking wrote, or did not keep it and dispatch-rank's log in the run's files"
pass "under layout split dispatch-rank runs api,rooms, and a failed ranking ends copy with its own exit status, class and private logs as the last line, prints none of its text, and deletes dispatch-rank and its Services"

mark=$(wc -l <"$fake/kubectl.log")
FAKE_RANK_DEPLOYMENT=${wrong[0]} run_cluster copy --namespace "$ns" "${copy_args[@]}"
{ ((RC == 1)) && tail -n 1 "$tmp/out" | grep -qF "copy: dispatch-rank was not started on the source's data before the scrub: ${wrong[1]}$image"; } ||
  fail "copy took a dispatch-rank of another image (exit $RC): $(tail -n 2 "$tmp/out")"
[ -z "$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')" ] || fail "copy started a dispatch-rank of another image"
rank_gone "a refused dispatch-rank"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=copy NS=$ns
  set_run "$run"
  apply_dispatch_rank
  (dispatch_rank_check) >"$tmp/out" 2>&1 || fail "dispatch-rank as copy renders it was refused: $(cat "$tmp/out")"
  rank_output_private "a database outside the pod"
  for ((i = 0; i < ${#wrong[@]}; i += 2)); do
    filter=${wrong[i]} why=${wrong[i + 1]}
    if (FAKE_RANK_DEPLOYMENT=$filter dispatch_rank_check) >"$tmp/out" 2>&1; then fail "dispatch-rank was taken with $filter"; fi
    grep -qF -- "$why" "$tmp/out" || fail "the refusal of $filter does not say '$why': $(cat "$tmp/out")"
  done
  jq '.database = "incluster"' "$STATE" >"$tmp/rank-incluster.json"
  STATE=$tmp/rank-incluster.json
  apply_dispatch_rank
  (dispatch_rank_check) >"$tmp/out" 2>&1 || fail "dispatch-rank on the Postgres pod, as copy renders it, was refused: $(cat "$tmp/out")"
  rank_output_private "the Postgres pod"
  if (FAKE_RANK_DEPLOYMENT="$env"'env("DATABASE_URL"; .valueFrom.secretKeyRef.key = "DATABASE_URL")' dispatch_rank_check) >"$tmp/out" 2>&1; then
    fail "dispatch-rank was taken on the restored database itself"
  fi
  grep -qF 'DATABASE_URL is dispatch-credentials/DATABASE_URL, not dispatch-credentials/RANK_DATABASE_URL' "$tmp/out" ||
    fail "the refusal of the restored database does not name it: $(cat "$tmp/out")"
)
pass "copy starts dispatch-rank only where the applied Deployment has the run's image, api,rooms, dispatch_rank, the run's stand-ins, the sign-in host alias and the run's Secrets, on either database; each other Deployment is refused by name, and copy deletes one it refused"

mark=$(wc -l <"$fake/kubectl.log")
cp -- "$fake/lock.json" "$tmp/rank-lock.json"
FAKE_RANK_CLONE_FAILS=$raw FAKE_RANK_LOG_LOST=1 FAKE_RANK_LOCK_LOST=1 run_cluster copy --namespace "$ns" "${copy_args[@]}"
mv -- "$tmp/rank-lock.json" "$fake/lock.json"
{ ((RC == 1)) && grep -qF 'copy: ranking the source failed (exit 7, ' "$tmp/out" && grep -qF 'copy: whether dispatch-rank is gone is not known (above)' "$tmp/out" &&
  grep -qF "copy: dispatch-rank's private log could not be read (above), and it ends with its pod" "$tmp/out"; } ||
  fail "copy that lost the lock in a failed ranking exited $RC without the ranking's failure and the kept dispatch-rank: $(cat "$tmp/out")"
scale=$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')
[ -z "$(kube_after "${scale:-0}" 'delete deployment/dispatch-rank ')" ] || fail "copy deleted a dispatch-rank the lock no longer gives it"
pass "a copy that has lost the lock when its ranking fails deletes no dispatch-rank and still ends with the ranking's failure"

rm -f -- "$fake/applied.yaml"
: >"$fake/runner-starts"
jq '.settings_table -= ["DISPATCH_ROLES"]' "$run_dir/state.json" >"$tmp/rank-state.json"
cat "$tmp/rank-state.json" >"$run_dir/state.json"
run_cluster copy --namespace "$ns" "${copy_args[@]}"
{ ((RC == 1)) && tail -n 1 "$tmp/out" | grep -qF "copy: the image $image lists no DISPATCH_ROLES in its settings table"; } ||
  fail "copy took an image that reads no roles (exit $RC): $(tail -n 2 "$tmp/out")"
{ ! grep -q '^copy-rank-make ' "$fake/runner-starts" && ! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null; } ||
  fail "copy made the ranking copy or applied dispatch-rank for an image that reads no roles"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused copies exited $RC: $(cat "$tmp/out")"
pass "copy refuses an image whose settings table lists no DISPATCH_ROLES before it makes the ranking copy"
}

part_private_log() {

local raw log args why
local mark=PRIVATE-5be1
pod_up "$tmp/root-private-log" --source-size-gib 10 --claim-multiple 7
log=$run_dir/logs/private.log
FAKE_EXEC_RAW='copy -probe-visibility' run_cluster probe-visibility --namespace "$ns" private
{ ((RC != 0)) && grep -qF "$mark row" "$tmp/out" && grep -qF "(title)=($mark)" "$tmp/out" && grep -qF '; its message is above' "$tmp/out" && [ ! -e "$log" ]; } ||
  fail "a command on a database that no dump was loaded into does not print what loadgen said: exit $RC: $(tail -n 4 "$tmp/out")"
# kept_private WHAT WHY COMMAND...: COMMAND fails where its exec that holds WHAT does, says WHY and the
# failure's facts, and leaves what the exec said in the run's private log alone.
kept_private() {
  local what=$1 why=$2
  shift 2
  rm -f -- "$log"
  FAKE_EXEC_RAW=$what run_cluster "$@"
  ((RC != 0)) || fail "$1 passed though '$what' failed: $(tail -n 3 "$tmp/out")"
  { grep -qF -- "$why" "$tmp/out" && grep -qE "failed, and what it said is private: class constraint, exit 3, stage $1, at [-0-9T:]+Z; its private log is $log\$" "$tmp/out"; } ||
    fail "$1 does not name the failure '$why' with its class, exit status, stage, time and private log: $(tail -n 5 "$tmp/out")"
  ! grep -qF -- "$mark" "$tmp/out" || fail "$1 prints what '$what' said: $(grep -F -- "$mark" "$tmp/out")"
  { grep -qF "$mark row" "$log" && grep -qF "(title)=($mark)" "$log"; } || fail "the private log does not hold both streams of '$what': $(cat "$log" 2>&1)"
  [ "$(stat -c %a "$log")" = 600 ] || fail "others than its owner may read the private log of '$what': $(stat -c %a "$log")"
}
args=(restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20)
kept_private 'create database dispatch owner dispatch' 'restore: creating the empty database dispatch failed' "${args[@]}"
kept_private 'select record::text from loadtest_restore.source' 'restore: reading the source the restore recorded (loadtest_restore.source) failed' "${args[@]}"
run_cluster "${args[@]}"
((RC == 0)) || fail "restore exited $RC: $(tail -n 5 "$tmp/out")"
[ "$(jq -r .restore.size_bytes "$run_dir/state.json")" = 10737418240 ] || fail "restore did not get the values its own statements gave: $(jq -c .restore "$run_dir/state.json")"
args=(copy --namespace "$ns" --private-projects none --baseline-documents 130089 --baseline-comments 268870 --baseline-asks 13293)
kept_private 'alter role dispatch set log_parameter_max_length' "copy: keeping statement parameters out of Postgres's log for role dispatch failed" "${args[@]}"
kept_private 'copy -check-target' 'copy: the copy target guard refused the database dispatch' "${args[@]}"
kept_private '-c checkpoint' "copy: the checkpoint of the copy's Postgres failed" "${args[@]}"
kept_private 'copy -check-complete' 'copy --resume: copy' "${args[@]}" --resume
kept_private 'copy -probe-visibility' 'probe-visibility: loadgen copy -probe-visibility private did not make PROBEA and PROBEB private (exit 3); its message is in the private log named above' \
  probe-visibility --namespace "$ns" private

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=copy NS=$ns EXEC_REFUSALS=1
  set_run "$run"
  copy_is_ours() { :; }
  # says STATUS OUT COMMAND...: COMMAND ends with STATUS and gives OUT, and only a failure is named.
  says() {
    local want=$1 out=$2 rc=0
    shift 2
    rm -f -- "$log"
    "$@" >"$tmp/said" 2>"$tmp/out" || rc=$?
    { ((rc == want)) && [ "$(cat "$tmp/said")" = "$out" ]; } || fail "'$*' ended with $rc, not $want, and gave '$(cat "$tmp/said")', not '$out'"
    ! grep -qF -- "$mark" "$tmp/out" || fail "'$*' prints what it said: $(cat "$tmp/out")"
    grep -qF -- "$mark" "$log" || fail "the private log does not hold what '$*' said"
    if ((want == 0)); then [ ! -s "$tmp/out" ]; else grep -qF ", exit $want, stage copy, at " "$tmp/out"; fi || fail "'$*' ended with $want and said: $(cat "$tmp/out")"
  }
  [ "$SOURCE_DATA" = 1 ] || fail "a later command of a run whose database came from a dump prints what its statements say"
  says 0 42 source_private "a notice" sh -c 'echo 42; echo "NOTICE: $0" >&2' "$mark"
  for raw in psql_at psql_write psql_maintenance; do
    FAKE_EXEC_RAW='select 1' says 3 "" "$raw" dispatch 'select 1'
  done
  kube_for() {
    echo "error: $mark" >&2
    return 1
  }
  says 1 "" postgres_exec -t 5 true
  kube_for() {
    local id=$*
    id=${id#*loadtest-exec-start }
    printf '/work/loadtest-exec-%s\n' "${id%% *}"
  }
  exec_look() {
    case $1 in
    look) echo "$look_says" ;;
    read) echo "$mark" ;;
    esac
  }
  for why in "gone 1" "runs 124"; do
    look_says=${why% *}
    says "${why#* }" "" postgres_exec -t 1 true
  done
  look_says=gone
  SOURCE_DATA=""
  ! postgres_exec -t 1 true >"$tmp/said" 2>"$tmp/out" || fail "a step with no exit status passed"
  { grep -qxF -- "$mark" "$tmp/said" && grep -qxF -- "$mark" "$tmp/out"; } || fail "what a step said is withheld from its caller where the database came from no dump: $(cat "$tmp/said" "$tmp/out")"
)
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=replay-mix NS=$ns
  mkdir -p "$CLUSTER_ROOT/lt-source"
  for why in '1|{"restore": {"started_at": "2026-12-19T10:00:00Z"}}' '1|{"from_snapshot": "copy-1"}' '|{"copy": {"multiple": 1}, "copy_stages": {"copy-multiply": "t"}}'; do
    printf '%s\n' "${why#*|}" >"$CLUSTER_ROOT/lt-source/state.json"
    set_run lt-source
    [ "$SOURCE_DATA" = "${why%%|*}" ] || fail "a command on the state ${why#*|} runs with SOURCE_DATA '$SOURCE_DATA', not '${why%%|*}'"
  done
  rm -rf -- "$CLUSTER_ROOT/lt-source"
  set_run "$run"
  # shellcheck disable=SC2034 # delivery_settings_give reads them
  OPT[merges-per-day]=100 REPLAY_CREDENTIAL_DIR=/work/secrets/replay
  rm -f -- "$log"
  delivery_settings_give given 2>"$tmp/out" || fail "loadgen delivery-settings failed: $(cat "$tmp/out")"
  { grep -qF 'gave those of' "$log" && grep -qF "replay-mix given: loadgen delivery-settings ended with 0, and what it said is in the private log $log" "$tmp/out"; } ||
    fail "what loadgen delivery-settings said on a dump's database is lost: $(cat "$log" "$tmp/out" 2>&1)"
  for SOURCE_DATA in "" 1; do
    said=$(FAKE_EXEC_RAW=pg_stat_get_tuples_updated outbox_age_row 1)
    if [ -z "$SOURCE_DATA" ]; then [[ $said == *"$mark"* ]]; else [ "$(jq -r .error <<<"$said")" = "class constraint" ]; fi ||
      fail "with SOURCE_DATA '$SOURCE_DATA' outbox-watch.jsonl, which job-files ships, records a failed read of the outbox's age as $said"
  done
)
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  mkdir -p "$tmp/step-bin"
  cat >"$tmp/step-bin/rm" <<'EOF'
#!/bin/sh
for path in "$@"; do
  case $path in */in) ls -l "/proc/$PPID/fd" | grep -qF -- "$path" || : >"$STEP_INPUT_LOST" ;; esac
done
exec "$REAL_RM" "$@"
EOF
  chmod +x "$tmp/step-bin/rm"
  REAL_RM=$(command -v rm)
  export REAL_RM STEP_INPUT_LOST=$tmp/step-input-lost
  step=$(printf 'the input' | PATH="$tmp/step-bin:$PATH" sh -c "$EXEC_START_SCRIPT" loadtest-exec-start "$BASHPID-input" 9 sh -c 'cat; exit 3') || fail "a step did not start"
  said=""
  for ((i = 0; i < 100; i++)); do
    said=$(sh -c "$EXEC_LOOK_SCRIPT" loadtest-exec-look look "$step")
    [ "$said" = runs ] || break
    sleep 0.1
  done
  [ "$said $(cat "$step/out")" = "ended 3 9 0 the input" ] || fail "a step that prints its input and exits 3 said '$said' and '$(cat "$step/out")'"
  rm -rf -- "$step"
  step=$(sh -c "$EXEC_START_SCRIPT" loadtest-exec-start "$BASHPID-killed" 0 sleep 60 </dev/null) || fail "a step with no input did not start"
  read -r pid _ <"$step/pid"
  kill -s KILL -- "-$pid"
  for ((i = 0; i < 100; i++)); do
    said=$(sh -c "$EXEC_LOOK_SCRIPT" loadtest-exec-look look "$step")
    [ "$said" = runs ] || break
    sleep 0.1
  done
  left=$(sh -c "$EXEC_LOOK_SCRIPT" loadtest-exec-look left "$step")
  [ "$said" = gone ] && [[ $left == "pid and start: $pid "*" err"*" out"*Available* ]] || fail "a step that was killed said '$said', and it left '$left'"
  rm -rf -- "$step"
  [ ! -e "$STEP_INPUT_LOST" ] || fail "a step's input is deleted while nothing that gives it to the step holds it open, so a step that starts late never runs and leaves no exit status"
)
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "what psql, loadgen and a pod's commands say on a database that came from a dump goes to the run's private log alone, from the restore's start, through the copy, its resume and each later command, on a failure, a refused start, a lost step and a deadline alike, with the class, exit status, stage and time in the output and the values of a command that passed given to its caller; on a database from no dump a failure prints what it said"
}

# container_script: the script that the first container with one holds, of the document on stdin.
container_script() { awk '/^            - \|$/ { on = 1; next } on && !/^              / { exit } on { print substr($0, 15) }'; }

part_native_logs() {

local dir=$tmp/native-logs mark=PRIVATE-93c2 migrate postgres pg_doc want signal pid migrate_image
local filled='time=2026-12-20T09:20:00.250Z level=INFO msg="dispatch: filled document_search for the documents stored before this release" rows=7'
local at_limit='migrate: decisions-phase-1: PRIVATE-93c2 rows their marker does not mark: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)'
migrate_image=ghcr.io/example/envoy@sha256:$(printf 'e%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-native-logs FAKE_MIGRATE=carries
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
mkdir -p "$dir/home" "$dir/private-log" "$dir/bin"
# shellcheck disable=SC2016 # the stand-ins' own variables
{
  printf '#!/bin/bash\necho $$ >"$NATIVE_DIR/pid"\necho "%s out"\necho "%s err" >&2\n[ "$1" = migrate ] || exit 9\neval "$NATIVE_COMMAND"\n' "$mark" "$mark" >"$dir/bin/envoy-dispatch"
  printf '#!/bin/bash\necho "%s out $*"\necho "%s err" >&2\ntrap "echo INT >\\"$NATIVE_DIR/signal\\"; exit 0" INT\ntrap "echo TERM >\\"$NATIVE_DIR/signal\\"; exit 0" TERM\n: >"$NATIVE_DIR/ready"\neval "$NATIVE_COMMAND"\n' "$mark" "$mark" >"$dir/bin/docker-entrypoint.sh"
  printf '#!/bin/bash\necho "Database cluster state:               $NATIVE_STATE"\n' >"$dir/bin/pg_controldata"
}
chmod +x "$dir"/bin/*
export NATIVE_DIR=$dir NATIVE_COMMAND NATIVE_STATE PGDATA=$dir/data

migrate=$(container_script <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")")
# shellcheck disable=SC2016 # the Job's script line, matched as the manifest writes it
[[ $migrate == *'/usr/local/bin/envoy-dispatch migrate >"$HOME/'* ]] || fail "the migrate Job's container does not run production's command into its volume: $migrate"
migrate=${migrate//\/usr\/local\/bin\/envoy-dispatch/$dir/bin/envoy-dispatch}
migrate=${migrate//\/dev\/termination-log/$dir/message}
# attempt COMMAND STATUS RESULT: one start of the Job's container, whose command does COMMAND.
attempt() {
  local rc=0
  : >"$dir/message"
  NATIVE_COMMAND=$1
  HOME=$dir/home sh -c "$migrate" >"$dir/said" 2>&1 || rc=$?
  ((rc == $2)) || fail "the migrate Job's container ended with $rc where its command ended with $2: $(cat "$dir/said")"
  attempt_said "$3"
}
attempt_said() {
  [[ $(cat "$dir/message") =~ ^migrate\ attempt\ [1-9][0-9]*:\ ended\ [-0-9T:.]+Z,\ exit\ $1$ ]] || fail "the termination message is not the result 'exit $1': $(cat "$dir/message")"
  [ "$(tail -n 1 "$dir/said")" = "$(cat "$dir/message")" ] || fail "the container's last line is not its result: $(cat "$dir/said")"
  ! grep -qF -- "$mark" "$dir/said" "$dir/message" || fail "the migrate Job's log or termination message holds its command's own text: $(cat "$dir/said" "$dir/message")"
}
attempt "echo '$filled'; echo 'time=$mark level=INFO msg=\"dispatch: filled task run starts for stored document versions\" rows=12 title=$mark' >&2" 0 0
want="$filled"$'\n''time=invalid level=INFO msg="dispatch: filled task run starts for stored document versions" rows=12'
[ "$(sed '1d;$d' "$dir/said")" = "$want" ] || fail "the container's log is not the two release passes, the bad time replaced: $(cat "$dir/said")"
[ "$(grep -cF -- "$mark" "$dir/home/migrate-1.log")" = 3 ] || fail "the command's two streams are not in the pod's volume: $(cat "$dir/home/migrate-1.log")"
attempt "echo '$at_limit'; exit 1" 1 '1, step decisions-phase-1 \(SQLSTATE 57014\), object-read-limit'
grep -qxF -- "$filled" "$dir/said" || fail "a later attempt's log lost the first attempt's release pass: $(cat "$dir/said")"
attempt "echo '${at_limit/rows their marker does not mark/rows}'; exit 1" 1 '1, step decisions-phase-1 \(SQLSTATE 57014\)'
attempt "echo 'migrate: migrate database: apply migration 20261219120000: ERROR: $mark (SQLSTATE 42P01)'; exit 2" 2 '2, step migration-20261219120000 \(SQLSTATE 42P01\)'
for want in "$mark" private-word-93c2 "migrate database: apply migration 9399999999999993" "migrate database: apply migration 12-private-word-93c2"; do
  attempt "echo 'migrate: $want: ERROR: $mark'; exit 1" 1 '1, step (unnamed|migrate-database)'
  ! grep -qE 'private-word|93999' "$dir/said" "$dir/message" || fail "the migrate Job's result takes its step from the command's own words: $(cat "$dir/message")"
done
attempt "echo 'migrate: task-run-starts-fill: ERROR: $mark (SQLSTATE 23505)'; exit 1" 1 '1, step task-run-starts-fill \(SQLSTATE 23505\)'

NATIVE_COMMAND="trap 'echo \"migrate: open database: $mark\"; exit 1' TERM; : >'$dir/ready'; while :; do sleep 0.1; done"
rm -f -- "$dir/ready"
: >"$dir/message"
HOME=$dir/home sh -c "$migrate" >"$dir/said" 2>&1 &
pid=$!
wait_for "the migrate command to start" test -e "$dir/ready"
kill -TERM "$pid"
RC=0
wait "$pid" || RC=$?
((RC == 1)) || fail "the migrate Job's container ended with $RC on a TERM that its command ended with 1: $(cat "$dir/said")"
attempt_said '1, step open-database'

NATIVE_COMMAND=": >'$dir/ready'; exec sleep 300"
rm -f -- "$dir/ready"
HOME=$dir/home sh -c "$migrate" >"$dir/said" 2>&1 &
pid=$!
wait_for "the migrate command to start again" test -e "$dir/ready"
kill -KILL "$pid" "$(cat "$dir/pid")"
wait "$pid" 2>/dev/null || true
[[ $(tail -n 1 "$dir/said") == 'migrate attempt 11: started '* ]] || fail "an attempt that was killed gave a result: $(cat "$dir/said")"
attempt 'exit 0' 0 0
grep -qxF 'migrate attempt 11: ended with no result' "$dir/said" || fail "the attempt after a killed one does not say that its result was lost: $(cat "$dir/said")"
pass "the migrate Job's container runs production's command with its output in the pod's volume alone, forwards TERM, keeps its exit status, and prints only each attempt's times, step, SQLSTATE and release passes; the object read's limit is told from an error like it, and a killed attempt has no result"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=copy NS=$ns
  set_run "$run"
  # shellcheck disable=SC2016 # $i is jq's variable
  state_set '.migrate_image = $i' --arg i "$migrate_image"
  export FAKE_MIGRATE_FAIL=$at_limit FAKE_MIGRATE_FAIL_JOBS=migrate-dispatch
  if (FAKE_MIGRATE_KILLED=1 migrate_job_run dispatch || { printf '%s\n' "$MIGRATE_ERROR"; exit 1; }) >"$tmp/out" 2>&1; then fail "a migrate step whose result was lost passed: $(cat "$tmp/out")"; fi
  { grep -qF 'class result-lost, exit 137, ' "$tmp/out" && [ -z "$(job_event create migrate-image-dispatch)" ]; } ||
    fail "a lost result is not its own class, or ran the step in --migrate-image: $(cat "$tmp/out")"
  (migrate_job_run dispatch || { printf '%s\n' "$MIGRATE_ERROR"; exit 1; }) >"$tmp/out" 2>&1 || fail "the object read's limit did not end in the step's fallback: $(cat "$tmp/out")"
  [ -n "$(job_event create migrate-image-dispatch)" ] || fail "the object read's limit did not run the step in --migrate-image: $(cat "$tmp/out")"
  ! grep -rqF -- "$mark" "$run_dir" "$tmp/out" || fail "the run's files or the output hold the failed Job's own text: $(grep -rlF -- "$mark" "$run_dir" "$tmp/out")"
)
pass "a migrate Job whose result was lost stops as result-lost, and never runs the step in --migrate-image, which the same failure with its result does"

postgres=$(container_script <<<"$(doc_of StatefulSet postgres)")
# shellcheck disable=SC2016 # the container's script line, matched as the manifest writes it
[[ $postgres == *' docker-entrypoint.sh "$@" >>/private-log/startup.log 2>&1 &'* ]] || fail "the Postgres container does not run its image's entrypoint into its private volume: $postgres"
postgres=${postgres//\/private-log/$dir/private-log}
pg_doc=$(doc_of StatefulSet postgres)
for want in logging_collector=on log_destination=stderr log_directory=/private-log log_filename=postgres.log log_rotation_age=0 log_rotation_size=0; do
  grep -qxF "            - $want" <<<"$pg_doc" || fail "the Postgres container does not set $want"
done
[ "$(grep -A2 -x '        - name: private-log' <<<"$pg_doc")" = $'        - name: private-log\n          emptyDir:\n            sizeLimit: 1Gi' ] ||
  fail "Postgres's private log is not on a pod volume of its own"
for signal in INT TERM; do
  NATIVE_COMMAND='while :; do sleep 0.1; done' NATIVE_STATE='shut down'
  rm -f -- "$dir/ready" "$dir/signal"
  PATH=$dir/bin:$PATH env --default-signal=INT,QUIT sh -c "$postgres" postgres -c a=b >"$dir/said" 2>&1 &
  pid=$!
  wait_for "the Postgres entrypoint to start" test -e "$dir/ready"
  kill -s "$signal" "$pid"
  RC=0
  wait "$pid" || RC=$?
  { ((RC == 0)) && [ "$(cat "$dir/signal" 2>/dev/null)" = "$signal" ] && [ "$(tail -n 1 "$dir/said")" = 'postgres: ended with exit 0; database system is shut down' ]; } ||
    fail "the Postgres container on $signal ended with $RC, gave its server '$(cat "$dir/signal" 2>/dev/null)' and said: $(cat "$dir/said")"
  ! grep -qF -- "$mark" "$dir/said" || fail "the Postgres container's log holds its entrypoint's text: $(cat "$dir/said")"
done
: >"$dir/private-log/startup.log"
NATIVE_COMMAND='exit 3' NATIVE_STATE='in production' RC=0
PATH=$dir/bin:$PATH sh -c "$postgres" postgres -c a=b >"$dir/said" 2>&1 || RC=$?
{ ((RC == 3)) && grep -qF 'postgres: ended with exit 3, and its data directory does not say' "$dir/said" && ! grep -qF 'database system is shut down' "$dir/said" &&
  ! grep -qF -- "$mark" "$dir/said" && [ "$(cat "$dir/private-log/startup.log")" = "$mark out -c a=b"$'\n'"$mark err" ]; } ||
  fail "a Postgres that failed before its log collector started ended with $RC, said '$(cat "$dir/said")' and kept '$(cat "$dir/private-log/startup.log")'"
unset NATIVE_DIR NATIVE_COMMAND NATIVE_STATE PGDATA
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "the Postgres container keeps its server's log and its entrypoint's output, an early failure's included, on a volume that is not the data claim, forwards INT and TERM, keeps the exit status and says whether the data directory shut down"
}

part_copy_private_logs() {

local files step migrate_image
local at_limit='migrate: decisions-phase-1: read the ask rows their marker does not mark: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)'
export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-private-logs
migrate_image=ghcr.io/example/envoy@sha256:$(printf 'e%.0s' {1..64})
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
FAKE_MIGRATE_FAIL=$at_limit FAKE_MIGRATE_FAIL_JOBS=migrate-dispatch-rank run_cluster copy --namespace "$ns" "${copy_args[@]}" --migrate-image "$migrate_image"
((RC == 0)) || fail "copy whose ranking's first migrate Job met the object read's limit exited $RC: $(tail -n 3 "$tmp/out")"
jq -e --arg e "$at_limit_result" '.copy.migrate_jobs["migrate-dispatch-rank"].error | endswith($e)' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the failed Job's result: $(jq -c .copy.migrate_jobs "$run_dir/state.json")"
! grep -rqF 'read the ask rows' "$run_dir" "$fake/runner/work" "$tmp/out" || fail "the run's files, the runner or the output hold what the failed Job's command wrote: $(grep -rlF 'read the ask rows' "$run_dir" "$fake/runner/work" "$tmp/out")"
step=$run_dir/steps/private
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=replay-mix NS=$ns
  set_run "$run"
  replay_layout_json() { echo '{}' >"$2/layout.json"; }
  replay_stand_ins() { echo '{}'; }
  hub_store_json() { echo '{}'; }
  mkdir -p "$step"
  replay_collect private "$step" 2026-12-20T10:00:00Z
  replay_judge private /work/mix.json
) >"$tmp/out" 2>&1 || fail "collecting a step's files failed: $(cat "$tmp/out")"
jq -e '.jobs | length == 4 and all(has("error") | not) and all(.end != null and .seconds == 3600 and .task_run_starts_fill != null and .log != null)' "$step/migrate-jobs.json" >/dev/null ||
  fail "the step's migrate-jobs.json holds an error or lacks a Job's times or pass: $(jq -c . "$step/migrate-jobs.json")"
[ -z "$(find "$step" "$fake/runner/work/steps/private" -name 'copy-migrate-*')" ] || fail "the step holds a migrate Job's log: $(ls "$step")"
[ "$(find "$run_dir/stage-logs" "$fake/runner/work/stage-logs" -name 'copy-migrate-*.log' | wc -l)" = 8 ] ||
  fail "the run's files and the runner do not each keep the four migrate Jobs' logs: $(ls "$run_dir/stage-logs" "$fake/runner/work/stage-logs")"
files=$(grep -F 'loadgen job-files -step' "$fake/kubectl.log" | tail -n 1)
{ [[ $files == *' migrate-jobs.json '* && $files == *' judge-input.json '* ]] && [[ $files != *copy-migrate* && $files != *postgres* ]]; } ||
  fail "job-files does not ship the judge's input and the Jobs' record, or ships a raw log: $files"
grep -F 'tar -C /work/steps/private ' "$fake/kubectl.log" | grep -qF -- ' --exclude=./postgres-copy.log ' || fail "the copy's Postgres log leaves the runner with the step's files"
grep -F '/work/stage-logs/postgres-*' "$fake/kubectl.log" | grep -qF 'ln -f' || fail "judge-input has no Postgres log of the copy's stage in the runner's step"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the copy exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "what a migrate Job's command writes reaches neither the run's files, its state nor the runner; a step's files carry each Job's times and pass without its error or log, and leave the copy's Postgres log in the runner, where judge-input reads it"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=copy NS=$ns RUN=lt-20261220t100000-abcd STATE=$tmp/log-parameters-state.json
  kube_lock_get() { printf '{"data": {"run": "%s"}}\n' "$RUN"; }
  printf '{"database": "incluster"}\n' >"$STATE"
  rm -f -- "$fake/log-parameters-off"
  if (pg_parameters_unlogged dispatch) >"$tmp/out" 2>&1; then fail "the server's own 1kB was taken for 0"; fi
  grep -qF "database dispatch has log_parameter_max_length and log_parameter_max_length_on_error at '1kB 1kB', not '0 0'" "$tmp/out" || fail "the refusal does not name the settings: $(cat "$tmp/out")"
  : >"$fake/pg-old-log"
  if (pg_parameters_unlog) >"$tmp/out" 2>&1; then fail "a Postgres that writes its log to its container's output was taken"; fi
  { grep -qF "copy: the copy's Postgres does not write its log to /private-log/postgres.log on its pod's private volume" "$tmp/out" && [ ! -e "$fake/log-parameters-off" ]; } ||
    fail "the refusal of a Postgres with no private log does not say so, or came after a change: $(cat "$tmp/out")"
  rm -f -- "$fake/pg-old-log"
  pg_parameters_unlog
  pg_parameters_unlogged dispatch_rank
  if (FAKE_LOG_PARAMETERS_KEPT=dispatch_rank pg_parameters_unlogged dispatch_rank) >"$tmp/out" 2>&1; then fail "a connection to dispatch_rank that still logs parameters was taken"; fi
  grep -qF 'database dispatch_rank has log_parameter_max_length' "$tmp/out" || fail "the refusal does not name dispatch_rank: $(cat "$tmp/out")"
)
pass "restore and copy refuse a Postgres that logs to its container's output; role dispatch's log settings are read on a new connection after they are set, and a database whose connections still log parameters is refused by name"
}

part_migrate_deadline() {

local bad job run_dir log=$tmp/migrate-job.log i pass_ran
export FAKE_MIGRATE=carries
export "${dsn_sentinel_env[@]}"
for bad in 59 86401 1800s 0x700; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-deadline-refused
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --migrate-deadline "$bad"
  { ((RC != 0)) && grep -qF -- "up: --migrate-deadline '$bad' is not a whole number of seconds from 60 to 86400" "$tmp/out"; } ||
    fail "up took --migrate-deadline $bad, or did not name the flag: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing --migrate-deadline $bad"
done
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  CMD=copy
  parse "namespace migrate-deadline" "" --namespace "$ns" --migrate-deadline 86400
) >"$tmp/out" 2>&1 || fail "--migrate-deadline 86400, the longest it takes, was refused: $(cat "$tmp/out")"
pass "--migrate-deadline refuses 59, 86401, 1800s and 0x700 by name before anything is created, and takes 86400"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-deadline-wait
FAKE_MIGRATE_POLLS=100000 run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok" --migrate-deadline 60
((RC != 0)) || fail "up went on past a migrate Job that never ended: $(cat "$tmp/out")"
grep -qF 'the migrate step failed: the Job migrate-dispatch of ' "$tmp/out" && grep -qF ' did not end within 360 s: ' "$tmp/out" ||
  fail "up's stop on a migrate Job that never ended does not name its own wait, --migrate-deadline 60 and the 300 s slack: $(tail -n 3 "$tmp/out")"
grep -qxF '  activeDeadlineSeconds: 60' <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" ||
  fail "the Job migrate-dispatch does not carry --migrate-deadline 60: $(doc_of Job migrate-dispatch "$fake/jobs.yaml" | grep activeDeadlineSeconds)"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
jq -e '.migrate_jobs["migrate-dispatch"] | .end == "unended" and .started_at == "2026-12-20T09:00:00Z" and .ended_at == null and .seconds == null and .deadline_seconds == 60' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the unended Job's start and no end: $(jq -c .migrate_jobs "$run_dir/state.json")"
pass "up's own wait for a migrate Job is --migrate-deadline and the slack, and the Job that did not end is recorded with its start and no end"

{
  for ((i = 0; i < 240; i++)); do
    printf 'time=2026-12-20T09:0%d:%02d.000Z level=INFO msg="dispatch: migrate database" step=%d\n' $((i / 60)) $((i % 60)) "$i"
  done
  printf '%s\n' 'time=2026-12-20T09:10:00.000Z level=INFO msg="dispatch: filled issue_last_event for the events stored before this release" rows=7' \
    'time=2026-12-20T09:20:00.500Z level=INFO msg="dispatch: filled artifact_version_counts for the artifacts stored before this release" rows=9' \
    'time=2026-12-20T09:57:30.750Z level=INFO msg="dispatch: filled task run starts for stored document versions" rows=123456' \
    'migrate: AsksOutsideAnchorArtifactIndex count=0' 'migrate: completed release build fake'
} >"$log"
pass_ran='{state: "ran", rows: 123456, from: "2026-12-20T09:20:00.500Z", at: "2026-12-20T09:57:30.750Z", seconds: 2250.25,
  from_line: "dispatch: filled artifact_version_counts for the artifacts stored before this release"}'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-deadline
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --migrate-deadline 21600
((RC == 0)) || fail "up --migrate-deadline 21600 exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
jq -e '.migrate_deadline_seconds == 21600' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep --migrate-deadline 21600: $(jq -c '{migrate_deadline_seconds}' "$run_dir/state.json")"
FAKE_MIGRATE_LOG=$log run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy after up --migrate-deadline 21600 exited $RC: $(cat "$tmp/out")"
for job in migrate-dispatch-rank migrate-dispatch; do
  grep -qxF '  activeDeadlineSeconds: 21600' <<<"$(doc_of Job "$job" "$fake/jobs.yaml")" ||
    fail "the Job $job does not carry up's --migrate-deadline 21600: $(doc_of Job "$job" "$fake/jobs.yaml" | grep activeDeadlineSeconds)"
  jq -e --arg j "$job" --arg log "copy-$job.log" ".copy.migrate_jobs[\$j] | .started_at == \"2026-12-20T09:00:00Z\" and .ended_at == \"2026-12-20T10:00:00Z\"
    and .seconds == 3600 and .end == \"Complete\" and .deadline_seconds == 21600 and .log == \$log and .task_run_starts_fill == $pass_ran" \
    "$run_dir/state.json" >/dev/null ||
    fail "the copy's stage times do not record the Job $job's start, end and its task-run-starts-fill pass from its log: $(jq -c --arg j "$job" '.copy.migrate_jobs[$j]' "$run_dir/state.json")"
  { [ "$(grep '^time=' "$run_dir/stage-logs/copy-$job.log")" = "$(grep -F ' msg="dispatch: filled ' "$log")" ] && ! grep -qF 'migrate database' "$run_dir/stage-logs/copy-$job.log"; } ||
    fail "the run's files do not keep the Job $job's release passes, and no other line its command wrote, beside the copy's stage times: $(cat "$run_dir/stage-logs/copy-$job.log")"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the copy exited $RC: $(cat "$tmp/out")"
pass "up --migrate-deadline 21600 reaches the copy's migrate Job and rank Job, and the copy's stage times hold each Job's start and end, its log and the time and rows of task-run-starts-fill read from it"

reuse_up "$tmp/root-migrate-deadline-default"
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy with no --migrate-deadline exited $RC: $(cat "$tmp/out")"
for job in migrate-dispatch-rank migrate-dispatch; do
  grep -qxF '  activeDeadlineSeconds: 1800' <<<"$(doc_of Job "$job" "$fake/jobs.yaml")" ||
    fail "with no --migrate-deadline the Job $job does not carry 1800: $(doc_of Job "$job" "$fake/jobs.yaml" | grep activeDeadlineSeconds)"
done
jq -e '.copy.migrate_jobs["migrate-dispatch"].task_run_starts_fill == {state: "skipped"}' "$run_dir/state.json" >/dev/null ||
  fail "a Job whose log holds no line of task-run-starts-fill does not record the pass skipped: $(jq -c '.copy.migrate_jobs' "$run_dir/state.json")"
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects ACME,BETA --migrate-deadline 3600
((RC == 0)) || fail "start --reuse-copy --migrate-deadline 3600 exited $RC: $(cat "$tmp/out")"
grep -qxF '  activeDeadlineSeconds: 3600' <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" ||
  fail "start --migrate-deadline 3600 did not reach the migrate Job: $(doc_of Job migrate-dispatch "$fake/jobs.yaml" | grep activeDeadlineSeconds)"
jq -e '.migrate_deadline_seconds == 3600 and .copy.migrate_jobs["migrate-dispatch"].deadline_seconds == 3600' "$run_dir/state.json" >/dev/null ||
  fail "start --migrate-deadline 3600 is not kept in the run's state: $(jq -c '{migrate_deadline_seconds}' "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after start --reuse-copy exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "with no --migrate-deadline both Jobs carry 1800 and a pass with no line is recorded skipped; start --migrate-deadline 3600 keeps its value in the run's state for its Job"
}

part_rolling_updates() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local seen=$tmp/dispatch-deployments.txt name type surge unav problems="" path
: >"$seen"
dispatch_deployments() {
  awk '
    function flush() {
      if (deployment && dispatch) print name, (type == "" ? "-" : type), (surge == "" ? "-" : surge), (unav == "" ? "-" : unav)
      deployment = dispatch = strategy = 0; name = type = surge = unav = ""
    }
    $0 == "---" { flush(); next }
    $0 == "kind: Deployment" { deployment = 1 }
    /^  name: / && name == "" { name = $2 }
    /^        - name: envoy-dispatch$/ { dispatch = 1 }
    /^  strategy:$/ { strategy = 1; next }
    strategy && /^  [a-z]/ { strategy = 0 }
    strategy && /^    type: / { type = $2 }
    strategy && /^      maxSurge: / { surge = $2 }
    strategy && /^      maxUnavailable: / { unav = $2 }
    END { flush() }' "$fake/applied.yaml"
}

replay_mix_setup "$tmp/root-rolling-split" --layout split --api-replicas 2
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy on layout split exited $RC: $(cat "$tmp/out")"
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout on layout split exited $RC: $(cat "$tmp/out")"
dispatch_deployments >>"$seen"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the split runs exited $RC: $(cat "$tmp/out")"
replay_mix_setup "$tmp/root-rolling-fleet"
run_cluster replay-mix --namespace "$ns" ru --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:1" "${embed_args[@]}"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
dispatch_deployments >>"$seen"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet exited $RC: $(cat "$tmp/out")"

for path in "dispatch layout split's api Deployment" "dispatch-worker layout split's worker Deployment" \
  "dispatch-rank copy step 2's ranking Dispatch" "dispatch-aaaaaaaaaaaa replay-mix --fleet's build"; do
  grep -q "^${path%% *} " "$seen" || fail "the runs rendered no Deployment ${path%% *} (${path#* }), so its strategy was not read: $(cut -d' ' -f1 "$seen" | sort -u | tr '\n' ' ')"
done
while read -r name type surge unav; do
  [ "$type $surge $unav" = "RollingUpdate 1 0" ] ||
    problems+="the Deployment $name the copy rendered from dispatch.yaml rolls as $type (maxSurge $surge, maxUnavailable $unav), not RollingUpdate maxSurge 1 maxUnavailable 0"$'\n'
done <"$seen"
[ -z "$problems" ] || fail "$(sort -u <<<"${problems%$'\n'}")"
pass "each Deployment the copy rendered from dispatch.yaml ($(cut -d' ' -f1 "$seen" | sort -u | paste -sd, -)) rolls as RollingUpdate maxSurge 1 maxUnavailable 0, in each of its $(wc -l <"$seen") applies"
}

part_errexit_gaps() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd mark image fault
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  RUN_DIR=$tmp/state-set
  STATE=$RUN_DIR/state.json
  mkdir -p -- "$RUN_DIR"
  printf '%s\n' '{"secrets": {"pg_password": "kept"}}' >"$STATE"
  chmod 600 "$STATE"
  cp -- "$STATE" "$RUN_DIR/before.json"
  writes() {
    state_set 'error("refused")'
    : >"$RUN_DIR/went-on"
  }
  if (writes) 2>"$RUN_DIR/err"; then :; fi
  cmp -s "$STATE" "$RUN_DIR/before.json" ||
    fail "state_set, run where errexit is off, left state.json as '$(cat "$STATE")' after its filter failed"
  [ ! -e "$RUN_DIR/went-on" ] || fail "a caller where errexit is off went on past state_set's failed filter"
  [ -z "$(find "$RUN_DIR" -name '.state.*')" ] || fail "state_set left its temporary file: $(find "$RUN_DIR" -name '.state.*')"
  grep -qF "state.json: the filter 'error(\"refused\")' failed, so state.json is unchanged" "$RUN_DIR/err" ||
    fail "state_set's stop does not name its filter: $(cat "$RUN_DIR/err")"
)
pass "state_set run where errexit is off stops on a failed filter, naming it, with state.json as it was and no temporary file left"

export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-errexit-gaps
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
image=$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")
for fault in ".migrate_job != false|reading .migrate_job != false from state.json failed" \
  "completed_at: .status.completionTime|the Job migrate-dispatch completed, and reading its completion time from kubectl's answer failed"; do
  mark=$(wc -l <"$fake/kubectl.log")
  CLUSTER_TEST_JQ_FAULT=${fault%%|*} run_cluster_override "$jq_fault" rollout --namespace "$ns" --to-commit "$commit_roll"
  ((RC != 0)) || fail "rollout went on past a failed read of '${fault%%|*}': $(cat "$tmp/out")"
  grep -qF -- "${fault#*|}" "$tmp/out" || fail "rollout's stop on a failed read of '${fault%%|*}' does not say '${fault#*|}': $(cat "$tmp/out")"
  [ -z "$(kube_after "$mark" ' apply --server-side ')" ] || fail "rollout rolled a Deployment after a failed read of '${fault%%|*}'"
  [ "$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")" = "$image" ] ||
    fail "state.json moved to the to-build after a failed read of '${fault%%|*}': $(jq -c .images "$LOADTEST_CLUSTER_ROOT/$run/state.json")"
done
# shellcheck disable=SC2016 # jq's own text, which jq_fault looks for in jq's arguments
CLUSTER_TEST_JQ_FAULT='as $snaps' run_cluster_override "$jq_fault" rollout --namespace "$ns" --to-commit "$commit_roll"
((RC != 0)) || fail "rollout went on past a failed write of its record rollout-$commit_roll.json: $(cat "$tmp/out")"
grep -qF "writing $LOADTEST_CLUSTER_ROOT/$run/rollout-$commit_roll.json from the roll's pod listings failed" "$tmp/out" ||
  fail "rollout's stop on a failed write of its record does not name the record: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed rolls exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a roll stops, naming it, on a failed read of up --no-migrate-job's record or of the migrate Job's completion, with nothing rolled and state.json on the run's build, and on a failed write of rollout.json"
}

part_render_refusals() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd mark
export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-render-refusal-job
run_cluster_override 'MIGRATE_DEADLINE_SECONDS=9' up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a render refusal of the migrate Job: $(cat "$tmp/out")"
{ grep -qF "render: MIGRATE_DEADLINE value '9' is not a valid migrate_deadline" "$tmp/out" &&
  grep -qF 'rendering manifests/dispatch-migrate.yaml for the Job migrate-dispatch failed (above), so no Job was created' "$tmp/out"; } ||
  fail "up's stop does not name the render refusal of the migrate Job: $(cat "$tmp/out")"
! grep -qF 'kubectl could not create the Job migrate-dispatch' "$tmp/out" || fail "up reported the render refusal of the migrate Job as a kubectl failure: $(cat "$tmp/out")"
[ -z "$(job_creates migrate-dispatch 0)" ] || fail "up created a migrate Job from a render it refused"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-render-refusal-probe
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster_override 'image_for_commit() { printf "%s\n" ghcr.io/cybermonklabs/legion/envoy:no-digest; }' rollout --namespace "$ns" --to-commit "$commit_roll"
((RC != 0)) || fail "rollout went on past a render refusal of the probe: $(cat "$tmp/out")"
{ grep -qF "render: ENVOY_IMAGE value 'ghcr.io/cybermonklabs/legion/envoy:no-digest' is not a valid image" "$tmp/out" &&
  grep -qF 'rendering manifests/migrate-probe.yaml for the probe of ghcr.io/cybermonklabs/legion/envoy:no-digest failed (above), so no Job was created' "$tmp/out"; } ||
  fail "rollout's stop does not name the render refusal of the probe: $(cat "$tmp/out")"
! grep -qF 'kubectl could not create the Job migrate-probe' "$tmp/out" || fail "rollout reported the render refusal of the probe as a kubectl failure: $(cat "$tmp/out")"
[ -z "$(kube_after "$mark" ' create -f -')" ] || fail "rollout called kubectl create with a probe it refused to render"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused probe exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a render refusal of the migrate Job or of the probe stops the run naming the render and its refusal, with no kubectl create called and no kubectl failure reported"
}

part_all_flags() {

local lists=() flag refused=" " named=" " synopsis problems=""
mapfile -t lists < <(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  printf '%s\n' "$UP_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS" "$UP_LAYOUT_FLAGS"
)
{ [ "${#lists[@]}" = 3 ] && [ -n "${lists[0]}" ] && [ -n "${lists[1]}" ] && [ -n "${lists[2]}" ]; } ||
  fail "cluster.sh's UP_VALUE_FLAGS, UP_BOOLEAN_FLAGS and UP_LAYOUT_FLAGS were not read: ${lists[*]}"
reset_fake
for flag in ${lists[0]}; do
  run_cluster all --namespace "$ns" "--$flag" x
  ! grep -qF "all takes no --$flag " "$tmp/out" || refused+="$flag "
done
for flag in ${lists[1]}; do
  run_cluster all --namespace "$ns" "--$flag"
  ! grep -qF "all takes no --$flag " "$tmp/out" || refused+="$flag "
done
[ ! -s "$fake/kubectl.log" ] || fail "all called kubectl while its flags were read: $(cat "$fake/kubectl.log")"
[ "$refused" != " " ] || fail "all refused none of up's flags, so the reading of its refusals is broken"
synopsis=$(bash "$cluster" --help | tr '\n' ' ' | tr -s ' ' | sed -n "s/.*cluster\.sh all --namespace NS <up's flags except \([^>]*\)>.*/\1/p")
[ -n "$synopsis" ] || fail "cluster.sh --help gives all no synopsis of the form '<up's flags except ...>'"
while read -r flag; do named+="${flag#--} "; done < <(grep -oE -- '--[a-z][a-z-]*' <<<"$synopsis")
[[ $synopsis != *"the layout flags"* ]] || for flag in ${lists[2]}; do named+="$flag "; done
for flag in $refused; do
  [[ $named == *" $flag "* ]] || problems+="all refuses --$flag, which its synopsis in cluster.sh --help does not name"$'\n'
done
for flag in $named; do
  [[ $refused == *" $flag "* ]] || problems+="all's synopsis in cluster.sh --help names --$flag as one of up's flags it refuses, but all takes it"$'\n'
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
pass "all's synopsis in cluster.sh --help names each of up's flags that all refuses ($(tr ' ' '\n' <<<"$refused" | grep -c .) of them) and none that it takes"
}

part_run_job_files_sum() {

local image mix=$tmp/sum-mix.json chat=$tmp/sum-chat.json schedule=$tmp/sum-schedule.json total
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
reset_fake
head -c 600000 /dev/zero | tr '\0' x >"$mix"
head -c 600000 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job carried --mix and --reuse-copy files of 1200000 bytes together"
grep -qF "the files the cluster.sh args name are 1200000 bytes together (--mix '$mix' 600000 bytes, --reuse-copy '$chat' 600000 bytes), over the 1 MiB (1048576 bytes)" "$tmp/out" ||
  fail "run-job's refusal of files over 1 MiB together does not name each file and the sum: $(cat "$tmp/out")"
head -c 524288 /dev/zero | tr '\0' x >"$mix"
head -c 524288 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --dump-bucket example-dump-bucket
((RC == 0)) || fail "run-job refused files of exactly 1048576 bytes together: $(cat "$tmp/out")"
total=$(jq '[.items[] | select(.kind == "ConfigMap") | .data[] | length] | add' "$tmp/out")
[ "$total" = 1048576 ] || fail "run-job's ConfigMap does not carry the two files' 1048576 bytes: $total"
printf x >"$schedule"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --schedule "$schedule"
{ ((RC != 0)) && grep -qF '1048577 bytes together' "$tmp/out" && grep -qF -- "--schedule '$schedule' 1 bytes" "$tmp/out"; } ||
  fail "run-job omitted the schedule from the combined 1 MiB bound"
head -c 524287 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job "${production_args[@]}" --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --schedule "$schedule"
((RC == 0)) || fail "run-job refused an exact 1 MiB total including the schedule: $(cat "$tmp/out")"
total=$(jq '[.items[] | select(.kind == "ConfigMap") | .data[] | length] | add' "$tmp/out")
[ "$total" = 1048576 ] || fail "run-job lost bytes from the exact-limit files including the schedule: $total"
run_cluster status --namespace "$ns"
((RC == 0)) || fail "status in the run-job-files-sum part exited $RC: $(cat "$tmp/out")"
pass "run-job refuses files that pass the ConfigMap's 1 MiB together, naming each file and the sum, the schedule among them, and carries files of exactly 1 MiB together"
}

part_replay_mix_window_pods() {

local sdir f listing start_at run_at end_at stop_at w
replay_mix_setup "$tmp/root-replay-mix-window-pods"
for f in pods.json pods.role.dispatch.json; do
  jq '.items |= map(if .metadata.name == "dispatch-5d9c" then .status.podIP = "10.1.2.3" else . end)' "$fake/$f" >"$fake/$f.new" &&
    mv -- "$fake/$f.new" "$fake/$f"
done
FAKE_KILL_REMOVES=1 run_cluster replay-mix --namespace "$ns" wp --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill dispatch-pod "${embed_args[@]}"
((RC == 0)) || fail "replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
sdir=$run_dir/steps/wp
listing="get --raw /api/v1/namespaces/$ns/pods?labelSelector=dispatch-loadtest%2Frun%3D$run"
start_at=$(awk -v b="$base" -v p="$listing" 'NR > b && substr($0, length($0) - length(p) + 1) == p { print NR; exit }' "$fake/kubectl.log")
end_at=$(awk -v b="$base" -v p="$listing" 'NR > b && substr($0, length($0) - length(p) + 1) == p { n = NR } END { print n }' "$fake/kubectl.log")
run_at=$(rline 'run -source mix')
stop_at=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$start_at" ] && [ -n "$end_at" ] && [ -n "$run_at" ] && [ -n "$stop_at" ] && ((start_at < run_at && run_at < end_at && end_at < stop_at)); } ||
  fail "replay-mix did not list the run's pods before loadgen run started and again before Dispatch was scaled to 0 (start listing ${start_at:-none}, run ${run_at:-none}, end listing ${end_at:-none}, scale to 0 ${stop_at:-none})"
for w in start end; do
  [ -s "$sdir/pods-window-$w.json" ] || fail "replay-mix wrote no pods-window-$w.json"
  cmp -s "$sdir/pods-window-$w.json" "$fake/runner/work/steps/wp/pods-window-$w.json" ||
    fail "replay-mix did not put pods-window-$w.json into the runner's step directory"
  jq -e '.items | any(.metadata.labels["dispatch-loadtest/role"] == "postgres")' "$sdir/pods-window-$w.json" >/dev/null ||
    fail "pods-window-$w.json does not list every pod of the run (no postgres pod): $(jq -c '[.items[].metadata.name]' "$sdir/pods-window-$w.json")"
done
jq -e 'any(.items[]; .metadata.name == "dispatch-5d9c")' "$sdir/pods-window-start.json" >/dev/null ||
  fail "pods-window-start.json does not hold the Dispatch pod running as the window opened"
! jq -e 'any(.items[]; .metadata.name == "dispatch-5d9c")' "$sdir/pods-window-end.json" >/dev/null ||
  fail "pods-window-end.json holds the Dispatch pod the kill deleted in the window, so it was not listed at the window's end"
grep -q '^replay-mix-wp .* -step-parts pod_restarts,pg_statements,hub_store,layout,background,stand_ins,bus_stream,ci_lane,outbox ' "$fake/runner-starts" ||
  fail "loadgen run did not declare its pod, statements, hub, layout, background, stand-in, bus stream and outbox parts: $(grep '^replay-mix-wp ' "$fake/runner-starts")"
jq -e '[.pods[].pod] == ["nats-0", "nats-1", "nats-2"] and .stop_pct == 80' "$sdir/hub-store.json" >/dev/null ||
  fail "replay-mix wrote no hub-store.json of the three hub pods: $(cat "$sdir/hub-store.json" 2>/dev/null)"
cmp -s "$sdir/hub-store.json" "$fake/runner/work/steps/wp/hub-store.json" || fail "replay-mix did not put hub-store.json into the runner's step directory"
put=$(rline ':/work/steps/wp/hub-store.json')
judge=$(rline 'loadgen judge-input')
{ [ -n "$put" ] && [ -n "$judge" ] && ((put < judge)); } || fail "hub-store.json reached the runner after judge-input ran (put ${put:-none}, judge-input ${judge:-none})"
grep -q 'job-files .* stand-ins.json hub-store.json ' "$fake/kubectl.log" || fail "replay-mix did not ship hub-store.json with the step's files"
grep -q '^scrape-wp .* -meta /work/steps/wp/meta.json ' "$fake/runner-starts" ||
  fail "loadgen scrape-processes was not given -meta /work/steps/wp/meta.json: $(grep '^scrape-wp ' "$fake/runner-starts")"
jq -e '.[] | select(.pod == "dispatch-5d9c") | .address == "10.1.2.3:8766" and .ended == true and .final_log == "final-metrics-dispatch-5d9c.log"' "$sdir/pods.json" >/dev/null ||
  fail "pods.json does not give the Dispatch pod the kill deleted its recorded address 10.1.2.3:8766, ended, by its name: $(cat "$sdir/pods.json")"
jq -e 'all(.[]; .pod != null and .pod != "")' "$sdir/pods.json" >/dev/null || fail "a pods.json record names no pod: $(cat "$sdir/pods.json")"
jq -e '.complete == false and (.error | length > 0)' "$sdir/pods-window-deleted.json" >/dev/null ||
  fail "a listing with no resourceVersion claimed a complete deleted-pod watch"
starts_before=$(wc -l <"$fake/runner-starts")
run_cluster replay-mix --namespace "$ns" big --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour day --duration 3h "${embed_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix big: run $run's hub claims are 31Gi each, and its window of 30 + 10800 s at --rate-multiple 10 and its pre-window phase of 0 s at --background-multiple 0 write 364140 B/s × (10 × (30 + 10800) + 0 × 0) = 39436362000 B (36.7 GiB) into each hub pod, which under the store watch's 80% stop line need a claim of 46Gi; nothing was started" "$tmp/out"; } ||
  fail "replay-mix ran a window its copy's hub claims cannot hold: $(cat "$tmp/out")"
[ "$(wc -l <"$fake/runner-starts")" = "$starts_before" ] && [ ! -e "$run_dir/steps/big" ] ||
  fail "replay-mix started something of a run its hub claims cannot hold: $(tail -n 2 "$fake/runner-starts")"
write_pods
jq '.metadata.resourceVersion = "4242"' "$fake/pods.json" >"$fake/pods.json.new" && mv -- "$fake/pods.json.new" "$fake/pods.json"
run_cluster replay-mix --namespace "$ns" wc --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a watched window exited $RC: $(cat "$tmp/out")"
grep -qF -- "get pods -l dispatch-loadtest/run=$run --watch-only --output-watch-events --resource-version=4242 --request-timeout=0 -o json" "$fake/kubectl.log" ||
  fail "replay-mix did not watch the run's pods from the start listing's resourceVersion: $(grep -F -- --watch-only "$fake/kubectl.log")"
jq -e '.complete == true and .error == "" and .resource_version == "4242"
  and [.events[].type] == ["DELETED"] and .events[0].object.metadata.name == "dispatch-5d9c"' "$run_dir/steps/wc/pods-window-deleted.json" >/dev/null ||
  fail "the watch replay-mix stopped at the window's end is not complete with the deleted pod: $(cat "$run_dir/steps/wc/pods-window-deleted.json")"
cmp -s "$run_dir/steps/wc/pods-window-deleted.json" "$fake/runner/work/steps/wc/pods-window-deleted.json" ||
  fail "replay-mix did not put pods-window-deleted.json into the runner's step directory"
FAKE_POD_WATCH_FAIL=1 run_cluster replay-mix --namespace "$ns" wf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a failed watch exited $RC: $(cat "$tmp/out")"
jq -e '.complete == false and (.error | length > 0)' "$run_dir/steps/wf/pods-window-deleted.json" >/dev/null ||
  fail "a watch that exited before the window's end claimed complete: $(cat "$run_dir/steps/wf/pods-window-deleted.json")"
FAKE_POD_WATCH_ERROR=1 run_cluster replay-mix --namespace "$ns" we --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a watch ERROR event exited $RC: $(cat "$tmp/out")"
jq -e '.complete == false and (.error | length > 0) and .events == []' "$run_dir/steps/we/pods-window-deleted.json" >/dev/null ||
  fail "a watch that sent an ERROR event claimed complete: $(cat "$run_dir/steps/we/pods-window-deleted.json")"
[ ! -e "$fake/pod-clock-runtime" ] || fail "pod clock observer started without --pod-clocks on"
jq '.database = "incluster"' "$run_dir/state.json" >"$run_dir/state.json.new" &&
  mv -- "$run_dir/state.json.new" "$run_dir/state.json"
mkdir -p "$tmp/bounds-bin"
cat >"$tmp/bounds-bin/timeout" <<EOF
#!/usr/bin/env bash
printf '%s\n' "timeout \$*" >>"\$FAKE_DIR/bounds"
exec $(PATH=$real_path command -v timeout) "\$@"
EOF
chmod +x "$tmp/bounds-bin/timeout"
PATH=$tmp/bounds-bin:$PATH GOMAXPROCS= GOMEMLIMIT= LOADGEN_GOMAXPROCS= LOADGEN_MEMORY_LIMIT= FAKE_FAST_SLEEP="$replay_fast_sleep 1 70" \
  run_cluster_override "$log_bounds" replay-mix --namespace "$ns" clocks --pod-clocks on --mix "$replay_mix_file" \
    --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --warmup 5m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with pod clocks exited $RC: $(cat "$tmp/out")"
for w in "wait replay-mix-clocks 3080" "timeout 3660 kubectl .* --watch-only " "timeout -k 30 1390 .* pod-clocks "; do
  grep -qE -- "^$w" "$fake/bounds" || fail "no command of a run with --warmup 5m and --duration 1m has the bound '$w', its warm-up counted: $(cat "$fake/bounds")"
done
sdir=$run_dir/steps/clocks
grep -qxF 'GOMAXPROCS=1 GOMEMLIMIT=512MiB' "$fake/pod-clock-runtime" ||
  fail "holder-local pod clock observer did not receive its defined runtime limits"
[ -s "$sdir/pod-clocks.json" ] && [ -s "$fake/pod-clock-stops" ] ||
  fail "replay-mix did not stop and retain its opt-in pod clock observer"
cmp -s "$sdir/pod-clocks.json" "$fake/runner/work/steps/clocks/pod-clocks.json" ||
  fail "replay-mix did not copy raw pod clocks into the runner before judgment"
grep -q '^pod-clocks -namespace .* -selector dispatch-loadtest/run=.* -pg-file .* -out .* -ready .* -stop ' "$fake/loadgen.log" ||
  fail "holder-local pod clock observer missed its private PG file or run scope"
[ -z "$(compgen -G "$run_dir/tmp/pod-clock-pg.*")" ] ||
  fail "replay-mix retained the observer's private database URL file"
grep -q 'job-files .* pod-clocks.json ' "$fake/kubectl.log" ||
  fail "raw pod clock evidence was omitted from job-files"
grep -q 'draining for 70 s' "$tmp/out" || fail "pod clocks changed the deferred sent-batch drain"
run_cluster replay-mix --namespace "$ns" bad-clock --pod-clocks maybe --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF -- '--pod-clocks is on or off' "$tmp/out"; } ||
  fail "replay-mix accepted a malformed pod-clock setting"
FAKE_LOADGEN_FAIL=pod-clocks run_cluster replay-mix --namespace "$ns" failed-clock --pod-clocks on --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "a failed clock probe stopped the measured workload: $(cat "$tmp/out")"
jq -e '.errors | length > 0' "$run_dir/steps/failed-clock/pod-clocks.json" >/dev/null ||
  fail "a failed clock observer lost its unmeasured evidence"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced held_step_run reads them
  NS=$ns CMD=tenfold LOADTEST_TENFOLD_STEP=window OPT=([pod-clocks]=on [duration]=1m)
  # shellcheck disable=SC2034 # the sourced held_step_run reads them
  name=held-clock mix=$replay_mix_file rate=1 sess=1 hour=day duration=1m probe=""
  use_run() { set_run "$run"; }
  require_own_issuer() { :; }
  held_replicas() { :; }
  held_copy_up() { :; }
  snapshot_wait_ready() { :; }
  tenfold_visibility() { :; }
  replay_mix_run() {
    mkdir -p -- "$RUN_DIR/steps/$1"
    replay_pod_clocks_start "$1" "$RUN_DIR/steps/$1"
    die "the held window ends after its observer started"
  }
  held_step_run
) >"$tmp/out" 2>&1 && fail "a held window that ended early passed: $(cat "$tmp/out")"
{ grep -qF 'the held window ends after its observer started' "$tmp/out" && jq -e '.watch_complete' "$run_dir/steps/held-clock/pod-clocks.json" >/dev/null; } ||
  fail "the held window did not start its pod clock observer: $(cat "$tmp/out")"
[ -z "$(compgen -G "$run_dir/tmp/pod-clock-pg.*")" ] ||
  fail "a held window that ended early left its observer running with its private database URL file"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix lists every pod of the run before loadgen run starts and before Dispatch is scaled to 0, into the step and runner, declares every part it runs and gives both samplers meta.json; hub-store.json reaches judge-input and the Job log, and pods.json names a killed pod's recorded address; the deleted-pod watch from the start listing's resourceVersion is complete after the stop's own TERM, and incomplete with no resourceVersion, an early exit or an ERROR event"
}

part_disturbed_pods() {

local t0 at_preempt at_status at_evict at_old at_other want status_want rec rec_at ev_at end_at stop_at put judge base_down down_at del_at
replay_mix_setup "$tmp/root-disturbed-pods"
t0=$(date -u -d "$(jq -r .created "$run_dir/state.json")" +%s)
at_preempt=$(date -u -d "@$((t0 + 300))" +%Y-%m-%dT%H:%M:%SZ)
at_status=$(date -u -d "@$((t0 + 306))" +%Y-%m-%dT%H:%M:%SZ)
at_evict=$(date -u -d "@$((t0 + 400))" +%Y-%m-%dT%H:%M:%SZ)
at_old=$(date -u -d "@$((t0 - 3600))" +%Y-%m-%dT%H:%M:%SZ)
at_other=$(date -u -d "@$((t0 + 100))" +%Y-%m-%dT%H:%M:%SZ)
jq --arg s "$at_status" '{kind: "List", items: ([.items[] | . + {kind: "Pod"}] + [
  {kind: "Pod", metadata: {name: "dispatch-worker-7c9d-x2b7q", labels: {"dispatch-loadtest/role": "dispatch", "dispatch-loadtest/deployment": "dispatch-worker"}},
   spec: {nodeName: "gke-pool-b-1"}, status: {phase: "Failed", reason: "Preempting", message: "Preempted in order to admit critical pod",
     conditions: [{type: "DisruptionTarget", status: "True", reason: "TerminationByKubelet", lastTransitionTime: $s}]}},
  {kind: "Pod", metadata: {name: "migrate-probe-k2j4x", labels: {"dispatch-loadtest/role": "migrate-probe"}, ownerReferences: [{kind: "Job", name: "migrate-probe"}]},
   spec: {nodeName: "gke-pool-a-1"}, status: {phase: "Failed"}},
  {kind: "Deployment", metadata: {name: "dispatch-worker", labels: {"dispatch-loadtest/deployment": "dispatch-worker"}}},
  {kind: "StatefulSet", metadata: {name: "nats", labels: {}}}])}' "$fake/pods.json" >"$fake/run-objects.json"
jq -n --arg p "$at_preempt" --arg e "${at_evict%Z}.123456Z" --arg o "$at_old" --arg x "$at_other" --arg ns "$ns" '{kind: "List", items: [
  {involvedObject: {kind: "Pod", name: "dispatch-worker-7c9d-x2b7q"}, reason: "Preempting", message: "Preempted in order to admit critical pod",
   lastTimestamp: $p, source: {component: "kubelet", host: "gke-pool-b-1"}},
  {involvedObject: {kind: "Pod", name: "dispatch-worker-7c9d-q8w2e"}, reason: "TaintManagerEviction",
   message: "Marking for deletion Pod \($ns)/dispatch-worker-7c9d-q8w2e", eventTime: $e, source: {component: "taint-eviction-controller"}},
  {involvedObject: {kind: "Pod", name: "dispatch-worker-7c9d-m4n5p"}, reason: "TaintManagerEviction",
   message: "Cancelling deletion of Pod \($ns)/dispatch-worker-7c9d-m4n5p", eventTime: $e, source: {component: "taint-eviction-controller"}},
  {involvedObject: {kind: "Pod", name: "other-7f8g-k2j4x"}, reason: "Evicted", message: "The node was low on resource: memory.", lastTimestamp: $x},
  {involvedObject: {kind: "Pod", name: "dispatch-worker-sweep-29966550-h8dlx"}, reason: "TaintManagerEviction",
   message: "Marking for deletion Pod \($ns)/dispatch-worker-sweep-29966550-h8dlx", eventTime: $e, source: {component: "taint-eviction-controller"}},
  {involvedObject: {kind: "Pod", name: "nats-0"}, reason: "Preempted", message: "Preempted by a pod of an earlier run", lastTimestamp: $o},
  {involvedObject: {kind: "Pod", name: "nats-0"}, reason: "Killing", message: "Stopping container nats", lastTimestamp: $x}]}' >"$fake/events.json"
want=$(jq -nc --arg p "$at_preempt" --arg e "$at_evict" --arg ns "$ns" '[
  {pod: "dispatch-worker-7c9d-x2b7q", deployment: "dispatch-worker", node: "gke-pool-b-1", reason: "Preempting",
   message: "Preempted in order to admit critical pod", at: $p, from: "event"},
  {pod: "dispatch-worker-7c9d-q8w2e", deployment: "dispatch-worker", node: null, reason: "TaintManagerEviction",
   message: "Marking for deletion Pod \($ns)/dispatch-worker-7c9d-q8w2e", at: $e, from: "event"}]')

run_cluster replay-mix --namespace "$ns" dp --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix dp exited $RC: $(cat "$tmp/out")"
rec=$run_dir/steps/dp/disturbed-pods.json
jq -e --argjson want "$want" '.pods == $want and .events_error == null and (.read_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))' "$rec" >/dev/null ||
  fail "disturbed-pods.json does not name the preempted pod and the pod the taint manager deleted, and them alone, by their events: $(cat "$rec" 2>/dev/null)"
cmp -s "$rec" "$fake/runner/work/steps/dp/disturbed-pods.json" || fail "replay-mix did not put disturbed-pods.json into the runner's step directory"
rec_at=$(rline 'get pods,deployments,statefulsets,jobs -l dispatch-loadtest/run=')
ev_at=$(rline 'get events --field-selector involvedObject.kind=Pod -o json')
stop_at=$(rline 'scale deployment dispatch --replicas 0')
end_at=$(awk -v b="$base" -v s="${stop_at:-0}" -v p="get --raw /api/v1/namespaces/$ns/pods?labelSelector=dispatch-loadtest%2Frun%3D$run" \
  'NR > b && NR < s && substr($0, length($0) - length(p) + 1) == p { n = NR } END { print n }' "$fake/kubectl.log")
put=$(rline ':/work/steps/dp/disturbed-pods.json')
judge=$(rline 'loadgen judge-input')
{ [ -n "$end_at" ] && [ -n "$rec_at" ] && [ -n "$ev_at" ] && [ -n "$stop_at" ] && [ -n "$put" ] && [ -n "$judge" ] &&
  ((end_at < rec_at && rec_at < ev_at && ev_at < stop_at && put < judge)); } ||
  fail "replay-mix did not read the disturbed pods after the window's end listing and before Dispatch was scaled to 0, into the runner before judge-input (end listing ${end_at:-none}, pods ${rec_at:-none}, events ${ev_at:-none}, scale to 0 ${stop_at:-none}, put ${put:-none}, judge-input ${judge:-none})"
grep -qF "replay-mix dp: pod dispatch-worker-7c9d-x2b7q of dispatch-worker on node gke-pool-b-1: Preempting at $at_preempt (its event): Preempted in order to admit critical pod" "$tmp/out" ||
  fail "replay-mix's log does not say the preempted pod: $(grep -F 'replay-mix dp: pod ' "$tmp/out")"

status_want=$(jq -nc --arg s "$at_status" '[{pod: "dispatch-worker-7c9d-x2b7q", deployment: "dispatch-worker", node: "gke-pool-b-1",
  reason: "Preempting", message: "Preempted in order to admit critical pod", at: $s, from: "status"}]')
FAKE_EVENTS_FAIL=1 run_cluster replay-mix --namespace "$ns" dpe --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix dpe, whose pod events kubectl refused, exited $RC: $(cat "$tmp/out")"
rec=$run_dir/steps/dpe/disturbed-pods.json
jq -e --argjson want "$status_want" '.pods == $want and (.events_error | contains("events is forbidden"))' "$rec" >/dev/null ||
  fail "disturbed-pods.json of a step whose events kubectl refused does not hold the preempted pod's status and the refusal: $(cat "$rec" 2>/dev/null)"
grep -qF "replay-mix dpe: kubectl could not list the namespace's pod events (Error from server (Forbidden): events is forbidden: " "$tmp/out" ||
  fail "replay-mix did not say kubectl refused the pod events: $(grep -F 'replay-mix dpe: ' "$tmp/out")"

FAKE_RUN_OBJECTS_FAIL=1 run_cluster replay-mix --namespace "$ns" dpf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix dpf, whose pod listing kubectl refused, exited $RC: $(cat "$tmp/out")"
[ ! -e "$run_dir/steps/dpf/disturbed-pods.json" ] && [ ! -e "$fake/runner/work/steps/dpf/disturbed-pods.json" ] ||
  fail "replay-mix wrote disturbed-pods.json from a listing kubectl refused: $(cat "$run_dir/steps/dpf/disturbed-pods.json" 2>/dev/null)"
{ grep -qF "replay-mix dpf: kubectl could not list the run's pods (above), so there is no disturbed-pods.json: which pods the cluster preempted, evicted or lost is unmeasured" "$tmp/out" &&
  grep -qF 'statefulsets.apps is forbidden' "$tmp/out"; } ||
  fail "replay-mix did not say the refused listing left the disturbed pods unmeasured: $(cat "$tmp/out")"

base_down=$(wc -l <"$fake/kubectl.log")
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the disturbed pods' steps exited $RC: $(cat "$tmp/out")"
rec=$run_dir/steps/dpf/disturbed-pods.json
jq -e --argjson want "$want" '.pods == $want' "$rec" >/dev/null ||
  fail "down did not record the disturbed pods into the last replay-mix step, which wrote none: $(cat "$rec" 2>/dev/null)"
[ ! -e "$run_dir/disturbed-pods.json" ] || fail "down wrote the run's record beside the last step's: $(cat "$run_dir/disturbed-pods.json")"
down_at=$(awk -v b="$base_down" 'NR > b && index($0, "get pods,deployments,statefulsets,jobs -l") { print NR; exit }' "$fake/kubectl.log")
del_at=$(awk -v b="$base_down" 'NR > b && index($0, "delete jobs -l") { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$down_at" ] && [ -n "$del_at" ] && ((down_at < del_at)); } ||
  fail "down did not read the disturbed pods before its first delete (listing ${down_at:-none}, delete ${del_at:-none})"
grep -qF "down: pod dispatch-worker-7c9d-q8w2e of dispatch-worker on node unknown: TaintManagerEviction at $at_evict (its event): " "$tmp/out" ||
  fail "down's log does not say the pod the taint manager deleted: $(grep -F 'down: ' "$tmp/out")"
pass "replay-mix records, after the window's end listing and before Dispatch is scaled to 0, each pod of the run the cluster disturbed (a preempted pod and a pod the taint manager deleted, by their events; no pod of another owner, no event before the run, no stop, no Job pod's own failure) into the step and the runner before judge-input, and says each; refused events leave the pods' statuses and the refusal; a refused pod listing writes no record and says so; down records them into the last step that wrote none before it deletes anything"
}

part_apply_render_refusals() {

local mark
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
local refuse_one='eval "$(declare -f valid | sed "1s/^valid /valid_real /")"; valid() { [ "$1:$2" != "$CLUSTER_TEST_REFUSE" ] || return 1; valid_real "$@"; }'

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-apply-render-refusal
CLUSTER_TEST_REFUSE=roles:worker run_cluster_override "$refuse_one" up "${up_args[@]}" --dispatch-commit "$commit_ok" --layout split --api-replicas 2
((RC != 0)) || fail "up went on past a render refusal of dispatch-worker: $(cat "$tmp/out")"
{ grep -qF "render: DISPATCH_ROLES value 'worker' is not a valid roles" "$tmp/out" &&
  grep -qF 'rendering manifests/dispatch.yaml failed (above), so kubectl apply was not run' "$tmp/out"; } ||
  fail "up's stop does not name the render refusal of manifests/dispatch.yaml: $(cat "$tmp/out")"
! grep -qF 'kubectl apply of manifests/dispatch.yaml failed' "$tmp/out" || fail "up reported the render refusal of manifests/dispatch.yaml as a kubectl failure"
! grep -q '^  name: dispatch-worker$' "$fake/applied.yaml" || fail "up applied dispatch-worker from a render it refused"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-apply-render-refusal-rank
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
rm -f -- "$fake/applied.yaml"
CLUSTER_TEST_REFUSE=pod:dispatch-rank run_cluster_override "$refuse_one" copy --namespace "$ns" "${copy_args[@]}"
((RC != 0)) || fail "copy went on past a render refusal of dispatch-rank: $(cat "$tmp/out")"
{ grep -qF "value 'dispatch-rank' is not a valid pod" "$tmp/out" &&
  grep -qF 'copy: rendering dispatch-rank (the ranking Dispatch) from manifests/dispatch.yaml failed (above), so it was not applied' "$tmp/out"; } ||
  fail "copy's stop does not name the render refusal of dispatch-rank: $(cat "$tmp/out")"
! grep -qF 'copy: applying dispatch-rank (the ranking Dispatch) failed' "$tmp/out" || fail "copy reported the render refusal of dispatch-rank as an apply failure"
[ ! -s "$fake/applied.yaml" ] || fail "copy applied something from a dispatch-rank render it refused: $(grep -E '^  name:' "$fake/applied.yaml")"
pass "a render refusal of a manifest apply_manifest applies or of the ranking Dispatch stops the run naming the render, with nothing of it applied and no kubectl failure reported"
}

part_apply_render_refusal_fleet() {

local mark sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
local refuse_one='eval "$(declare -f valid | sed "1s/^valid /valid_real /")"; valid() { [ "$1:$2" != "$CLUSTER_TEST_REFUSE" ] || return 1; valid_real "$@"; }'

replay_mix_setup "$tmp/root-apply-render-refusal-fleet"
CLUSTER_TEST_REFUSE=pod:dispatch-aaaaaaaaaaaa run_cluster_override "$refuse_one" replay-mix --namespace "$ns" rf --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:1" "${embed_args[@]}"
((RC != 0)) || fail "replay-mix went on past a render refusal of a fleet build: $(cat "$tmp/out")"
{ grep -qF "value 'dispatch-aaaaaaaaaaaa' is not a valid pod" "$tmp/out" &&
  grep -qF 'replay-mix: rendering the fleet build dispatch-aaaaaaaaaaaa from manifests/dispatch.yaml failed (above), so it was not applied' "$tmp/out"; } ||
  fail "replay-mix's stop does not name the render refusal of the fleet build: $(cat "$tmp/out")"
! grep -qF 'replay-mix: applying the fleet build dispatch-aaaaaaaaaaaa failed' "$tmp/out" || fail "replay-mix reported the render refusal of a fleet build as an apply failure"
! grep -q '^  name: dispatch-aaaaaaaaaaaa$' "$fake/applied.yaml" || fail "replay-mix applied the fleet build from a render it refused"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused fleet render exited $RC: $(cat "$tmp/out")"
pass "a render refusal of a --fleet build stops the run naming the render, with nothing of it applied and no kubectl failure reported"
}

part_hub_store() {

local hub_run hub_dir hub_df=$fake/hub-df hub_err=$tmp/hub-command.err
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-hub-store
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
hub_run=$(jq -r .data.run "$fake/lock.json")
hub_dir=$LOADTEST_CLUSTER_ROOT/$hub_run
# shellcheck disable=SC2329 # wait_for calls it by name
hub_sampled() { [ "$(jq -rs '[.[] | select(has("used_bytes")) | .pod] | unique | length' "$hub_dir/hub-store.jsonl" 2>/dev/null)" = 3 ]; }
wait_for "the run's sampler to read each hub pod's data volume into hub-store.jsonl" hub_sampled
grep -qF -- "-n $ns exec nats-2 -c nats -- df -Pk /data" "$fake/kubectl.log" ||
  fail "the sampler read no hub pod's data volume by df in its nats container: $(grep -F 'df -Pk' "$fake/kubectl.log" | head -n 3)"
[ "$(jq -r .hub_claim_gi "$hub_dir/state.json")" = 31 ] && [ "$(grep -c '^ *storage: 31Gi$' "$fake/applied.yaml")" = 1 ] ||
  fail "up alone did not record the default hub claim, 31Gi, in state.json and render the hub's claim template of it: $(jq -c .hub_claim_gi "$hub_dir/state.json"), $(grep -n 'storage:' "$fake/applied.yaml")"
pass "the run's sampler reads each hub pod's data volume, from up on, into hub-store.jsonl, and up alone makes the default hub claim, 31Gi, which state.json records"
mkdir -p "$hub_df"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091 # followed under shellcheck -x
  source "$cluster"
  NS=$ns
  # shellcheck disable=SC2034 # set_run, which cluster.sh defines, reads it
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run "$hub_run"
  stop_daemon sampler
  readings=$hub_dir/$HUB_STORE_READINGS
  # shellcheck disable=SC2030 # these stay in this subshell, for the store watches it starts; a later part exports its own
  export FAKE_FAST_SLEEP=$HUB_STORE_POLL_SECONDS FAKE_HUB_DF_DIR=$hub_df
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_polls() { [ "$(jq -rs --argjson n "$1" '[group_by(.pod)[] | select(length >= $n)] | length' "$readings" 2>/dev/null)" = 3 ]; }
  hub_command() {
    bash -c 'source "$1"; RUN_DIR=$2; CMD=$3; exit_on_signal; while :; do sleep 1; done' hub-command "$cluster" "$hub_dir" "$2" 2>"$1" &
    HUB_CMD=$!
    proc_start "$HUB_CMD" >"$hub_dir/commands/$HUB_CMD"
  }

  rm -f -- "$readings"
  printf '%s\n' '119537664 59768832' '119537664 83676364' >"$hub_df/nats-0"
  printf '%s\n' '119537664 95630131' >"$hub_df/nats-1"
  export FAKE_HUB_DF_FAIL=nats-2
  hub_command "$hub_err.under" up
  under=$HUB_CMD
  hub_store_watch "$readings" &
  watch=$!
  wait_for "two readings of each hub pod under the stop line" hub_polls 2
  kill "$watch" 2>/dev/null || true
  wait "$watch" 2>/dev/null || true
  [ ! -e "$hub_dir/$HUB_STORE_STOP" ] || fail "a claim a KiB under 80% stopped the run: $(cat "$hub_dir/$HUB_STORE_STOP")"
  kill -0 "$under" 2>/dev/null || fail "a command of the run ended with no claim past 80%: $(cat "$hub_err.under")"
  [ ! -s "$fake/runner-stops" ] || fail "the store watch stopped runner jobs with no claim past 80%: $(cat "$fake/runner-stops")"
  jq -se 'map(select(.pod == "nats-2")) | length > 0 and all(has("error") and (.error | test("nats-2")) and (has("used_bytes") | not))' "$readings" >/dev/null ||
    fail "a failed read is not a reading with its error and no number: $(grep nats-2 "$readings" | head -n 2)"
  declare -A OPT=([rate-multiple]=10 [background-multiple]=10 [phase-duration]=1h [duration]=1h)
  hub_store_json >"$tmp/hub-store.json"
  jq -e --argjson poll "$HUB_STORE_POLL_SECONDS" '.stop_pct == 80 and .poll_seconds == $poll and [.pods[].pod] == ["nats-0", "nats-1", "nats-2"]
    and .sizing == {write_bytes_per_second: 364140, rate_multiple: 10, background_multiple: 10, phase_seconds: 3600, warmup_seconds: 30,
      window_seconds: 3600, need_bytes: 26327322000, claim_bytes: 33285996544}
    and (.pods[0] | .size_bytes == 122406567936 and .peak_used_bytes == 85684596736 and .readings >= 2 and .errors == 0 and (.peak_at | test("Z$")))
    and (.pods[1] | .size_bytes == 122406567936 and .peak_used_bytes == 97925254144)
    and (.pods[2] | .size_bytes == null and .peak_used_bytes == null and .readings == 0 and .errors >= 2 and (.last_error | test("nats-2")))' \
    "$tmp/hub-store.json" >/dev/null ||
    fail "hub-store.json does not give the claims' sizing, each claim's size and peak, and the pod no read reached none: $(cat "$tmp/hub-store.json")"
  for c in "10 10 1h 1h - 26327322000 31" "10 10 3h 1h - 52545402000 62" "10 10 15m 15m - 6663762000 20" \
    "1 2 5m 10m - 447892200 20" "1 - - 5m - 120166200 20" "10 10 1h 1h 5m 27310500000 32"; do
    read -r r m t w warm bytes gi <<<"$c"
    OPT=([rate-multiple]=$r [duration]=$w)
    [ "$warm" = - ] || OPT+=([warmup]=$warm)
    [ "$m" = - ] || OPT+=([background-multiple]=$m [phase-duration]=$t)
    hub_claim_inputs
    hub_claim_size
    [ "$HUB_NEED_BYTES $HUB_NEED_GI" = "$bytes $gi" ] ||
      fail "a run at --rate-multiple $r, --background-multiple $m, --phase-duration $t, --duration $w and --warmup $warm needs $HUB_NEED_BYTES B and a ${HUB_NEED_GI}Gi claim, not $bytes B and ${gi}Gi: $HUB_NEED_WORDS"
  done
  OPT=()
  kill -TERM "$under"
  rc=0
  wait "$under" || rc=$?
  ((rc == 143)) || fail "a command of the run TERMed exited $rc, not 143"
  ! grep -qF "store watch" "$hub_err.under" || fail "a command TERMed with no claim past 80% named the store watch: $(cat "$hub_err.under")"
  pass "a claim a KiB under 80% and a failed read stop nothing, and hub-store.json gives each claim's size and peak, a pod no read reached with none"

  rm -f -- "$readings"
  unset FAKE_HUB_DF_FAIL
  printf '%s\n' '119537664 59768832' >"$hub_df/nats-0"
  printf '%s\n' '119537664 83676364' '119537664 95630132' >"$hub_df/nats-1"
  printf '%s\n' '119537664 11953766' >"$hub_df/nats-2"
  printf '%s\n' replay-mix-tf webhooks-tf >"$fake/runner-running"
  hub_command "$hub_err" tenfold
  stopped=$HUB_CMD
  hub_store_watch "$readings" &
  watch=$!
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_stopped() { [ -s "$hub_dir/$HUB_STORE_STOP" ] && ! kill -0 "$stopped" 2>/dev/null && (($(sort -u "$fake/runner-stops" 2>/dev/null | wc -l) >= 2)); }
  wait_for "the store watch to stop the run once nats-1's claim passed 80%, and each runner job still running with it" hub_stopped
  rc=0
  wait "$stopped" || rc=$?
  ((rc == 143)) || fail "the command the store watch stopped exited $rc, not 143"
  want="the hub's store watch stopped run $hub_run: nats-1's claim holds 91.2 GiB of its 114.0 GiB (80.0%), past the 80% stop line"
  [ "$(cat "$hub_dir/$HUB_STORE_STOP")" = "$want" ] ||
    fail "the store watch's stop does not name the pod, its use and its claim: $(cat "$hub_dir/$HUB_STORE_STOP")"
  grep -qF "tenfold: $want" "$hub_err" || fail "the command the store watch stopped does not say why: $(cat "$hub_err")"
  [ "$(sort "$fake/runner-stops" 2>/dev/null)" = "$(printf '%s\n' replay-mix-tf webhooks-tf)" ] ||
    fail "the store watch did not send each runner job still running its SIGTERM: $(cat "$fake/runner-stops" 2>/dev/null)"
  hub_command "$hub_err.after" tenfold
  after=$HUB_CMD
  seen=$(wc -l <"$readings")
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_more() { (($(wc -l <"$readings") >= seen + 6)); }
  wait_for "two more polls of each hub pod past the stop" hub_more
  kill "$watch" 2>/dev/null || true
  wait "$watch" 2>/dev/null || true
  kill -0 "$after" 2>/dev/null || fail "a reading past the line after the stop stopped a later command again: $(cat "$hub_err.after")"
  [ "$(wc -l <"$fake/runner-stops")" = 2 ] || fail "a reading past the line after the stop stopped runner jobs again: $(cat "$fake/runner-stops")"
  kill "$after" 2>/dev/null || true
  wait "$after" 2>/dev/null || true
  HUB_STORE_STOP=no-such-dir/hub-store-stop.txt
  rm -f -- "$fake/runner-stops"
  hub_store_stop nats-0 122406567936 110000000000 >"$hub_err.unwritten" 2>&1 ||
    fail "a stop whose sentence could not be written did not go on: $(cat "$hub_err.unwritten")"
  grep -qF "the hub's store watch stopped run $hub_run: nats-0's claim holds 102.4 GiB of its 114.0 GiB (89.9%), past the 80% stop line; writing that to $hub_dir/no-such-dir/hub-store-stop.txt failed" "$hub_err.unwritten" ||
    fail "a stop whose sentence could not be written did not say the sentence and the failed write: $(cat "$hub_err.unwritten")"
  [ "$(sort "$fake/runner-stops" 2>/dev/null)" = "$(printf '%s\n' replay-mix-tf webhooks-tf)" ] ||
    fail "a stop whose sentence could not be written sent no runner job its SIGTERM: $(cat "$fake/runner-stops" 2>/dev/null)"
  hub_store_stop nats-0 122406567936 110000000000 >"$hub_err.unwritten" 2>&1
  [ ! -s "$hub_err.unwritten" ] && [ "$(wc -l <"$fake/runner-stops")" = 2 ] ||
    fail "a later reading past the line stopped the run again after a failed write: $(cat "$hub_err.unwritten")"
)
pass "the first reading past 80% of a claim stops the run by name: each live command of it says the pod, its use and its claim and exits 143, each runner job still running takes a SIGTERM, and a later reading past the line stops nothing more"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the store watch's cases exited $RC: $(cat "$tmp/out")"
}

part_hub_claims() {

local claims_run
reset_fake
# shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
export LOADTEST_CLUSTER_ROOT=$tmp/root-hub-claims FAKE_FAST_SLEEP=10 FAKE_HUB_PVCS=nats-0
run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
claims_run=$(jq -r .data.run "$fake/lock.json")
{ ((RC == 1)) && grep -qF "up: the hub's claims nats-js-nats-1, nats-js-nats-2 (31Gi each) did not exist within 120 s of its apply; the run's claims sum to 193Gi (the Postgres claim of 100Gi and the hub's 3 × 31Gi), and a namespace quota (requests.storage) that other claims have taken since up read it is the likely cause" "$tmp/out"; } ||
  fail "up with the claims of nats-1 and nats-2 missing did not die naming them, their size, the run's sum of claims and the quota (exit $RC): $(cat "$tmp/out")"
! grep -q ' rollout status ' "$fake/kubectl.log" || fail "up waited on a rollout with the hub's claims missing: $(grep ' rollout status ' "$fake/kubectl.log")"
[ "$(grep -cF -- "-n $ns get pvc -l dispatch-loadtest/run=$claims_run -o name" "$fake/kubectl.log")" = 13 ] && [ "$(grep -cx 10 "$fake/sleep.log")" = 12 ] ||
  fail "up did not read the run's claims every 10 s for 120 s: $(grep -c ' get pvc ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused up exited $RC: $(cat "$tmp/out")"
reset_fake
unset FAKE_HUB_PVCS
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --nats-volume 1467Gi
((RC == 0)) || fail "up with every hub claim there exited $RC: $(cat "$tmp/out")"
{ [ "$(jq -r .hub_claim_gi "$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/state.json")" = 1467 ] && [ "$(grep -c '^ *storage: 1467Gi$' "$fake/applied.yaml")" = 1 ] &&
  grep -qF 'nats-js-nats-0 1467Gi, nats-js-nats-1 1467Gi, nats-js-nats-2 1467Gi: 4501Gi' "$tmp/out"; } ||
  fail "up --nats-volume 1467Gi did not size the hub's three claims, hold them to the quota and record the size: $(grep -n 'storage:' "$fake/applied.yaml"), $(grep -F "the run's claims" "$tmp/out")"
{ [ "$(grep -c ' get pvc -l ' "$fake/kubectl.log")" = 1 ] && ! grep -qx 10 "$fake/sleep.log" 2>/dev/null; } ||
  fail "up with every hub claim there did not read them once and go on: $(grep -c ' get pvc -l ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "up reads the run's hub claims after its applies and, with any missing after 120 s, dies naming them, their size and the run's sum of claims before any rollout wait; with every claim there it reads them once and goes on, and --nats-volume sizes each of the three"
}

part_claims_quota() {

local quota=$tmp/quota.json class_quota=$tmp/quota-class.json
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-claims-quota
jq -n '{apiVersion: "v1", kind: "List", items: [
  {metadata: {name: "pods"}, status: {hard: {pods: "50"}, used: {pods: "9"}}},
  {metadata: {name: "dispatch-scratch"}, status: {hard: {"requests.storage": "7032Gi", persistentvolumeclaims: "20"},
    used: {"requests.storage": "2265595248640", persistentvolumeclaims: "3"}}}]}' >"$quota"
jq -n '{apiVersion: "v1", kind: "List", items: [{metadata: {name: "ssd"}, status: {
  hard: {"premium-rwo.storageclass.storage.k8s.io/requests.storage": "1Ti", "standard.storageclass.storage.k8s.io/requests.storage": "1Gi"},
  used: {"premium-rwo.storageclass.storage.k8s.io/requests.storage": "832Gi"}}}]}' >"$class_quota"
FAKE_QUOTA_JSON=$quota run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 4830Gi
{ ((RC == 1)) && grep -qF "up: the run's claims (data-postgres-0 4830Gi, nats-js-nats-0 31Gi, nats-js-nats-1 31Gi, nats-js-nats-2 31Gi: 4923Gi) do not fit quota dispatch-scratch's requests.storage: 7032Gi hard, 2110Gi used, 4922Gi free; nothing was created" "$tmp/out"; } ||
  fail "up took claims a Gi past the quota's room, or did not name each claim and the quota's hard, used and free (exit $RC): $(cat "$tmp/out")"
FAKE_PVCS="other-copy" FAKE_QUOTA_JSON=$quota run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 4830Gi
{ ((RC == 1)) && grep -qF "$ns holds now: other-copy 100Gi" "$tmp/out"; } || fail "up did not name the claims that take the quota's room (exit $RC): $(cat "$tmp/out")"
FAKE_QUOTA_JSON=$quota run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 1000 --claim-multiple 7
{ ((RC == 1)) && grep -qF "up: the run's claims (data-postgres-0 10000Gi, nats-js-nats-0 31Gi, nats-js-nats-1 31Gi, nats-js-nats-2 31Gi: 10093Gi) do not fit quota dispatch-scratch's" "$tmp/out"; } ||
  fail "up took a claim of 10000Gi for a 1000 GiB source at multiple 7 beside a quota with 4922Gi free (exit $RC): $(cat "$tmp/out")"
FAKE_QUOTA_JSON=$class_quota run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
{ ((RC == 1)) && grep -qF "up: the run's claims (data-postgres-0 100Gi, nats-js-nats-0 31Gi, nats-js-nats-1 31Gi, nats-js-nats-2 31Gi: 193Gi) do not fit quota ssd's premium-rwo.storageclass.storage.k8s.io/requests.storage: 1024Gi hard, 832Gi used, 192Gi free; nothing was created" "$tmp/out" &&
  ! grep -qF standard.storageclass "$tmp/out"; } ||
  fail "up did not hold the run's claims to its storage class's quota alone (exit $RC): $(cat "$tmp/out")"
FAKE_QUOTA_FORBIDDEN=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
{ ((RC == 1)) && grep -qF "up: kubectl could not list the ResourceQuotas of $ns" "$tmp/out"; } ||
  fail "up went on past a refused read of the namespace's quotas (exit $RC): $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 642.6
{ ((RC != 0)) && grep -q -- '--source-size-gib and --claim-multiple size the claim together' "$tmp/out"; } ||
  fail "up accepted --source-size-gib without --claim-multiple: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi --source-size-gib 10 --claim-multiple 7
{ ((RC != 0)) && grep -q -- '--pg-volume and --source-size-gib/--claim-multiple both size the Postgres claim' "$tmp/out"; } ||
  fail "up accepted --pg-volume beside --source-size-gib and --claim-multiple: $(cat "$tmp/out")"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "up created something or took the lock before refusing the run's claims"
pass "up refuses, before it creates anything, claims whose sum is above the room left by a quota on requests.storage or on its storage class's, naming each claim, its size and the quota's hard, used and free; a namespace whose quotas it cannot read; and either claim flag alone or beside --pg-volume"

FAKE_QUOTA_JSON=$quota run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 4829Gi
{ ((RC == 0)) && grep -qF "up: the run's claims (data-postgres-0 4829Gi, nats-js-nats-0 31Gi, nats-js-nats-1 31Gi, nats-js-nats-2 31Gi: 4922Gi) fit quota dispatch-scratch's requests.storage: 7032Gi hard, 2110Gi used, 4922Gi free" "$tmp/out" &&
  grep -q '^ *storage: 4829Gi$' "$fake/applied.yaml"; } ||
  fail "up did not go on with claims whose sum is the quota's room (exit $RC): $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
reset_fake
FAKE_QUOTA_JSON=$quota FAKE_PVCS=data-postgres-0 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 4830Gi
{ ((RC == 0)) && grep -qF "up: the run's claims (nats-js-nats-0 31Gi, nats-js-nats-1 31Gi, nats-js-nats-2 31Gi: 93Gi; already in $ns and so in used: data-postgres-0) fit quota dispatch-scratch's" "$tmp/out"; } ||
  fail "up counted the Postgres claim already in the namespace against the quota again (exit $RC): $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
{ ((RC == 0)) && [ "$(grep -cF 'up: no ResourceQuota' "$tmp/out")" = 1 ] &&
  grep -qF "up: no ResourceQuota of $ns sets requests.storage or premium-rwo.storageclass.storage.k8s.io/requests.storage, so the run's claims (data-postgres-0 100Gi, nats-js-nats-0 31Gi, nats-js-nats-1 31Gi, nats-js-nats-2 31Gi: 193Gi) meet no storage limit" "$tmp/out"; } ||
  fail "up in a namespace with no storage quota did not say so once and go on (exit $RC): $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "up goes on with claims whose sum fits the quota's room, does not count again a claim already in the namespace, and in a namespace with no storage quota says so once and goes on"
}

part_bus_allow_batched() {

local listener_at edit_at dispatch_at sdir dep doc f lane
reset_fake
# shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
export LOADTEST_CLUSTER_ROOT=$tmp/root-bus-allow-batched FAKE_FAST_SLEEP=$replay_fast_sleep
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --bus-allow-batched
((RC == 0)) || fail "up --bus-allow-batched exited $RC: $(tail -n 5 "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
listener_at=$(grep -n -m1 -- 'scale deployment listener --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
edit_at=$(grep -n -m1 -- 'stream edit ENVOY_NOTIFICATIONS' "$fake/kubectl.log" | cut -d: -f1)
dispatch_at=$(grep -n -m1 -- 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$listener_at" ] && [ -n "$edit_at" ] && [ -n "$dispatch_at" ] && ((listener_at < edit_at && edit_at < dispatch_at)); } ||
  fail "up --bus-allow-batched did not edit ENVOY_NOTIFICATIONS after the listener started and before Dispatch did (kubectl.log lines ${listener_at:-none}, ${edit_at:-none}, ${dispatch_at:-none})"
sed -n "${edit_at}p" "$fake/kubectl.log" | grep -q -- 'stream edit ENVOY_NOTIFICATIONS --allow-fast --force$' ||
  fail "up's stream edit is not nats stream edit ENVOY_NOTIFICATIONS --allow-fast --force: $(sed -n "${edit_at}p" "$fake/kubectl.log")"
jq -e '.bus_allow_batched == true and .bus_allow_batched_set == true' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record that the run's setup set allow_batched: $(jq -c '{bus_allow_batched, bus_allow_batched_set}' "$run_dir/state.json")"
run_cluster replay-mix --namespace "$ns" bab --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix after up --bus-allow-batched exited $RC: $(tail -n 5 "$tmp/out")"
sdir=$run_dir/steps/bab
jq -e '.config.allow_batched == true and .allow_batched_set_by_setup == true' "$sdir/bus-stream.json" >/dev/null ||
  fail "the step's bus-stream.json does not say the run's setup set allow_batched true: $(cat "$sdir/bus-stream.json" 2>/dev/null)"
cmp -s "$sdir/bus-stream.json" "$fake/runner/work/steps/bab/bus-stream.json" || fail "replay-mix did not put the marked bus-stream.json into the runner"
! grep -q 'DISPATCH_OUTBOX_LANE_WINDOW' "$fake/applied.yaml" ||
  fail "up with no --outbox-lane-window rendered DISPATCH_OUTBOX_LANE_WINDOW: $(grep -F DISPATCH_OUTBOX_LANE_WINDOW "$fake/applied.yaml")"
jq -e '.outbox_lane_window == null' "$run_dir/state.json" >/dev/null ||
  fail "state.json records an outbox lane window for an up given none: $(jq -c '{outbox_lane_window}' "$run_dir/state.json")"
jq -e '(has("outbox_lane_window_set_by_setup") | not) and .dispatch_pods == [{pod: "dispatch-5d9c", outbox_lane_window: null}]' "$sdir/bus-stream.json" >/dev/null ||
  fail "the bus-stream.json of a run given no --outbox-lane-window does not read its one Dispatch pod back unset: $(cat "$sdir/bus-stream.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --bus-allow-batched exited $RC: $(cat "$tmp/out")"
reset_fake
FAKE_ALLOW_BATCHED_READBACK=false run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --bus-allow-batched
{ ((RC != 0)) && grep -qF -- "--bus-allow-batched: ENVOY_NOTIFICATIONS reads back allow_batched false after nats stream edit --allow-fast, so the run stops before any load" "$tmp/out"; } ||
  fail "up --bus-allow-batched on a stream that reads back allow_batched false did not stop naming it (exit $RC): $(tail -n 5 "$tmp/out")"
! grep -q -- 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "Dispatch started after allow_batched read back false"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the stopped up exited $RC: $(cat "$tmp/out")"
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --bus-allow-batched
{ ((RC != 0)) && grep -qF "up: --bus-allow-batched sets allow_batched once the listener has made ENVOY_NOTIFICATIONS and before Dispatch starts, which up does only with --database incluster" "$tmp/out"; } ||
  fail "up --database cloudsql --bus-allow-batched was not refused naming why (exit $RC): $(tail -n 5 "$tmp/out")"
! grep -q -- ' apply ' "$fake/kubectl.log" 2>/dev/null || fail "up --database cloudsql --bus-allow-batched applied something before it refused"
pass "up --bus-allow-batched edits ENVOY_NOTIFICATIONS with --allow-fast after the listener makes it and before Dispatch starts, reads allow_batched true back, records it in state.json, and replay-mix's bus-stream.json says the run's setup set it; a read-back of false stops the run before Dispatch starts; --database cloudsql refuses the flag"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-outbox-lane-window-all
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --outbox-lane-window 1000
((RC == 0)) || fail "up --outbox-lane-window 1000 exited $RC: $(tail -n 5 "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
{ grep -qxF '            - {name: DISPATCH_OUTBOX_LANE_WINDOW, value: "1000"}' <<<"$(doc_of Deployment dispatch)" && [ -z "$(doc_of Deployment dispatch-worker)" ]; } ||
  fail "up --outbox-lane-window 1000 did not render DISPATCH_OUTBOX_LANE_WINDOW=1000 on layout all's one Deployment: $(grep -F DISPATCH_OUTBOX_LANE_WINDOW "$fake/applied.yaml")"
jq -e '.outbox_lane_window == 1000' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record up --outbox-lane-window 1000: $(jq -c '{outbox_lane_window}' "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --outbox-lane-window 1000 exited $RC: $(cat "$tmp/out")"
replay_mix_setup "$tmp/root-outbox-lane-window" --layout split --outbox-lane-window 1
for dep in dispatch dispatch-worker; do
  doc=$(doc_of Deployment "$dep")
  { [ -n "$doc" ] && grep -qxF '            - {name: DISPATCH_OUTBOX_LANE_WINDOW, value: "1"}' <<<"$doc"; } ||
    fail "up --layout split --outbox-lane-window 1 did not render DISPATCH_OUTBOX_LANE_WINDOW=1 on the Deployment $dep: $(grep -F DISPATCH_OUTBOX_LANE_WINDOW <<<"$doc")"
done
jq -e '.outbox_lane_window == 1' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record up --outbox-lane-window 1: $(jq -c '{outbox_lane_window}' "$run_dir/state.json")"
split_pods
for f in pods.json pods.role.dispatch.json; do
  jq '.items |= map(if .metadata.name == "dispatch-a1" or .metadata.name == "dispatch-worker-w1"
    then .spec.containers |= map(if .name == "envoy-dispatch" then . + {env: [{name: "DISPATCH_OUTBOX_LANE_WINDOW", value: "1"}]} else . end)
    else . end)' "$fake/$f" >"$fake/$f.new" && mv -- "$fake/$f.new" "$fake/$f"
done
FAKE_HEALTHZ_OUTBOX='"outbox_inbox":"confirmed","outbox_one_at_a_time":true' run_cluster replay-mix --namespace "$ns" lw --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix after up --outbox-lane-window 1 exited $RC: $(tail -n 5 "$tmp/out")"
sdir=$run_dir/steps/lw
jq -e '.outbox_lane_window_set_by_setup == 1 and .dispatch_pods == [{pod: "dispatch-a1", outbox_lane_window: "1"},
  {pod: "dispatch-a2", outbox_lane_window: null}, {pod: "dispatch-worker-w1", outbox_lane_window: "1"}]' "$sdir/bus-stream.json" >/dev/null ||
  fail "the step's bus-stream.json does not give the run's window and each Dispatch pod's own, null for the pod without one: $(cat "$sdir/bus-stream.json" 2>/dev/null)"
cmp -s "$sdir/bus-stream.json" "$fake/runner/work/steps/lw/bus-stream.json" || fail "replay-mix did not put the bus-stream.json of the pods' windows into the runner"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --layout split --outbox-lane-window 1 exited $RC: $(cat "$tmp/out")"
for lane in 0 1001; do
  reset_fake
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --outbox-lane-window "$lane"
  { ((RC != 0)) && grep -qF -- "up: --outbox-lane-window '$lane' is not a whole number from 1 to 1000" "$tmp/out"; } ||
    fail "up took --outbox-lane-window $lane (exit $RC): $(tail -n 5 "$tmp/out")"
  no_create || fail "up created something before it refused --outbox-lane-window $lane"
done
pass "up --outbox-lane-window N renders DISPATCH_OUTBOX_LANE_WINDOW=N on every Dispatch Deployment, the one under layout all and dispatch and dispatch-worker under layout split, and records N in state.json; replay-mix's bus-stream.json carries N and each Dispatch pod's own value, null for a pod without one; the up --bus-allow-batched run above, given no --outbox-lane-window, renders none, records null and reads its pod back unset; up refuses 0 and 1001 before it creates anything"
}

part_outbox_prewindow() {

local sdir hz watch_first watch_last run_at stopped case_name frag words silent holder
replay_mix_setup "$tmp/root-outbox-prewindow" --outbox-lane-window 200
printf '%s\n' 'envoy_dispatch_outbox_oldest_unsent_seconds 4' 'envoy_dispatch_outbox_send_seconds_count 12' \
  'envoy_dispatch_outbox_windows_total{outcome="batch"} 3' 'envoy_dispatch_outbox_windows_total{outcome="one_at_a_time"} 1' >"$fake/metrics.dispatch-5d9c"
FAKE_HEALTHZ_OUTBOX='"outbox_inbox":"confirmed","outbox_one_at_a_time":false' run_cluster replay-mix --namespace "$ns" ok --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix at DISPATCH_OUTBOX_LANE_WINDOW 200 on a pod that answers the outbox's fields as it should exited $RC: $(tail -n 5 "$tmp/out")"
sdir=$run_dir/steps/ok
jq -e '.checked and .lane_window == 200 and .problems == [] and [.pods[].pod] == ["dispatch-5d9c"]
  and .pods[0].status == 200 and .pods[0].healthz.outbox_inbox == "confirmed" and .pods[0].healthz.outbox_one_at_a_time == false and .pods[0].no_fast_batch_line == false' \
  "$sdir/outbox-healthz.json" >/dev/null || fail "the step's outbox-healthz.json does not hold the pod's /healthz and a passed check at 200: $(cat "$sdir/outbox-healthz.json" 2>/dev/null)"
cmp -s "$sdir/outbox-healthz.json" "$fake/runner/work/steps/ok/outbox-healthz.json" || fail "replay-mix did not put outbox-healthz.json into the runner"
jq -se 'length >= 2 and all(.pod == "dispatch-5d9c" and .oldest_unsent_seconds == 4 and .sent == 12 and .windows == {batch: 3, one_at_a_time: 1} and (.at | type) == "number")' \
  "$sdir/outbox-watch.jsonl" >/dev/null || fail "the step's outbox-watch.jsonl does not hold the pod's outbox series each round: $(cat "$sdir/outbox-watch.jsonl" 2>/dev/null)"
cmp -s "$sdir/outbox-watch.jsonl" "$fake/runner/work/steps/ok/outbox-watch.jsonl" || fail "replay-mix did not put outbox-watch.jsonl into the runner"
hz=$(rline2 'exec dispatch-5d9c' '%{http_code}')
watch_first=$(rline 'http://127.0.0.1:8766/metrics')
watch_last=$(awk -v b="$base" 'NR > b && index($0, "http://127.0.0.1:8766/metrics") { n = NR } END { print n }' "$fake/kubectl.log")
run_at=$(rline 'run -source mix')
stopped=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$hz" ] && [ -n "$watch_first" ] && [ -n "$run_at" ] && [ -n "$stopped" ] && ((hz < watch_first && watch_first < run_at && run_at < watch_last && watch_last < stopped)); } ||
  fail "replay-mix did not read /healthz before any load, then the outbox series from before the window to Dispatch's stop (healthz ${hz:-none}, metrics ${watch_first:-none}..${watch_last:-none}, run ${run_at:-none}, stop ${stopped:-none})"
for case_name in pending batches older warned; do
  rm -f -- "$fake/podlog.dispatch-5d9c"
  case $case_name in
    pending) frag='"outbox_inbox":"pending","outbox_one_at_a_time":false' words='dispatch-5d9c: outbox_inbox "pending"' ;;
    batches) frag='"outbox_inbox":"confirmed","outbox_one_at_a_time":true' words='dispatch-5d9c: outbox_one_at_a_time true' ;;
    older) frag='' words='dispatch-5d9c: outbox_inbox null, no outbox_one_at_a_time (a build older than the field)' ;;
    warned)
      frag='"outbox_inbox":"confirmed","outbox_one_at_a_time":false'
      words='dispatch-5d9c: its log holds "dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time"'
      printf '%s\n' '2026-12-28T00:00:01.000000000Z time=2026-12-28T00:00:01.000Z level=WARN msg="dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time"' >"$fake/podlog.dispatch-5d9c"
      ;;
  esac
  base=$(wc -l <"$fake/kubectl.log")
  FAKE_HEALTHZ_OUTBOX=$frag run_cluster replay-mix --namespace "$ns" "stop-$case_name" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
  { ((RC != 0)) && grep -qF "the outbox's pre-window check stopped the run before any load" "$tmp/out" && grep -qF -- "$words" "$tmp/out"; } ||
    fail "replay-mix at 200 on a pod whose /healthz or log reads $case_name did not stop naming it (exit $RC): $(tail -n 3 "$tmp/out")"
  [ -z "$(rline 'run -source mix')" ] && ! grep -q "^replay-mix-stop-$case_name " "$fake/runner-starts" && [ -z "$(rline 'http://127.0.0.1:8766/metrics')" ] ||
    fail "replay-mix at 200 on a pod that reads $case_name started its load or its outbox watch before it stopped"
  jq -e --arg w "$words" '.checked and (.problems | index($w)) != null' "$run_dir/steps/stop-$case_name/outbox-healthz.json" >/dev/null ||
    fail "the stopped step's outbox-healthz.json does not name what stopped it: $(cat "$run_dir/steps/stop-$case_name/outbox-healthz.json" 2>/dev/null)"
done
rm -f -- "$fake/podlog.dispatch-5d9c"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the outbox's pre-window checks exited $RC: $(cat "$tmp/out")"
replay_mix_setup "$tmp/root-outbox-prewindow-split" --layout split --outbox-lane-window 200
split_pods
FAKE_OUTBOX_HOLDER=dispatch-worker-w1 FAKE_HEALTHZ_NO_OUTBOX='dispatch-a1 dispatch-a2' FAKE_HEALTHZ_OUTBOX='"outbox_inbox":"confirmed","outbox_one_at_a_time":false' \
  run_cluster replay-mix --namespace "$ns" split --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix at 200 on layout split, whose api pods run no outbox and whose worker answers as it should, exited $RC: $(tail -n 5 "$tmp/out")"
jq -e '.checked and .problems == [] and [.pods[] | [.pod, .healthz.outbox_inbox]] == [["dispatch-a1", null], ["dispatch-a2", null], ["dispatch-worker-w1", "confirmed"]]' \
  "$run_dir/steps/split/outbox-healthz.json" >/dev/null ||
  fail "the split step's outbox-healthz.json does not hold each pod's /healthz and a passed check: $(cat "$run_dir/steps/split/outbox-healthz.json" 2>/dev/null)"
for case_name in none pending refused batches absent holder; do
  silent='dispatch-a1 dispatch-a2' holder=dispatch-worker-w1 frag='"outbox_inbox":"confirmed","outbox_one_at_a_time":false'
  case $case_name in
    none) silent='dispatch-a1 dispatch-a2 dispatch-worker-w1' holder="" words='no Dispatch pod runs an outbox' ;;
    pending) frag='"outbox_inbox":"pending","outbox_one_at_a_time":false' words='dispatch-worker-w1: outbox_inbox "pending"' ;;
    refused) frag='"outbox_inbox":"refused","outbox_one_at_a_time":false' words='dispatch-worker-w1: outbox_inbox "refused"' ;;
    batches) frag='"outbox_inbox":"confirmed","outbox_one_at_a_time":true' words='dispatch-worker-w1: outbox_one_at_a_time true' ;;
    absent) silent=dispatch-a1 frag='' words='dispatch-a2: outbox_inbox null, no outbox_one_at_a_time (a build older than the field)' ;;
    holder) holder=dispatch-a1 words='dispatch-a1: outbox_inbox null, outbox_one_at_a_time null' ;;
  esac
  base=$(wc -l <"$fake/kubectl.log")
  FAKE_OUTBOX_HOLDER=$holder FAKE_HEALTHZ_NO_OUTBOX=$silent FAKE_HEALTHZ_OUTBOX=$frag run_cluster replay-mix --namespace "$ns" "split-$case_name" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
  { ((RC != 0)) && grep -qF "the outbox's pre-window check stopped the run before any load" "$tmp/out" && grep -qF -- "$words" "$tmp/out" && [ -z "$(rline 'run -source mix')" ]; } ||
    fail "replay-mix at 200 on layout split did not stop before its load on $case_name, naming it (exit $RC): $(tail -n 3 "$tmp/out")"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the split layout's pre-window checks exited $RC: $(cat "$tmp/out")"
pod_up "$tmp/root-outbox-prewindow-unchecked"
rm -f -- "$fake/metrics.dispatch-5d9c"
FAKE_OUTBOX_DB='7|5' run_cluster replay-mix --namespace "$ns" older --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix of a run given no --outbox-lane-window, on a build without the outbox's fields, exited $RC: $(tail -n 5 "$tmp/out")"
jq -e '(.checked | not) and .lane_window == null and .problems == null and (.pods[0].healthz | has("outbox_one_at_a_time") | not)' \
  "$run_dir/steps/older/outbox-healthz.json" >/dev/null || fail "the unchecked run's outbox-healthz.json does not report the older build's answer unchecked: $(cat "$run_dir/steps/older/outbox-healthz.json" 2>/dev/null)"
FAKE_TIER_DIFFERS="max_wal_size is 32GB, not 1504MB" run_cluster replay-mix --namespace "$ns" raised --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
{ ((RC != 0)) && grep -qF "the copy's Postgres does not have the settings of its tier, production's: max_wal_size is 32GB, not 1504MB" "$tmp/out" && ! grep -q '^replay-mix-raised ' "$fake/runner-starts"; } ||
  fail "replay-mix opened a window on a Postgres whose settings are not its tier's (exit $RC): $(tail -n 3 "$tmp/out")"
jq -se 'group_by(.at) | length >= 2 and all(any(.pod == "postgres-0" and .oldest_unsent_seconds == 7 and .events_updated == 5 and .sent == null))' "$run_dir/steps/older/outbox-watch.jsonl" >/dev/null ||
  fail "the outbox watch of a build that serves no age did not read it from the database each round: $(cat "$run_dir/steps/older/outbox-watch.jsonl" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the unchecked replay-mix exited $RC: $(cat "$tmp/out")"
pass "replay-mix reads each Dispatch pod's /healthz and its log before any load into outbox-healthz.json; at DISPATCH_OUTBOX_LANE_WINDOW 200 it runs on outbox_inbox confirmed and outbox_one_at_a_time false and reads the pods' outbox series from then to Dispatch's stop into outbox-watch.jsonl, and stops before any load, naming what it read, on a pending inbox, outbox_one_at_a_time true, a build without the field or the log's no-fast-batch line; a run given no --outbox-lane-window reports an older build's answer and stops nothing"
}

part_outbox_dump() {

local sdir pod role case_name stopped first_quit last_quit
replay_mix_setup "$tmp/root-outbox-dump"
split_pods
printf '%s\n' \
  '2026-12-28T00:00:01.000000000Z time=2026-12-28T00:00:01.000Z level=INFO msg="dispatch outbox: took the publisher hold" instance=i-a2 started=2026-12-28T00:00:01Z' \
  '2026-12-28T00:00:09.500000000Z time=2026-12-28T00:00:09.500Z level=INFO msg="dispatch outbox: lost the publisher hold" instance=i-a2 stopped=2026-12-28T00:00:09Z' >"$fake/podlog.dispatch-a2"
printf '%s\n' \
  '2026-12-28T00:00:05.25Z time=2026-12-28T00:00:05.250Z level=INFO msg="dispatch outbox: took the publisher hold" instance=i-a1 started=2026-12-28T00:00:05Z' >"$fake/podlog.dispatch-a1"
printf '%s\n' \
  '2026-12-28T00:00:02Z time=2026-12-28T00:00:02.000Z level=INFO msg="dispatch outbox: took the publisher hold" instance=i-w1 started=2026-12-28T00:00:02Z' \
  '2026-12-28T00:00:03Z time=2026-12-28T00:00:03.000Z level=INFO msg="dispatch outbox: released the publisher hold" instance=i-w1 reason=stopped' >"$fake/podlog.dispatch-worker-w1"
for case_name in young moving; do
  for pod in dispatch-a1 dispatch-a2 dispatch-worker-w1; do
    if [ "$case_name" = young ]; then
      printf '%s\n' 'envoy_dispatch_outbox_oldest_unsent_seconds 59' 'envoy_dispatch_outbox_send_seconds_count 12' >"$fake/metrics.$pod"
    else
      printf '%s\n' 'envoy_dispatch_outbox_oldest_unsent_seconds 90' >"$fake/metrics.$pod"
    fi
  done
  FAKE_OUTBOX_SENDS_MOVE=${case_name#young} run_cluster_fake_clock replay-mix --namespace "$ns" "$case_name" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
  ((RC == 0)) || fail "replay-mix whose outbox reads $case_name exited $RC: $(tail -n 5 "$tmp/out")"
  jq -se '(map(.at) | max - min) >= 60' "$run_dir/steps/$case_name/outbox-watch.jsonl" >/dev/null ||
    fail "the $case_name step's outbox rounds do not span 60 s, so it proves nothing: $(cat "$run_dir/steps/$case_name/outbox-watch.jsonl")"
  { [ ! -e "$fake/quits" ] && [ ! -e "$run_dir/steps/$case_name/outbox-dump.json" ] && [ ! -e "$run_dir/outbox-dump.step" ]; } ||
    fail "replay-mix sent SIGQUIT to Dispatch on an outbox that reads $case_name: $(cat "$fake/quits" 2>/dev/null)"
done
for pod in dispatch-a1 dispatch-a2 dispatch-worker-w1; do
  printf '%s\n' 'envoy_dispatch_outbox_oldest_unsent_seconds 90' 'envoy_dispatch_outbox_send_seconds_count 12' >"$fake/metrics.$pod"
done
base=$(wc -l <"$fake/kubectl.log")
run_cluster_fake_clock replay-mix --namespace "$ns" still --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "replay-mix whose outbox stands still exited $RC: $(tail -n 5 "$tmp/out")"
sdir=$run_dir/steps/still
[ "$(paste -sd' ' "$fake/quits" 2>/dev/null)" = "dispatch-a2 dispatch-worker-w1 dispatch-a1" ] ||
  fail "replay-mix did not send SIGQUIT to each Dispatch pod once, the standbys first and the holder dispatch-a1 last: $(paste -sd' ' "$fake/quits" 2>/dev/null)"
jq -e '.why.oldest_unsent_seconds == 90 and .why.sent == 36 and .why.at - .why.unchanged_since >= 60
  and .holder == {pod: "dispatch-a1", instance: "i-a1"}
  and [.pods[] | [.pod, .role, .sent, .log]] == [["dispatch-a2", "standby", true, "goroutines-dispatch-a2.log"],
    ["dispatch-worker-w1", "standby", true, "goroutines-dispatch-worker-w1.log"], ["dispatch-a1", "holder", true, "goroutines-dispatch-a1.log"]]
  and all(.pods[]; .at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T"))' "$sdir/outbox-dump.json" >/dev/null ||
  fail "the step's outbox-dump.json does not name why, the holder and each pod's role, time and log: $(cat "$sdir/outbox-dump.json" 2>/dev/null)"
cmp -s "$sdir/outbox-dump.json" "$fake/runner/work/steps/still/outbox-dump.json" || fail "replay-mix did not put outbox-dump.json into the runner"
for pod in dispatch-a1 dispatch-a2 dispatch-worker-w1; do
  { grep -qxF "goroutine 1 [running]: $pod" "$sdir/goroutines-$pod.log" && cmp -s "$sdir/goroutines-$pod.log" "$fake/runner/work/steps/still/goroutines-$pod.log" &&
    [ -n "$(rline "logs $pod -c envoy-dispatch --previous")" ]; } ||
    fail "replay-mix did not save $pod's log of its dumped container (kubectl logs --previous) into the step and the runner: $(cat "$sdir/goroutines-$pod.log" 2>/dev/null)"
  role=standby
  [ "$pod" != dispatch-a1 ] || role=holder
  grep -qE "^[a-z.-]+: replay-mix still: SIGQUIT to $pod's envoy-dispatch, the $role, at [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z: sent$" "$tmp/out" ||
    fail "the run's log does not name $pod, the $role, and the time of its SIGQUIT: $(grep -F 'SIGQUIT to' "$tmp/out")"
done
first_quit=$(rline 'kill -QUIT 1')
last_quit=$(awk -v b="$base" 'NR > b && index($0, "kill -QUIT 1") { n = NR } END { print n }' "$fake/kubectl.log")
stopped=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$first_quit" ] && [ -n "$stopped" ] && ((last_quit < stopped)); } ||
  fail "replay-mix sent SIGQUIT after it began to stop Dispatch (first ${first_quit:-none}, last ${last_quit:-none}, stop ${stopped:-none})"
grep -qE 'job-files .*outbox-dump\.json goroutines-\*\.log' "$fake/kubectl.log" || fail "job-files did not ship outbox-dump.json and the goroutines logs"
run_cluster_fake_clock replay-mix --namespace "$ns" again --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
((RC == 0)) || fail "a second replay-mix whose outbox stands still exited $RC: $(tail -n 5 "$tmp/out")"
{ [ "$(wc -l <"$fake/quits")" = 3 ] && [ ! -e "$run_dir/steps/again/outbox-dump.json" ]; } ||
  fail "a second step of the run sent SIGQUIT again: $(paste -sd' ' "$fake/quits")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the outbox dumps exited $RC: $(cat "$tmp/out")"
pod_up "$tmp/root-outbox-dump-database"
split_pods
for pod in dispatch-a1 dispatch-a2 dispatch-worker-w1; do : >"$fake/metrics.$pod"; done
FAKE_OUTBOX_DB='90|5' run_cluster_fake_clock replay-mix --namespace "$ns" database --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m
{ ((RC == 0)) && [ "$(wc -l <"$fake/quits")" = 3 ] && jq -e '.why.oldest_unsent_seconds == 90 and .why.sent == 5' "$run_dir/steps/database/outbox-dump.json" >/dev/null; } ||
  fail "an outbox that stands still by the database, on a build that serves no age, was not dumped: exit $RC: $(cat "$run_dir/steps/database/outbox-watch.jsonl" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the outbox dumps exited $RC: $(cat "$tmp/out")"
pass "replay-mix sends SIGQUIT to each Dispatch pod's envoy-dispatch, standbys first and the holder last (the pod whose newest hold line is the latest took, so a standby's later lost hides it not), once its outbox's oldest unsent event is 60 s old or more with the sends summed over the pods unchanged for 60 s, before it stops Dispatch; it saves each dumped container's log and outbox-dump.json into the step and the runner for job-files and names each pod, its role and time in its log; a gauge under 60 s or a moving send counter dumps nothing, and a run dumps once"
}

# shellcheck source=packages/envoy/loadtest/cluster/test-standins.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-standins.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-prewindow.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-prewindow.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-cilane.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-cilane.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-held.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-held.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-fleet.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-fleet.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-intake.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-intake.sh"
if [[ $cluster_test_part == image-* ]]; then
# shellcheck source=packages/envoy/loadtest/cluster/test-image.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-image.sh"
fi

"part_${cluster_test_part//-/_}"
check_part_end "$cluster_test_part" "$CLUSTER_TEST_MARK" "$fake"
