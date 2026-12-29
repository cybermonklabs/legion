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
  cp -- "$here"/{cluster.sh,standins.sh,prewindow.sh,cilane.sh,scratch.sh,recall.sh,shapes.sh,failover.sh,render-nats.sh,nats-values.yaml,nats-*.tgz} "$cluster/"
  cp -- "$here"/readiness-*.sql "$cluster/"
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
  [ ! -s "${long_arguments:-}" ] || cat -- "$long_arguments" >&2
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
fake_p=${LOADTEST_RUN_NAME:+$LOADTEST_RUN_NAME-}
sent=("$@")
[ -z "$fake_p" ] || set -- "${@//"$fake_p"/}"
lockf=$FAKE_DIR/${fake_p}lock.json
read_input() {
  input=$(cat)
  [ -z "$fake_p" ] || {
    printf '%s\n---\n' "$input" >>"$FAKE_DIR/named.yaml"
    input=${input//"$fake_p"/}
  }
}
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
      -token-file | -listener-token-file | -pg-file | -dsn-file | -key-file | -client-secret-file | -secret-file)
        [[ $prev != -dsn-file || $a != /work/secrets/failover.* ]] || { prev=$a; continue; }
        ((++n))
        [ "${a%/*}" = "$dir" ] || { echo "fake kubectl exec: the start claims $dir, and its job's $prev names $a" >&2; return 1; }
        ;;
    esac
    prev=$a
  done
  ((n > 0)) || { echo "fake kubectl exec: a start given credentials gives its job no -…-file flag" >&2; return 1; }
}
# graph_walkable_fake SCRIPT: loadgen graph-walkable on the DSN the runner composes, SCRIPT that
# call's script, which goes into graph-runs. As loadgen reads its -stall-log through the wait, the
# fake waits up to 10 s for that file to hold a line and records what it holds then, "<stall-log>:
# <its first line>", into graph-stall-logs. It writes its -out file in the runner and gives up as
# loadgen does: exit 1 (gave_up stalled, walkable_at null) for the step FAKE_GRAPH_COLD's wait
# before its replay and for the prewarm step FAKE_GRAPH_COLD_PREWARM's wait after its ready time,
# exit 3 (gave_up late) for the step FAKE_GRAPH_LATE's and exit 4 (gave_up stall-log) for the step
# FAKE_GRAPH_STALL_BAD's. Its -bound values are read as the runner's sh reads its script, each
# quoted: a catalog kind of meaning_vectors that none names is refused, exit 4 and no file, as
# loadgen refuses a catalog holding a kind with no bound. Its exit status is the call's. With
# FAKE_GRAPH_TAKES=SECONDS, each wait moves FAKE_DIR/clock, where a test keeps one, on by SECONDS
# before it answers, as the fake sleep moves it (one writer at a time, the new second renamed in).
graph_walkable_fake() {
  local c=$1 graph_out stall kind
  printf '%s\n' "$c" >>"$FAKE_DIR/graph-runs"
  graph_out=${c##* -out }
  graph_out=${graph_out%%[[:space:]]*}
  mkdir -p "$FAKE_DIR/runner${graph_out%/*}"
  stall=${c##* -stall-log }
  stall=${stall%%[[:space:]]*}
  if [ "$stall" != "$c" ]; then
    for _ in $(seq 100); do
      [ ! -s "$FAKE_DIR/runner$stall" ] || (($(wc -l <"$FAKE_DIR/runner$stall") < ${FAKE_STALL_LINES:-1})) || break
      read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
    done
    printf '%s: %s\n' "$stall" "$(head -n1 "$FAKE_DIR/runner$stall" 2>/dev/null)" >>"$FAKE_DIR/graph-stall-logs"
  fi
  if [ -n "${FAKE_GRAPH_TAKES:-}" ] && [ -f "$FAKE_DIR/clock" ]; then
    {
      flock 9
      printf '%s\n' "$(($(<"$FAKE_DIR/clock") + FAKE_GRAPH_TAKES))" >"$FAKE_DIR/clock.$$"
      mv -f -- "$FAKE_DIR/clock.$$" "$FAKE_DIR/clock"
    } 9>>"$FAKE_DIR/clock.lock"
  fi
  for kind in ask_part comment_block document_block issue message_block; do
    if [[ $c != *" -bound '$kind>"* ]]; then
      echo "loadgen graph-walkable: the catalog holds copies of a kind with no -bound: $kind (in meaning_vectors_p0)" >&2
      return 4
    fi
  done
  # pre_wait STEP: this is the wait before the step STEP's replay, whose file is graphs-warm.json
  # for the measured step and graphs-warm-STEP.json for a later one.
  pre_wait() { [ "$graph_out" = "/work/steps/$1/graphs-warm.json" ] || [ "$graph_out" = "/work/steps/$1/graphs-warm-$1.json" ]; }
  if { [ -n "${FAKE_GRAPH_COLD:-}" ] && pre_wait "$FAKE_GRAPH_COLD"; } ||
    { [ -n "${FAKE_GRAPH_COLD_PREWARM:-}" ] && [ "$graph_out" = "/work/steps/prewarm-$FAKE_GRAPH_COLD_PREWARM/graphs-warm-$FAKE_GRAPH_COLD_PREWARM.json" ]; }; then
    printf '{"walkable_at": null, "gave_up": "stalled"}\n' >"$FAKE_DIR/runner$graph_out"
    echo 'loadgen graph-walkable: the stall log did not grow for 30m0s: meaning_vectors_p0_hnsw is not walkable' >&2
    return 1
  fi
  if [ -n "${FAKE_GRAPH_UNMEASURED:-}" ] && pre_wait "$FAKE_GRAPH_UNMEASURED"; then
    printf '{"walkable_at": null, "gave_up": "unmeasured", "unmeasured": "not measured: this server keeps no such record"}\n' >"$FAKE_DIR/runner$graph_out"
    echo 'loadgen graph-walkable: not measured: this server keeps no such record' >&2
    return 5
  fi
  if [ -n "${FAKE_GRAPH_LATE:-}" ] && pre_wait "$FAKE_GRAPH_LATE"; then
    printf '{"walkable_at": null, "gave_up": "late"}\n' >"$FAKE_DIR/runner$graph_out"
    echo 'loadgen graph-walkable: the deadline passed: meaning_vectors_p0_hnsw is not walkable' >&2
    return 3
  fi
  if [ -n "${FAKE_GRAPH_STALL_BAD:-}" ] && pre_wait "$FAKE_GRAPH_STALL_BAD"; then
    printf '{"walkable_at": null, "gave_up": "stall-log"}\n' >"$FAKE_DIR/runner$graph_out"
    echo "loadgen graph-walkable: reading the stall log $stall: line 2: a pass end line without its partitions" >&2
    return 4
  fi
  printf '{"walkable_at": "%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$FAKE_DIR/runner$graph_out"
  echo 'loadgen graph-walkable: every meaning graph is walkable'
}
# The migrate step's two Jobs, migrate-probe and migrate-<deployment>, which the fake create keeps
# as FAKE_DIR/job.<name>.yaml until a delete of the Job by name removes it. job-events.log holds
# "create|poll|delete NAME LINE [END]", LINE the call's line in kubectl.log and END the end a poll
# answered ("running" while it has none), so a part orders them against the calls around them.
# An image carries envoy-dispatch migrate where FAKE_MIGRATE=carries, or where the image holds one
# of FAKE_MIGRATE_IMAGE's space-separated words; else its probe refuses migrate as an unknown
# subcommand, as an older build does. Its probe lists DISPATCH_FINAL_METRICS_LOG among its
# settings unless the image holds one of FAKE_NO_FINAL_METRICS_IMAGE's space-separated words, as
# legion-envoy-v44.1.0 does not list it, and each of FAKE_BUILD_SETTINGS' space-separated names,
# the settings production's deployment sets that the build defines. A migrate Job has no end for its first
# FAKE_MIGRATE_POLLS polls (default 0), then fails where FAKE_MIGRATE_FAIL is set, its pod's
# termination message that text, or where its env sets DISPATCH_FINAL_METRICS_LOG and its image's
# probe does not list it, with `DISPATCH_FINAL_METRICS_LOG: unknown` as an older build's migrate
# step stops on it, and completes otherwise. FAKE_MIGRATE_POD_GONE models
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
  if [ -n "${FAKE_MIGRATE_FAIL:-}" ]; then
    printf '%s' "$FAKE_MIGRATE_FAIL"
  elif [ -f "$FAKE_DIR/job.$1.yaml" ] && ! image_lists_final_metrics "$(job_image "$1")" &&
    grep -q 'name: DISPATCH_FINAL_METRICS_LOG' "$FAKE_DIR/job.$1.yaml"; then
    printf '%s' 'DISPATCH_FINAL_METRICS_LOG: unknown'
  fi
}
job_line() { wc -l <"$FAKE_DIR/kubectl.log"; }
# The scratch-instance tool's Jobs (manifests/scratch-sql.yaml), each kept by its name as
# FAKE_DIR/sq.<name>.yaml from its create until a delete of it by name. scratch_args NAME: the
# Job's args, one a line. scratch-sql-calls holds "LINE ARGS..." for each create, LINE its line in
# kubectl.log, and scratch-sql-events "create|delete NAME LINE". A verb FAKE_SCRATCH_SQL_FAIL names
# fails: its container ends with exit 1 and its log gives the reason. Any other completes, create,
# FAKE_SCRATCH_CLONES_LOST=N: Cloud SQL takes each of the first N clones and leaves its instance FAILED;
# FAKE_SCRATCH_LOG_LOST: no log of a tool's Job can be read;
# clone, set and start printing the tool's instance line, its address FAKE_SCRATCH_ADDRESS or
# 10.9.8.7 and its login Secret <NAME>-login.
scratch_args() { awk '$1 == "args:" { sub(/^ *args: */, ""); print; exit }' "$FAKE_DIR/sq.$1.yaml" | jq -r '.[]'; }
scratch_failed() {
  [ ! -e "$FAKE_DIR/sq.$1.lost.yaml" ] || return 0
  [ -n "${FAKE_SCRATCH_SQL_FAIL:-}" ] && [ "$(scratch_args "$1" | head -n1)" = "$FAKE_SCRATCH_SQL_FAIL" ]
}
# cluster.sh catalog's Jobs (manifests/catalog.yaml), each kept by its name as
# FAKE_DIR/catalog.<name>.yaml from its create until a delete of it by name; catalog-events holds
# "create|delete NAME LINE". catalog_answers NAME: the Catalog answers the Job's loadgen
# catalog-fetch, as it answers the restore identity's ServiceAccount (dispatch-copy-restore) alone,
# dialled at Google's private API address, and not where FAKE_CATALOG=fail; else the Job fails.
catalog_answers() {
  local f=$FAKE_DIR/catalog.$1.yaml
  [ "${FAKE_CATALOG:-}" != fail ] && grep -qx '      serviceAccountName: dispatch-copy-restore' "$f" &&
    grep -qzF $'        - ip: 199.36.153.8\n          hostnames: [cloudbilling.googleapis.com]\n' "$f"
}
# cluster.sh recall's Jobs (manifests/recall.yaml) and the ConfigMap of each one's check, kept by
# name as FAKE_DIR/recall.<name>.yaml and FAKE_DIR/recall-cm.<name>/ (a file of each key) from their
# create until a delete of each by name; recall-events holds "create|delete job|configmap NAME
# LINE". recall_run NAME: the Job's one pod, run at its create: the container's own command, its
# mount of the ConfigMap read from that ConfigMap's directory and its /work/check from
# FAKE_DIR/recall-work.<name>, in an env of the container's env alone and the fake's own (FAKE_DIR,
# FAKE_RECALL_FILL_POLLS, and FAKE_FAST_SLEEP 30, so the readiness wait's naps move only the fake's
# clock), each secretKeyRef read from
# FAKE_DIR/secret.<name>.json (the test's login Secrets). Its output is the pod's log
# (FAKE_DIR/recall.<name>.log) and FAKE_DIR/recall.<name>.end holds "EXIT STARTED ENDED". A
# secretKeyRef of a Secret the fake holds no file of, or a ConfigMap not made, leaves the pod
# unstarted (EXIT "unstarted"), as the kubelet leaves it, until the Job's deadline fails the Job. A
# pod that runs a test binary from /work/check waits (EXIT "waiting") until an exec into it has made
# /work/check/ready, and runs then; FAKE_DIR/recall.<name>.created holds the clock at its create
# (FAKE_DIR/clock where the part keeps one), and the Job's deadline on that clock fails a pod still
# waiting. A cp into the pod with FAKE_RECALL_CP_FAIL set fails.
recall_run() {
  local name=$1 job script mount cm dir work=$FAKE_DIR/recall-work.$1 started ended code=0 n v s k
  local -a envs=()
  job=$(python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))' <"$FAKE_DIR/recall.$name.yaml") || return 1
  script=$(jq -er '.spec.template.spec.containers[0].command | select(.[0:2] == ["/bin/sh", "-c"]) | .[2]' <<<"$job") || return 1
  mount=$(jq -er '.spec.template.spec.containers[0].volumeMounts[] | select(.name == "command") | .mountPath' <<<"$job") || return 1
  cm=$(jq -er '.spec.template.spec.volumes[] | select(.name == "command") | .configMap.name' <<<"$job") || return 1
  dir=$FAKE_DIR/recall-cm.$cm
  while IFS=$'\x1f' read -r n v s k; do
    if [ -n "$s" ]; then
      [ -f "$FAKE_DIR/secret.$s.json" ] || { printf 'unstarted - -\n' >"$FAKE_DIR/recall.$name.end"; return 0; }
      v=$(jq -r --arg k "$k" '.[$k]' "$FAKE_DIR/secret.$s.json")
    fi
    envs+=("$n=$v")
  done < <(jq -r '.spec.template.spec.containers[0].env[] | "\(.name)\u001f\(.value // "")\u001f\(.valueFrom.secretKeyRef.name // "")\u001f\(.valueFrom.secretKeyRef.key // "")"' <<<"$job")
  [ -d "$dir" ] || { printf 'unstarted - -\n' >"$FAKE_DIR/recall.$name.end"; return 0; }
  mkdir -p "$work"
  if [[ $script == *"exec /work/check/recall.test "* ]] && [ ! -e "$work/ready" ]; then
    printf 'waiting - -\n' >"$FAKE_DIR/recall.$name.end"
    return 0
  fi
  script=${script//"$mount"/"$dir"}
  started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  env -i PATH="$PATH" HOME=/tmp FAKE_DIR="$FAKE_DIR" FAKE_FAST_SLEEP=30 FAKE_RECALL_FILL_POLLS="${FAKE_RECALL_FILL_POLLS:-0}" "${envs[@]}" \
    /bin/sh -c "${script//\/work\/check/$work}" >"$FAKE_DIR/recall.$name.log" 2>&1 || code=$?
  ended=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  printf '%s %s %s\n' "$code" "$started" "$ended" >"$FAKE_DIR/recall.$name.end"
}
recall_end() { read -r code started ended <"$FAKE_DIR/recall.$1.end"; }
fake_clock() { cat -- "$FAKE_DIR/clock" 2>/dev/null || date +%s; }
case $verb in
  get)
    case "$*" in
      *" get job catalog-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/catalog.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        if catalog_answers "$name"; then end=Complete; else end=Failed; fi
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n}, status: {conditions: [{type: $e, status: "True"}]}}'
        ;;
      # A recall Job's end: Complete where its command exited 0, Failed where it exited otherwise
      # (its one pod failed, backoffLimit 0), and Failed at its deadline where its pod never started
      # or still waits for its binary then; none while it waits before its deadline.
      *" get job recall-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/recall.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        recall_end "$name"
        case $code in
          unstarted) end=Failed reason=DeadlineExceeded ;;
          waiting)
            end="" reason=DeadlineExceeded
            (($(fake_clock) < $(cat "$FAKE_DIR/recall.$name.created") + $(awk '$1 == "activeDeadlineSeconds:" { print $2; exit }' "$FAKE_DIR/recall.$name.yaml"))) || end=Failed
            ;;
          0) end=Complete reason="" ;;
          *) end=Failed reason=BackoffLimitExceeded ;;
        esac
        jq -n --arg n "$name" --arg e "$end" --arg r "$reason" '{metadata: {name: $n},
          status: (if $e == "" then {} else {conditions: [{type: $e, status: "True"} + (if $r == "" then {} else {reason: $r} end)]} end)}'
        ;;
      *" get job scratch-sql-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/sq.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        if scratch_failed "$name"; then end=Failed; else end=Complete; fi
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n}, status: {conditions: [{type: $e, status: "True"}]}}'
        ;;
      # FAKE_POD_WATCH_FAIL: the watch exits at once; FAKE_POD_WATCH_ERROR: it sends an ERROR event.
      *" get --raw /api/v1/namespaces/"*"/pods?watch=1&"*)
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
        fi
        printf 'poll %s %s %s\n' "$name" "$(job_line)" "$end" >>"$FAKE_DIR/job-events.log"
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n},
          status: (if $e == "running" then {active: 1} else {conditions: [{type: $e, status: "True"}]} end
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
      *"get deployment dispatch-listener -o jsonpath="*ENVOY_DISPATCH_PRINCIPAL*)
        awk '$1 == "-" && $2 == "name:" && $3 == "ENVOY_DISPATCH_PRINCIPAL" { getline; print $2; exit }' "$FAKE_DIR/applied.yaml"
        ;;
      *"configmap dispatch-loadtest-lock"*)
        [ ! -f "$lockf" ] || print_json_file "$lockf"
        ;;
      # sign_in_issuer_place's read of Service stub-identity's cluster IP: FAKE_STUB_IDENTITY_IP, or
      # 10.96.0.77.
      *"get service stub-identity -o jsonpath={.spec.clusterIP}") printf '%s' "${FAKE_STUB_IDENTITY_IP-10.96.0.77}" ;;
      # file_store_place's read of Service storage's cluster IP: 10.96.0.78.
      *"get service storage -o jsonpath={.spec.clusterIP}") printf '10.96.0.78' ;;
      # runner_ended's read of the runner pod: FAKE_RUNNER_ENDED, or a pod that runs.
      # A Dispatch pod by its name, from the listing: none where its Deployment was last scaled to 0.
      *" get pod "*" --ignore-not-found -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "pod") { print $(i + 1); exit } }' <<<"$*")
        item=$(jq -c --arg n "$name" '.items[] | select(.metadata.name == $n)' "$FAKE_DIR/pods.role.dispatch.json")
        [ -n "$item" ] || exit 0
        name=$(jq -r '.metadata.labels["dispatch-loadtest/deployment"] // "dispatch"' <<<"$item")
        [[ $(grep -oE "scale deployment $name --replicas [0-9]+" "$FAKE_DIR/kubectl.log" | tail -n1) == *" 0" ]] || printf '%s\n' "$item"
        ;;
      *"get pod "*"-o jsonpath={.status.phase} {.status.containerStatuses[*].state.terminated.reason}") printf '%s' "${FAKE_RUNNER_ENDED-Running }" ;;
      # stub_embed_place's read of Service stub-embed's cluster IP: 10.96.0.79.
      *"stub-embed -o jsonpath={.spec.clusterIP}") printf '10.96.0.79' ;;
      # copy_load_state's read of Service postgres's run label: FAKE_PG_SERVICE_RUN, or the lock's
      # run, as up labels the Service it applies.
      *"get service postgres -o jsonpath={.metadata.labels.dispatch-loadtest/run}")
        if [ -n "${FAKE_PG_SERVICE_RUN+set}" ]; then
          printf '%s' "$FAKE_PG_SERVICE_RUN"
        elif [ -f "$FAKE_DIR/lock.json" ]; then
          jq -j '.data.run // ""' "$FAKE_DIR/lock.json"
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
        if [[ $sel == job-name=scratch-sql-* ]]; then
          name=${sel#job-name=} code=0
          ! scratch_failed "$name" || code=1
          jq -n --arg n "$name-p4k2x" --argjson c "$code" '{items: [{metadata: {name: $n},
            status: {phase: (if $c == 0 then "Succeeded" else "Failed" end), containerStatuses: [{name: "scratch-sql", state: {terminated: {exitCode: $c}}}]}}]}'
          exit 0
        fi
        if [[ $sel == job-name=recall-* ]]; then
          name=${sel#job-name=}
          recall_end "$name"
          if [ "$code" = unstarted ]; then
            jq -n --arg n "$name-r8m2c" '{items: [{metadata: {name: $n},
              status: {phase: "Pending", containerStatuses: [{name: "recall", state: {waiting: {reason: "CreateContainerConfigError"}}}]}}]}'
          elif [ "$code" = waiting ]; then
            jq -n --arg n "$name-r8m2c" '{items: [{metadata: {name: $n},
              status: {phase: "Running", containerStatuses: [{name: "recall", state: {running: {startedAt: "2026-12-23T01:00:00Z"}}}]}}]}'
          else
            jq -n --arg n "$name-r8m2c" --argjson c "$code" --arg s "$started" --arg e "$ended" '{items: [{metadata: {name: $n},
              status: {phase: (if $c == 0 then "Succeeded" else "Failed" end),
                containerStatuses: [{name: "recall", state: {terminated: {exitCode: $c, reason: (if $c == 0 then "Completed" else "Error" end),
                  startedAt: $s, finishedAt: $e}}}]}}]}'
          fi
          exit 0
        fi
        # A migrate Job's pod, its container ended with FAKE_MIGRATE_FAIL's text as its termination
        # message.
        if [[ $sel == job-name=migrate-* ]]; then
          name=${sel#job-name=}
          if [ -z "${FAKE_MIGRATE_POD_GONE:-}" ]; then
            jq -n --arg n "$name-x2b7q" --arg m "$(migrate_fail_text "$name")" '{items: [{metadata: {name: $n},
              status: {phase: "Failed", containerStatuses: [{name: "envoy-dispatch", state: {terminated: {exitCode: 1, message: $m}}}]}}]}'
          elif migrate_ended "$name"; then
            echo '{"items": []}'
          else
            jq -n --arg n "$name-x2b7q" --arg m "$(migrate_fail_text "$name")" '{items: [{metadata: {name: $n},
              status: {phase: "Running", containerStatuses: [{name: "envoy-dispatch", state: {waiting: {reason: "CrashLoopBackOff"}},
                lastState: {terminated: {exitCode: 1, message: $m}}}]}}]}'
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
        api=""
        [[ $sel != *dispatch-loadtest/api=true* ]] || api=true
        [[ $sel != *dispatch-loadtest/api=false* ]] || api=false
        jq --arg d "$deployment" --arg n "$replicas" --arg api "$api" '
          .metadata.resourceVersion = "" |
          (if $api == "" then . else .items |= map(select(.metadata.labels["dispatch-loadtest/api"] == $api)) end) |
          if $d == "" then . else
            .items |= map(select(.metadata.labels["dispatch-loadtest/deployment"] == $d and $n != "0"))
          end' "$file"
        ;;
      # up's wait for the hub's claims (hub_claims_wait): the claim the StatefulSet makes for each
      # pod FAKE_HUB_PVCS names (space-separated; unset, every hub pod; empty, none), named as
      # Kubernetes names it: the applied StatefulSet's claim template, then the pod's name, which
      # carries the run's prefix.
      *" get pvc -l "*" -o name")
        applied=$FAKE_DIR/applied.yaml
        [ -z "$fake_p" ] || applied=$FAKE_DIR/named.yaml
        claim=$(awk -v set="${fake_p}nats" '/^---/ { name = ""; claims = 0 } /^  name: / { name = $2 } /volumeClaimTemplates:/ { claims = 1 }
          claims && name == set && $1 == "name:" { print $2; exit }' "$applied")
        for p in ${FAKE_HUB_PVCS-nats-0 nats-1 nats-2}; do echo "persistentvolumeclaim/$claim-$fake_p$p"; done
        ;;
      # The drive's and the restore's pods while their Jobs last (the fake create below writes
      # each, its delete removes it).
      *"-o name"*)
        # FAKE_LINGER_LABELS: a file of one pod's labels, one key=value a line. A listing whose every
        # selector, as cluster.sh sent it with the run's prefix, the pod carries answers it twice, as a
        # server that is still ending is, then not.
        if [ -n "${FAKE_LINGER_LABELS:-}" ]; then
          for ((a = 0; a < ${#sent[@]}; a++)); do [ "${sent[a]}" != -l ] || sel=${sent[a + 1]}; done
          if ! tr , '\n' <<<"$sel" | grep -vqxFf "$FAKE_LINGER_LABELS"; then
            echo x >>"$FAKE_LINGER_LABELS.listed"
            (($(wc -l <"$FAKE_LINGER_LABELS.listed") > 2)) || echo pod/lingering
          fi
          exit 0
        fi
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
    read_input
    if grep -q dispatch-loadtest-lock <<<"$input"; then
      if [ -f "$lockf" ]; then
        echo 'Error from server (AlreadyExists): configmaps "dispatch-loadtest-lock" already exists' >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$lockf"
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
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: scratch-sql$' <<<"$input"; then
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      printf '%s\n' "$input" >"$FAKE_DIR/sq.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/scratch-sql.yaml"
      printf '%s %s\n' "$(job_line)" "$(scratch_args "$name" | paste -sd' ')" >>"$FAKE_DIR/scratch-sql-calls"
      if [ "$(scratch_args "$name" | head -n1)" = clone ] && (($(grep -c '^[0-9]* clone ' "$FAKE_DIR/scratch-sql-calls") <= ${FAKE_SCRATCH_CLONES_LOST:-0})); then
        : >"$FAKE_DIR/sq.$name.lost.yaml"
      fi
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/scratch-sql-events"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: catalog$' <<<"$input"; then
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      printf '%s\n' "$input" >"$FAKE_DIR/catalog.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/catalog-events"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: recall$' <<<"$input"; then
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      printf '%s\n' "$input" >"$FAKE_DIR/recall.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      printf 'create job %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/recall-events"
      fake_clock >"$FAKE_DIR/recall.$name.created"
      recall_run "$name" || { echo "fake kubectl create: the recall Job $name holds no command, mount or ConfigMap the fake reads" >&2; exit 1; }
    elif jq -e '.kind == "ConfigMap" and .metadata.labels["dispatch-loadtest/role"] == "recall"' <<<"$input" >/dev/null 2>&1; then
      name=$(jq -r .metadata.name <<<"$input")
      mkdir -p "$FAKE_DIR/recall-cm.$name"
      while IFS= read -r key; do
        jq -j --arg k "$key" '.data[$k]' <<<"$input" >"$FAKE_DIR/recall-cm.$name/$key"
      done < <(jq -r '.data | keys[]' <<<"$input")
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      printf 'create configmap %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/recall-events"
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
      rm -f "$FAKE_DIR/job.$name.polls"
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      [ "$name" != migrate-dispatch ] || : >"$FAKE_DIR/seed-migrated"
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
    read_input
    if [ -n "${FAKE_APPLY_FAIL:-}" ] && [[ $input == "# $FAKE_APPLY_FAIL:"* ]] && [ -s "$FAKE_DIR/apply-errors" ]; then
      head -n1 "$FAKE_DIR/apply-errors" >&2
      sed -i 1d "$FAKE_DIR/apply-errors"
      exit 1
    fi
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
    printf '%s\n' "$objects" >>"$FAKE_DIR/applies-ok.log"
    ;;
  delete)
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
        rm -f "$FAKE_DIR/job.$name.yaml" "$FAKE_DIR/job.$name.polls"
        printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      fi
      exit 0
    fi
    if [[ " $* " == *" delete job scratch-sql-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      rm -f "$FAKE_DIR/sq.$name.yaml"
      printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/scratch-sql-events"
      exit 0
    fi
    if [[ " $* " == *" delete job catalog-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      rm -f "$FAKE_DIR/catalog.$name.yaml"
      printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/catalog-events"
      exit 0
    fi
    if [[ " $* " =~ \ delete\ (job|configmap)\ (recall-[^ ]+)\  ]]; then
      kind=${BASH_REMATCH[1]} name=${BASH_REMATCH[2]}
      if [ "$kind" = job ]; then rm -rf "$FAKE_DIR/recall.$name".* "$FAKE_DIR/recall-work.$name"; else rm -rf "$FAKE_DIR/recall-cm.$name"; fi
      printf 'delete %s %s %s\n' "$kind" "$name" "$(job_line)" >>"$FAKE_DIR/recall-events"
      exit 0
    fi
    # The drive's Job, by the run's and the role's labels: its pod goes with it, and drive-job.log
    # holds "delete LINE" as it holds the create.
    if [[ $sel == *,dispatch-loadtest/role=drive ]]; then
      rm -f "$FAKE_DIR/pods.role.drive.json"
      printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/drive-job.log"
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
    # FAKE_KILL_REPLACES=NAME: a pod deleted by name is replaced in every listing after it by the
    # pod NAME, running and as ready as it was, as its Deployment replaces it.
    if [ -n "${FAKE_KILL_REPLACES:-}" ] && [ -z "$sel" ] && [[ " $* " == *" delete pod "* ]]; then
      pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "pod") { print $(i + 1); exit } }' <<<"$*")
      for f in "$FAKE_DIR"/pods.json "$FAKE_DIR"/pods.role.*.json; do
        jq --arg p "$pod" --arg n "$FAKE_KILL_REPLACES" '.items |= map(if .metadata.name == $p then .metadata.name = $n else . end)' "$f" >"$f.new" && mv -- "$f.new" "$f"
      done
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=dispatch ]]; then
      printf 'delete-dispatch %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/dispatch-delete.log"
      exit 0
    fi
    run=${sel#dispatch-loadtest/run=}
    run=${run%%,*}
    if [ -f "$lockf" ] && [ "$(jq -r .data.run "$lockf")" = "$run" ]; then
      rm -f "$lockf"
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
    # stub_embed_resolves asks each Dispatch pod where its embedder's host leads: FAKE_EMBED_RESOLVES,
    # or the Service stub-embed's address.
    if [[ " $* " == *" -c envoy-dispatch "*"getent hosts"* ]]; then
      printf '%s   the-embedder\n' "${FAKE_EMBED_RESOLVES-10.96.0.79}"
      exit 0
    fi
    recall_re=' exec (recall-[0-9a-f]+)-r8m2c -c recall '
    if [[ " $* " =~ $recall_re ]]; then
      name=${BASH_REMATCH[1]}
      if [ ! -f "$FAKE_DIR/recall.$name.yaml" ]; then
        echo "Error from server (NotFound): pods \"$name-r8m2c\" not found" >&2
        exit 1
      fi
      "${cmd[@]//\/work\/check/$FAKE_DIR/recall-work.$name}" || exit $?
      recall_end "$name"
      [ "$code" != waiting ] || [ ! -e "$FAKE_DIR/recall-work.$name/ready" ] || recall_run "$name"
      exit 0
    fi
    if [ "${cmd[0]:-}" = /work/loadgen ] && [ "${cmd[1]:-}" = phase-probe ]; then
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
        "sh -c while :; do"*)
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
    # The restore's pod, restore-q8x4m. On the copy's Postgres pod the one exec is loadgen restore
    # with the copy's DSN on its standard input: the fake records the command (restore-runs) and that
    # input (restore-stdin) in place of loadgen. FAKE_RESTORE=refuse answers as loadgen refuses a
    # changed part, naming it; otherwise it records the source as loadgen does (restore-source, which
    # the fake psql reads), its snapshot FAKE_RESTORE_SNAPSHOT or 2026-12-19T03:00:00.123456Z and its
    # restore's start 2026-12-19T10:00:00Z. A script that gives psql its login (pq), the restore of a
    # database outside the pod and the SQL pod's, runs here as that pod runs it, with each /work of
    # its arguments mapped to FAKE_DIR/restore/work, its loadgen the run's fake one and its psql the
    # fake below.
    restore_re=' exec (-i )?(restore-[a-z0-9]+) -c '
    if [[ " $* " =~ $restore_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.restore.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      if [[ $c == *"pq() {"* ]]; then
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/restore-runs"
        mkdir -p "$FAKE_DIR/restore/work"
        "${cmd[@]//\/work/$FAKE_DIR/restore/work}"
        exit $?
      fi
      # The seed's carrier's reads and moves in /work/seed, run there as the pod runs them;
      # FAKE_SEED_EXEC_FAIL answers each as a kube identity that may not exec into the pod.
      if [[ " ${cmd[*]} " == *" /work/seed"* ]]; then
        if [ -n "${FAKE_SEED_EXEC_FAIL:-}" ]; then
          echo "Error from server (Forbidden): pods \"${BASH_REMATCH[2]}\" is forbidden: User \"system:serviceaccount:builds:issue\" cannot create resource \"pods/exec\" in API group \"\"" >&2
          exit 1
        fi
        mkdir -p "$FAKE_DIR/restore/work"
        "${cmd[@]//\/work/$FAKE_DIR/restore/work}"
        exit $?
      fi
      printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/restore-runs"
      cat >"$FAKE_DIR/restore-stdin"
      if [ "${FAKE_RESTORE:-}" = refuse ]; then
        echo 'restore: part masked-post-data.sql: sha256 1111 differs from the manifest'"'"'s 2222; nothing was loaded' >&2
        exit 1
      fi
      jq -cn --arg s "${FAKE_RESTORE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" --arg p "${cmd[5]:-}" \
        '{kind: "dump", snapshot_time: $s, build_started_at: "2026-12-19T10:00:00Z", dump_prefix: $p, manifest_sha256: "abcd", release_last_migration: "20261217112819"}' >"$FAKE_DIR/restore-source"
      echo "restore: restored the dump; the copy's source: $(cat "$FAKE_DIR/restore-source")"
      exit 0
    fi
    if [ -n "${FAKE_REAL_LOADGEN:-}" ] && [ "$ctr" = runner ]; then
      case $c in
        "/work/loadgen prewarm-rate "* | "/work/loadgen prewarm-report "* | "/work/loadgen job-files "* | 'sh -c cd "/work/steps/'* | \
          "tar -C /work/steps/"* | "cat /work/steps/"*)
          case $c in
            "/work/loadgen prewarm-"*) printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs" ;;
            'sh -c cd '*) printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs" ;;
            "/work/loadgen job-files "*)
              if [ -n "${FAKE_HANDOVER_FAIL:-}" ]; then
                echo 'error: unable to upgrade connection: container not found ("runner")' >&2
                exit 1
              fi
              ;;
          esac
          "${cmd[@]//\/work/$FAKE_DIR/runner/work}"
          exit $?
          ;;
      esac
    fi
    case $c in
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
      # FAKE_SERVED_FAILED_PUBLISHES failed publishes for the Legion daemons', which also answer
      # FAKE_SERVED_PUBLISHED published ones from their second read on; a host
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
          --argjson ab "${FAKE_SERVED_ABANDONED:-0}" --argjson fp "${FAKE_SERVED_FAILED_PUBLISHES:-0}" --argjson pb "${FAKE_SERVED_PUBLISHED:-0}" --argjson none "$no_abandoned" \
          '[$keys | split(" ")[] | {(.): ({alive: true, answered: (10 * $n), refused: (if . == "file_store" then $r * $n else 0 end),
            abandoned: (if . == "chat" then $ab * $n else 0 end), failed_publishes: (if . == "legion" then $fp * $n else 0 end)}
            | if $none then del(.abandoned) else . end)}] | add | if .legion and $pb > 0 and $n > 1 then .legion.published = $pb * ($n - 1) else . end'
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
      "cat /work/copy/copy.json") jq -cn --argjson m "${FAKE_COPY_MULTIPLE:-10}" --arg k "${FAKE_COPY_SOURCE:-dump}" '{schema: 1, multiple: $m, source: {kind: $k}}' ;;
      "cat /work/copy/copy-fills.json")
        [ "${FAKE_COPY_FILLS:-}" != missing ] || exit 1
        jq -cn --arg id "$(jq -r .data.run "$lockf")" --arg bad "${FAKE_COPY_FILLS:-}" '
          {copy_id: $id, fill: "search_items", expected: {issue: 12, document: 24, comment: 36, ask: 48, message: 60}}
          | .actual = .expected
          | if $bad == "mismatch" then .actual.issue = 11
            elif $bad == "kind-missing" then del(.actual.message) else . end'
        ;;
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
      # A prewarm step's poll of a fresh connection to the copy's database (# prewarm-ready), which
      # prints the time the first one was accepted; each poll's script goes into prewarm-runs.
      *"# prewarm-ready"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        date -u +%Y-%m-%dT%H:%M:%S.%3NZ
        ;;
      # A prewarm step's poll from the restart's request (# prewarm-accepting), which prints the time
      # the instance accepted a fresh connection again after refusing one: 7 s after the poll
      # started; each poll's script goes into prewarm-runs.
      *"# prewarm-accepting"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        date -u -d '+7 seconds' +%Y-%m-%dT%H:%M:%S.%3NZ
        ;;
      # loadgen hnsw-count on the DSN the runner composes, each call's script into hnsw-runs. With
      # FAKE_HNSW=refuse a count with -compare refuses, naming the index, as loadgen does one whose
      # bytes or distinct indexed values at the multiple are below 0.9 times the multiples' ratio
      # times its count at multiple 1; with FAKE_HNSW=fail-m1 the count at multiple 1 fails. The
      # count at multiple 1, prepare's on its 1x clone beside the copy's multiply, holds until the
      # copy's last step has started (copy-rank-copy in runner-starts, at most 30 s), as a graph
      # build at multiple 1 can outlast the multiply, so a count at ten times before the join comes
      # first. A count writes its -out file in the runner: embeddings' graph, the largest, and two
      # meaning graphs, meaning_vectors_p1_hnsw the larger, each at the multiple's times its bytes.
      *"/work/loadgen hnsw-count "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/hnsw-runs"
        if [[ $c == *" -multiple 1 "* ]]; then
          for _ in $(seq 300); do
            ! grep -q '^copy-rank-copy ' "$FAKE_DIR/runner-starts" 2>/dev/null || break
            read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
          done
          if [ "${FAKE_HNSW:-}" = fail-m1 ]; then
            echo 'loadgen hnsw-count: reading meaning_vectors_p0_hnsw: canceling statement due to statement timeout' >&2
            exit 1
          fi
        fi
        if [ "${FAKE_HNSW:-}" = refuse ] && [[ $c == *" -compare "* ]]; then
          echo 'loadgen hnsw-count: index meaning_vectors_p0_hnsw holds 81234567 bytes at multiple 12, below 0.9 x 12 times its 9000000 bytes at multiple 1' >&2
          exit 1
        fi
        hnsw_out=${c##* -out }
        hnsw_out=${hnsw_out%%[[:space:]]*}
        hnsw_m=${c##* -multiple }
        hnsw_m=${hnsw_m%%[[:space:]]*}
        mkdir -p "$FAKE_DIR/runner${hnsw_out%/*}"
        jq -n --argjson m "$hnsw_m" '{multiple: $m, database: "dispatch", indexes: [
          {name: "public.embeddings_embedding_hnsw_idx", table: "public.embeddings", meaning: false, bytes: (90000000 * $m)},
          {name: "public.meaning_vectors_p0_hnsw", table: "public.meaning_vectors_p0", meaning: true, bytes: (9000000 * $m)},
          {name: "public.meaning_vectors_p1_hnsw", table: "public.meaning_vectors_p1", meaning: true, bytes: (12000000 * $m)}]}' >"$FAKE_DIR/runner$hnsw_out"
        echo 'loadgen hnsw-count: 3 HNSW indexes of embeddings and of meaning_vectors partitions counted'
        ;;
      "/work/loadgen prewarm-report "*) printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs" ;;
      # loadgen prewarm-rate of a step's prewarm-log.txt, each call into prewarm-runs; it writes its
      # -out file, its passes' read bytes 4 GB, its last pass line at 10:20 and its rate 2 MB/s, and
      # with FAKE_PREWARM_RATE_NONE exits 1, as loadgen does when no pass ended.
      "/work/loadgen prewarm-rate "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        graph_out=${c##* -out }
        mkdir -p "$FAKE_DIR/runner${graph_out%/*}"
        if [ -n "${FAKE_PREWARM_RATE_NONE:-}" ]; then
          printf '{"passes": []}\n' >"$FAKE_DIR/runner$graph_out"
          exit 1
        fi
        printf '{"form": "pass-end", "passes": [{"partitions": 2}], "totals": {"read_bytes": 4000000000}, "first_pass_start": "2026-12-22T10:00:01Z", "last_pass_end": "2026-12-22T10:20:00Z", "rate_bytes_per_s": 2000000}\n' >"$FAKE_DIR/runner$graph_out"
        ;;
      "cat /work/steps/"*"/prewarm-rate"*.json) cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      # The campaign's answer to a run's ask for the index swap, where the part wrote one.
      "cat /work/steps/swap-index/answer") cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      # Which step runs, written as each replay-mix step starts (steps-current keeps each): where
      # FAKE_YIELD_AT_CURRENT names that step, the campaign's yield of it follows at once.
      'sh -c printf "%s\n" "$1" >/work/steps/current sh '*)
        mkdir -p "$FAKE_DIR/runner/work/steps/${cmd[4]}"
        printf '%s\n' "${cmd[4]}" | tee "$FAKE_DIR/runner/work/steps/current" >>"$FAKE_DIR/steps-current"
        [ "${FAKE_YIELD_AT_CURRENT:-}" != "${cmd[4]}" ] || : >"$FAKE_DIR/runner/work/steps/${cmd[4]}/yield"
        ;;
      # The issue pod's answer to calibrate's pause: once the runner holds the pause file and no
      # profile.json, the next look for one finds the next of FAKE_CALIBRATE_PROFILE's space-separated
      # files there, as the issue pod copies it in, each a line of calibrate-handed; with none left, no
      # profile ever comes.
      "test -e /work/steps/calibrate/profile.json")
        if [ ! -e "$FAKE_DIR/runner${cmd[2]}" ] && [ -e "$FAKE_DIR/runner/work/steps/calibrate/paused" ]; then
          read -r -a cal_files <<<"${FAKE_CALIBRATE_PROFILE:-}"
          cal_n=0
          [ ! -f "$FAKE_DIR/calibrate-handed" ] || cal_n=$(wc -l <"$FAKE_DIR/calibrate-handed")
          if ((cal_n < ${#cal_files[@]})); then
            cp -- "${cal_files[cal_n]}" "$FAKE_DIR/runner${cmd[2]}"
            printf '%s\n' "${cal_files[cal_n]}" >>"$FAKE_DIR/calibrate-handed"
          fi
        fi
        [ -e "$FAKE_DIR/runner${cmd[2]}" ] || exit 1
        ;;
      "mv -- /work/steps/calibrate/"*) mv -- "$FAKE_DIR/runner${cmd[2]}" "$FAKE_DIR/runner${cmd[3]}" ;;
      "cat /work/steps/calibrate/"*) cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      # The yield file of a step past 60 minutes, and a stale window-end file removed before it runs.
      "test -e /work/steps/"*) [ -e "$FAKE_DIR/runner${cmd[2]}" ] || exit 1 ;;
      "rm -f -- /work/steps/"*) rm -f -- "$FAKE_DIR/runner${cmd[3]}" ;;
      # loadgen graph-walkable run in the exec (graph_walkable_script's script), as
      # graph_walkable_fake answers it; one started as a runner job is the start's, below.
      "sh -c # graph-walkable"*)
        graph_walkable_fake "$c"
        exit $?
        ;;
      # loadgen connection-memory-states' one count at the start of the measured step's drain, where
      # FAKE_SESSIONS has the server answer it.
      "sh -c # connection-memory-states"*)
        [ -n "${FAKE_SESSIONS:-}" ] || { echo 'loadgen connection-memory-states: connect: connection refused' >&2; exit 1; }
        echo '{"huge_pages":{"status":"off"},"states":[{"name":"drain","counts":[{"at":"2026-10-28T10:01:05Z","pools":{"dispatch-leases":[{"pid":12,"backend_start":"2026-10-28T09:20:00Z"}],"shared":[{"pid":11,"backend_start":"2026-10-28T09:20:00Z"}]}}]}]}'
        ;;
      "sh -c # server-speed"*)
        echo '{"at":["2026-10-28T12:00:00Z"],"seconds":[1.0114,0.998,1.25]}' | tee "$FAKE_DIR/runner/work/steps/shape/server-speed.json"
        ;;
      # loadgen server-network on the instance's own database.
      "sh -c # server-network"*)
        [ -z "${FAKE_NETWORK_FAIL:-}" ] || { echo 'loadgen server-network: take the instance rows: connection refused' >&2; exit 1; }
        echo '{"at":"2026-10-28T12:00:00Z","seconds":60,"conns":32,"bytes_per_s":4000000000}' | tee "$FAKE_DIR/runner/work/steps/shape/network-limit.json"
        ;;
      # The runner's own script runs here, so that the fake loadgen gets the login that the script composes.
      "sh -c # server-round-trip"*)
        "${cmd[@]//\/work/$FAKE_DIR/runner/work}"
        exit $?
        ;;
      # loadgen neighbour-seed on the DSN the runner composes, each call's script into neighbour-runs.
      *"/work/loadgen neighbour-seed "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/neighbour-runs"
        echo 'loadgen neighbour-seed: made loadtest_neighbour_broker and loadtest_neighbour_daemons'
        ;;
      # loadgen neighbour-drive's line once its schedule starts, which the replay waits for, and the
      # time in it that both warm-ups count from. FAKE_DRIVING_SAMPLED names the roles whose first sample
      # it comes after, so that a run on a busy machine does not end before its sampler wrote a line.
      "grep -qF neighbour-drive: driving"*)
        for sampled in ${FAKE_DRIVING_SAMPLED:-}; do
          while [ -d "$FAKE_DIR" ] && ! grep -qsF "\"role\":\"$sampled\"" "$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$lockf")/cgroup.jsonl"; do
            read -r -t 0.1 || :
          done <>"$FAKE_DIR/sample-hold"
        done
        ;;
      "sed -n s/.*neighbour-drive: driving .*"*) printf '%s\n' "${FAKE_DRIVING_FROM-$(date -u -d "@$(fake_clock)" +%Y-%m-%dT%H:%M:%S.123456789Z)}" | tee "$FAKE_DIR/driving-from" ;;
      "cat /work/copy/copy.json") jq -cn --argjson m "${FAKE_COPY_MULTIPLE:-10}" '{schema: 1, copy_id: "copy-20261219T030000Z", multiple: $m}' ;;
      "cat /work/copy/hnsw-m10.json") cat -- "$FAKE_DIR/runner/work/copy/hnsw-m10.json" ;;
      # shape's read of the measured replay's search p95 of its request lines, FAKE_SEARCH_P95 or 0.8 s.
      "cat /work/steps/shape/judge-input.json") jq -cn --argjson p "${FAKE_SEARCH_P95:-0.8}" '{request_line_p95: {search: $p}}' ;;
      # A replay's meta.json in the runner, where loadgen run writes its window as it opens: the fake
      # runner's file, or cat's failure where it holds none.
      "cat /work/steps/"*"/meta.json") cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      "test -s /work/copy/hnsw-m1.json") [ -z "${FAKE_HNSW_M1_MISSING:-}" ] || exit 1 ;;
      # prepare's loadgen job-files of the copy's step directory: the call's arguments into
      # job-files-runs and one framed line.
      'sh -c cd /work/copy '*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs"
        printf 'loadtest-file %s prepare.json begin 0 %s 0\nloadtest-file %s prepare.json end\n' \
          "${cmd[4]:-run}" "$(printf '' | sha256sum | cut -d' ' -f1)" "${cmd[4]:-run}"
        ;;
      # The copy target guard (copy_guard): the runner's sh composes the DSN of DSN_DBNAME and runs
      # loadgen copy -check-target. The fake answers it in place of loadgen. FAKE_GUARD=broker
      # refuses the guard on dispatch, FAKE_RANK_GUARD=broker the one on the ranking copy
      # (DSN_DBNAME=dispatch_rank), naming broker as the guard refuses a database that still holds
      # it; FAKE_GUARD=other-instance refuses the guard that is given an Auth Proxy, as one that reaches
      # another server; any other value passes. Each call is recorded so a part sees it ran.
      *"copy -check-target"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/guard-runs"
        guard_kind=${FAKE_GUARD:-pass}
        [[ $c != *DSN_DBNAME=dispatch_rank* ]] || guard_kind=${FAKE_RANK_GUARD:-pass}
        if [ "$guard_kind" = other-instance ] && [[ $c == *" -proxy-address "* ]]; then
          echo 'loadgen copy: 10.9.8.7:5432 is a server started 2026-12-22T09:00:00.123456Z and the Auth Proxy at 127.0.0.1:5432 reaches one started 2026-12-22T08:00:00.654321Z' >&2
          exit 1
        fi
        if [ "$guard_kind" = broker ]; then
          echo 'loadgen copy: refusing Cloud SQL clone: database "broker" still exists (INFRA-7289 deletes every database but dispatch and the system ones before the copy)' >&2
          exit 1
        fi
        exit 0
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
      # The counts of the copy's vectors: the first prints the host and deployment that made them,
      # FAKE_COPY_VECTORS, or nothing for a copy with none.
      *"/work/loadgen copy-vectors "*)
        printf '%s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "${c##*copy-vectors }" >>"$FAKE_DIR/copy-vectors-runs"
        if [[ $c == *"-phase before"* ]]; then
          f=${c##*-step }
          f=$FAKE_DIR/runner${f%% *}
          mkdir -p "$f" && printf '{}\n' >"$f/vectors-before.json"
          [ -z "${FAKE_COPY_VECTORS:-}" ] || printf '%s\n' "$FAKE_COPY_VECTORS"
        fi
        ;;
      "cat /work/steps/"*"/roster-sessions.json") cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      "cat /work/steps/"*"/summary.json")
        printf '{"mix":{"session_traffic":{"writes":{"registered_sender":17,"added_sender":0,"unknown_sender":0,"daemon_writes":3,"unregistered_addressee":0}}}}\n'
        ;;
      *"/work/loadgen attribution-passes "*)
        printf '%s\n' "${c##*attribution-passes }" >>"$FAKE_DIR/attribution-passes-runs"
        ;;
      'sh -c umask 077; IFS= read -r token'*)
        IFS= read -r service
        [ -n "$service" ] || exit 1
        ;;
      # cluster.sh copy step 2: the clone's ranking through dispatch-rank. The runner reads the
      # ranking copy's DSN on standard input and runs loadgen copy -rank -rank-side clone, then
      # touches the step dir's marker so copy --resume skips it; the fake records the call and the
      # marker without running loadgen.
      *"copy -rank -rank-side clone"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/rank-clone-runs"
        : >"$FAKE_DIR/rank-clone-done"
        exit 0
        ;;
      # cluster.sh copy --resume's read of the step dir's clone-ranking marker (copy_rank_clone_done).
      'sh -c test -e "$1" sh '*)
        [ -f "$FAKE_DIR/rank-clone-done" ]
        exit $?
        ;;
      # loadgen copy -mark-ready T on the runner's copy.json (prepare's write of the copy's ready
      # time), each call into mark-ready-runs: as loadgen's, it writes T as ready_at once and
      # refuses a copy.json that holds one already, naming it.
      *"/work/loadgen copy -mark-ready "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/mark-ready-runs"
        mark_at=${c##*-mark-ready }
        mark_at=${mark_at%% *}
        mark_file=$FAKE_DIR/runner/work/copy/copy.json
        mark_was=$(jq -r '.ready_at // empty' "$mark_file" 2>/dev/null) || mark_was=""
        if [ -n "$mark_was" ]; then
          echo "loadgen copy: copy.json's ready_at is $mark_was already: a copy records the time it is ready once, so $mark_at is not written" >&2
          exit 1
        fi
        mkdir -p "${mark_file%/*}"
        { cat -- "$mark_file" 2>/dev/null || echo '{}'; } | jq --arg t "$mark_at" '.ready_at = $t' >"$mark_file.tmp" && mv -- "$mark_file.tmp" "$mark_file"
        ;;
      "sh -c while :; do"*)
        if [ -n "${FAKE_SAMPLE:-}" ]; then
          printf 'usage_usec 123456\nthrottled_usec 0\ncpu_max 1600000 100000\nmemory_current 1048576\ninactive_file 4096\nmemory_max 34359738368\nend\n'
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
        if [[ $c == *"# copy-multiply"* && -n ${FAKE_FILL_PAUSED_AFTER_MULTIPLY:-} ]]; then
          : >"$FAKE_DIR/fill-paused-after-multiply"
          rm -f "$FAKE_DIR/fill-resumed"
        fi
        # The copy's ranking marks the copy ready in the runner's copy.json, as loadgen's does, once,
        # at the time it ranks, but with -defer-ready.
        if [[ $c == *"/work/loadgen copy -rank -rank-side copy "* && $c != *" -defer-ready "* ]]; then
          rank_file=$FAKE_DIR/runner/work/copy/copy.json
          mkdir -p "${rank_file%/*}"
          { cat -- "$rank_file" 2>/dev/null || echo '{}'; } | jq --arg t "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" '.ready_at //= $t' >"$rank_file.tmp" &&
            mv -- "$rank_file.tmp" "$rank_file"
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
        # loadgen run's warm-up as the fake honours it: given -warmup-end-file, it ends at that file
        # where the runner holds it as the run starts (ended_by file), else at -warmup (bound), and
        # the step's summary.json records it; a run given no such file records none. Given
        # -window-end-file, the run keeps the file's name (window-end-files/<job>), and its exit
        # status waits for the file (the cat of its .rc below).
        if [ "${cmd[5]:-} ${cmd[6]:-}" = "/work/loadgen run" ]; then
          end_file="" warm_min="" warm_max="" prev="" window_end=""
          for a in "${cmd[@]:7}"; do
            case $prev in
              -warmup-end-file) end_file=$a ;;
              -warmup-min) warm_min=${a%s} ;;
              -warmup) warm_max=${a%s} ;;
              -window-end-file) window_end=$a ;;
            esac
            prev=$a
          done
          if [ -n "$end_file" ]; then
            by=bound ended=2026-12-22T12:00:00Z
            [ ! -e "$FAKE_DIR/runner$end_file" ] || by=file ended=2026-12-22T10:41:00Z
            jq --arg by "$by" --arg e "$ended" --argjson min "$warm_min" --argjson max "$warm_max" \
              '.warmup = {start: "2026-12-22T10:00:00Z", end: $e, ended_by: $by, min_s: $min, max_s: $max}' "$FAKE_DIR/stepdir/summary.json" >"$FAKE_DIR/summary.tmp"
          else
            jq 'del(.warmup)' "$FAKE_DIR/stepdir/summary.json" >"$FAKE_DIR/summary.tmp"
          fi
          jq 'del(.window)' "$FAKE_DIR/summary.tmp" >"$FAKE_DIR/stepdir/summary.json" && rm -f -- "$FAKE_DIR/summary.tmp"
          if [ -n "$window_end" ]; then
            mkdir -p "$FAKE_DIR/window-end-files"
            printf '%s\n' "$window_end" >"$FAKE_DIR/window-end-files/${cmd[4]}"
          fi
        fi
        if [ "${cmd[5]:-} ${cmd[6]:-}" = "/work/loadgen failover" ]; then
          mkdir -p "$FAKE_DIR/stepdir/failover"
          if [ -z "${FAKE_FAILOVER_UNASKED:-}" ]; then
            : >"$FAKE_DIR/runner/work/steps/failover/failover.asked"
            if [ "${FAKE_FAILOVER_VERDICT:-}" != none ]; then
              jq -n --arg v "${FAKE_FAILOVER_VERDICT:-PASSED}" '{verdict: $v}' >"$FAKE_DIR/stepdir/failover/failover.json"
              printf '**Failover: %s**\n' "${FAKE_FAILOVER_VERDICT:-PASSED}" >"$FAKE_DIR/stepdir/failover/failover.md"
              printf 'operation {}\n' >"$FAKE_DIR/stepdir/failover/failover.log"
            fi
            seq -f '{"seq":%.0f}' 5000 >"$FAKE_DIR/stepdir/failover/acknowledged.jsonl"
            printf '{"seq":5001}\n' >"$FAKE_DIR/stepdir/failover/unacknowledged.jsonl"
            echo 'the load ran' >"$FAKE_DIR/failover-run.log"
          fi
        fi
        # A graph wait started as a runner job (the step past 60 minutes): graph_walkable_fake answers
        # it at once, its exit status the job's (graph-jobs/<job>.rc), but for the step
        # FAKE_GRAPH_HOLD names, whose wait runs on (graph-jobs/<job>.held) until a stop ends it.
        if [[ ${cmd[7]:-} == *"/work/loadgen graph-walkable "* ]]; then
          mkdir -p "$FAKE_DIR/graph-jobs"
          if [ -n "${FAKE_GRAPH_HOLD:-}" ] && [[ ${cmd[7]} == *" -out /work/steps/$FAKE_GRAPH_HOLD/"* ]]; then
            printf '%s\n' "${cmd[7]}" >"$FAKE_DIR/graph-jobs/${cmd[4]}.held"
          else
            graph_rc=0
            graph_walkable_fake "${cmd[7]}" >/dev/null 2>&1 || graph_rc=$?
            echo "$graph_rc" >"$FAKE_DIR/graph-jobs/${cmd[4]}.rc"
          fi
        fi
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
        # A held graph wait ends on its signal as loadgen's does: gave_up signal, exit 1.
        if [ -f "$FAKE_DIR/graph-jobs/${cmd[4]}.held" ]; then
          held_out=$(<"$FAKE_DIR/graph-jobs/${cmd[4]}.held")
          held_out=${held_out##* -out }
          held_out=${held_out%%[[:space:]]*}
          mkdir -p "$FAKE_DIR/runner${held_out%/*}"
          printf '{"walkable_at": null, "gave_up": "signal"}\n' >"$FAKE_DIR/runner$held_out"
          echo 1 >"$FAKE_DIR/graph-jobs/${cmd[4]}.rc"
          rm -f -- "$FAKE_DIR/graph-jobs/${cmd[4]}.held"
        fi
        ;;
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
      "rm -rf -- /work/secrets/failover."*) rm -rf -- "$FAKE_DIR/runner${cmd[3]}" ;;
      *"/direct\" && dsn "*)
        sh -c "${cmd[2]}" sh "$FAKE_DIR/runner${cmd[4]}" "${cmd[5]}" || exit 1
        for a in direct earlier; do printf '%s %s\n' "$a" "$(cat "$FAKE_DIR/runner${cmd[4]}/$a")" >>"$FAKE_DIR/failover-logins"; done
        ;;
      *"/failover.answer")
        sh -c "${cmd[2]}" sh "${cmd[4]}" "${cmd[5]}" "$FAKE_DIR/runner${cmd[6]}" || exit 1
        ;;
      'sh -c mkdir -p -- "$1" && cd "$1" || exit 1'*"/work/steps/failover/failover "*)
        sh -c "${cmd[2]}" sh "$FAKE_DIR/stepdir/failover" "$FAKE_DIR/failover-run.log" "$FAKE_DIR/runner${cmd[6]}" "${cmd[@]:7}" || exit 1
        ;;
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
        oh_pub=false
        [ -z "${FAKE_OUTBOX_HOLDER:-}" ] || [[ " $* " != *" exec ${FAKE_OUTBOX_HOLDER} "* ]] || oh_pub=true
        hz_commit=null
        if [ -n "${FAKE_HEALTHZ_COMMIT:-}" ]; then
          hz_commit=$FAKE_HEALTHZ_COMMIT
        elif [ -f "$FAKE_DIR/lock.json" ]; then
          hz_commit=$(jq -c '.dispatch_commit // null' "$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$FAKE_DIR/lock.json")/state.json" 2>/dev/null) || hz_commit=null
        fi
        printf '{"ok":true,"nats":true,"schema_version":121,"outbox_publisher":%s,"commit":%s}\n' "$oh_pub" "${hz_commit:-null}"
        # FAKE_QUIET: two good reads of an idle Dispatch, 40 s apart, after any quiet check's start.
        if [ -n "${FAKE_QUIET:-}" ] && [ -f "$lockf" ]; then
          for at in 2099-01-01T00:00:00.000000Z 2099-01-01T00:00:40.000000Z; do
            printf '{"at":"%s","role":"dispatch","pod":"dispatch-5d9c","container":"envoy-dispatch","usage_usec":5000000,"throttled_usec":0,"cpu_max":"1600000 100000","memory_current":1048576,"inactive_file":0,"memory_max":"34359738368","error":""}\n' \
              "$at" >>"$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$lockf")/cgroup.jsonl"
          done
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
      # The store watch's read of each stream's stored bytes (hub_stream_poll): ENVOY_NOTIFICATIONS
      # (discard old at 128,590 MiB) and KV_interests (discard new at 48,424 MiB), each on 3
      # replicas, their bytes FAKE_HUB_STREAMS's first line "B1 B2" (a read takes it, the last
      # repeated), or 1000000 and 2000.
      'sh -c for s in $(nats --server "$1" stream ls --names); '*)
        stream_line='1000000 2000'
        if [ -s "${FAKE_HUB_STREAMS:-}" ]; then
          stream_line=$(head -n1 "$FAKE_HUB_STREAMS")
          [ "$(wc -l <"$FAKE_HUB_STREAMS")" -le 1 ] || sed -i 1d "$FAKE_HUB_STREAMS"
        fi
        read -r stream_a stream_b <<<"$stream_line"
        printf '{\n  "config": {"name": "%s", "num_replicas": 3, "max_bytes": %s, "discard": "%s"},\n  "state": {"bytes": %s}\n}\n' \
          ENVOY_NOTIFICATIONS 134833684480 old "$stream_a" KV_interests 50776440832 new "$stream_b"
        ;;
      # A hub pod's monitoring endpoint (hub_max_file_store): JetStream's max_storage, 192 GiB.
      "wget -qO- http://127.0.0.1:8222/varz") printf '{"jetstream": {"config": {"max_memory": 0, "max_storage": 206158430208}}}\n' ;;
      *"from pull_request_heads where state in ('open', 'merged')"*) echo "${FAKE_CI_LANE_OWNERS-acme cybermonklabs}" ;;
      *"interval '10 minutes'"*) echo 30 ;;
      # A restored seed with no older id map to move.
      *"to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null"*) echo f
        ;;
      *"public.loadtest_replay_ids"*) cat "$FAKE_DIR/replay-ids" ;;
      *"datname = 'dispatch_seed'"*) if [ -f "$FAKE_DIR/seeded" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_seed"*) : >"$FAKE_DIR/seeded" ;;
      *"datname = 'dispatch_replay'"*) if [ -f "$FAKE_DIR/replay-template" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_replay"*) : >"$FAKE_DIR/replay-template" ;;
      *"drop database if exists dispatch_replay"*) rm -f "$FAKE_DIR/replay-template" ;;
      *"to_regclass('pg_catalog.pg_stat_checkpointer')"*) echo f ;;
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
      *"select record::text from loadtest_restore.source"*)
        [ -f "$FAKE_DIR/restore-source" ] || { echo 'ERROR:  relation "loadtest_restore.source" does not exist' >&2; exit 1; }
        cat "$FAKE_DIR/restore-source"
        ;;
      *"select pg_database_size('dispatch')"*) echo "${FAKE_RESTORED_BYTES:-10737418240}" ;;
      psql*) ;;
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
      # browsertype's exit status (FAKE_TYPING_RC, default 0) and its peer lines: with exit 1, a
      # third peer that failed to connect.
      "cat /work/logs/typing-"*.rc) echo "${FAKE_TYPING_RC:-0}" ;;
      "cat /work/logs/typing-"*.log)
        printf 'artifact=a peer=0 sent=40 skipped=1 errors=0 error=""\nartifact=a peer=1 sent=38 skipped=0 errors=0 error=""\n'
        [ "${FAKE_TYPING_RC:-0}" = 0 ] || printf 'artifact=b peer=0 sent=0 skipped=0 errors=1 error="websocket: bad handshake"\n'
        ;;
      # The pre-window phase's lists of the copy's documents (loadgen open-docs-lists -out), one
      # artifact id a line.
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
      "grep -qF loadgen stub-"*": serving "*" /work/logs/"*.log)
        serving_name=${cmd[-1]##*/}
        serving_name=${serving_name%.log}
        [[ $serving_name != "${FAKE_STAND_IN_DOWN:-}" && $serving_name != "${FAKE_STAND_IN_DOWN:-}"-* ]] || exit 1
        ;;
      "grep -qF loadgen roster-front: serving "*" /work/logs/"*.log) ;;
      "cat /work/logs/"*.rc)
        rc_job=${cmd[1]##*/}
        rc_job=${rc_job%.rc}
        [ ! -e "$FAKE_DIR/graph-jobs/$rc_job.held" ] || exit 1
        if [ -f "$FAKE_DIR/graph-jobs/$rc_job.rc" ]; then
          cat -- "$FAKE_DIR/graph-jobs/$rc_job.rc"
          exit 0
        fi
        # A loadgen run given -window-end-file has no exit status until the runner holds that file,
        # then ends its window by it (summary.json's window ended_by file); a file that never comes
        # ends it at -duration after three reads (ended_by duration), so a step that never ends its
        # window fails its test rather than hanging it.
        if [ -f "$FAKE_DIR/window-end-files/$rc_job" ]; then
          window_by=file
          if [ ! -e "$FAKE_DIR/runner$(<"$FAKE_DIR/window-end-files/$rc_job")" ]; then
            polls=0
            [ ! -f "$FAKE_DIR/window-end-files/$rc_job.polls" ] || polls=$(<"$FAKE_DIR/window-end-files/$rc_job.polls")
            if [ "$polls" -lt 3 ]; then
              echo $((polls + 1)) >"$FAKE_DIR/window-end-files/$rc_job.polls"
              exit 1
            fi
            window_by=duration
          fi
          jq --arg by "$window_by" '.window = {ended_by: $by, end: "2026-12-22T11:50:00Z"}' "$FAKE_DIR/stepdir/summary.json" >"$FAKE_DIR/summary.tmp" &&
            mv -- "$FAKE_DIR/summary.tmp" "$FAKE_DIR/stepdir/summary.json"
          rm -f -- "$FAKE_DIR/window-end-files/$rc_job" "$FAKE_DIR/window-end-files/$rc_job.polls"
          echo 0
          exit 0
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
      # The copy's seed-finish log: its wait for each work, each followed by its settled read, the
      # lines stamped as loadgen's logger stamps them, a second apart from the read on.
      "cat /work/logs/copy-seed-finish.log")
        i=0
        for line in "waiting for Dispatch's search_items_fill: the rebuild of search_items" 'search_items_fill settled' \
          "waiting for Dispatch's meaning_vectors: each partition's graph at the multiple" 'meaning_vectors settled' \
          "waiting for Dispatch's term statistics refresh to write every project's totals (search_term_totals)" 'the seed is finished'; do
          printf '%s loadgen seed-finish: %s\n' "$(date -u -d "@$((EPOCHSECONDS + ++i))" '+%Y/%m/%d %H:%M:%S.250000')" "$line"
        done
        ;;
      "cat /work/logs/"*) echo 'fake runner log' ;;
      "tail -n 40 -- /work/logs/"*.log) echo 'fake runner log tail' ;;
      "cat /work/seed.json") echo '{"projects": ["LGA"]}' ;;
      # loadgen pr-subscribers' record (replay_pr_subscribers_start), which the job writes once the
      # listener has taken its sessions. FAKE_PR_SUBSCRIBERS_DOWN: a job that registers none.
      "test -s /work/steps/"*"/pr-subscribers.json") [ -z "${FAKE_PR_SUBSCRIBERS_DOWN:-}" ] || exit 1 ;;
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
      "tar -C /work/steps/failover/failover "*) tar -C "$FAKE_DIR/stepdir/failover" -czf - . ;;
      "tar -C /work/steps/"*)
        # Each step's meta.json starts now, so the steps' start order is the order they ran.
        jq --arg start "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" '.start = $start' "$FAKE_DIR/stepdir/meta.json" >"$FAKE_DIR/meta.tmp"
        mv "$FAKE_DIR/meta.tmp" "$FAKE_DIR/stepdir/meta.json"
        [ -z "${FAKE_STEP_TAR_FAIL:-}" ] || exit 1
        # The copy-back streams everything but heap.txt, compressed; heap.txt comes separately.
        tar -C "$FAKE_DIR/stepdir" --exclude=./heap.txt -czf - .
        ;;
      "sh -c if test -f "*)
        if [ -f "$FAKE_DIR/stepdir/heap.txt" ]; then echo yes; else echo no; fi
        ;;
      "gzip -1 -c /work/steps/"*)
        gzip -1 -c "$FAKE_DIR/stepdir/heap.txt"
        ;;
      # The step's prewarm log (replay_prewarm_stream_start), in the fake runner's /work: made empty
      # before the wait, then appended to by each Dispatch pod's stream with this call's standard
      # input.
      "touch /work/"*) mkdir -p "$FAKE_DIR/runner${cmd[1]%/*}" && : >>"$FAKE_DIR/runner${cmd[1]}" ;;
      "sh -c cat >>/work/"*) cat >>"$FAKE_DIR/runner${cmd[2]#cat >>}" ;;
      chmod* | mkdir*) ;;
      # The stored-order check: the runner's own script, on the fake runner's /work (where cp put
      # the fake envoy-dispatch), with this call's standard input and its exit status.
      "sh -c IFS= read -r DATABASE_URL;"*)
        sh -c "${cmd[2]//\/work\//$FAKE_DIR/runner/work/}" "${cmd[@]:3}"
        exit $?
        ;;
      # replay-mix: loadgen judge-input assembles the step's files in the runner. The fake records
      # the call and succeeds in place of loadgen.
      "/work/loadgen judge-input "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/judge-input-runs"
        if [ -n "${FAKE_JUDGE_INPUT_FAIL:-}" ]; then
          echo 'loadgen judge-input: summary.json: no such file' >&2
          exit 1
        fi
        ;;
      # replay-mix: loadgen job-files writes the step's framed files to the runner's standard output,
      # which cluster.sh forwards to the Job's log. The fake records the call and prints one framed
      # line that holds no credential, so a part can prove no Secret value reaches the Job's log.
      'sh -c cd "/work/steps/'*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs"
        [[ -z ${FAKE_FAILOVER_SHIP_FAIL:-} || ${cmd[4]} != failover/failover ]] || { echo 'error: unable to upgrade connection' >&2; exit 1; }
        printf 'loadtest-file %s judge-input.json begin 0 %s 0\nloadtest-file %s judge-input.json end\n' \
          "${cmd[5]:-run}" "$(printf '' | sha256sum | cut -d' ' -f1)" "${cmd[5]:-run}"
        ;;
      "/work/loadgen job-files -tree "*) ;;
      # replay-mix: copy.json, the census and the rankings copied into the runner's step dir.
      'sh -c d=/work/steps/'*) ;;
      # replay-mix: the stub embedder's log copied into the step directory, where judge-input reads
      # it; each copy a line of runner-cps.
      "cp /work/logs/stub-embed-"*) printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/runner-cps" ;;
      # Item 2's wait for loadgen after-hour's counts before the restart: the job's log holds its line.
      "grep -qF after-hour: counted before the restart /work/logs/"*.log) ;;
      # Item 2's stream of a restarted pod's log, appended to the runner's file as the pod's sh does.
      "sh -c cat >>/work/steps/"*)
        target=$FAKE_DIR/runner${c#sh -c cat >>}
        mkdir -p "${target%/*}"
        cat >>"$target"
        ;;
      *)
        echo "fake kubectl exec: unexpected command: $c" >&2
        exit 1
        ;;
    esac
    ;;
  # A probe's log: what the probe Job's own script (manifests/migrate-probe.yaml, as created) prints
  # when the fake probe-envoy-dispatch below stands for the image's envoy-dispatch; a migrate Job's
  # log: its failure, or its completion line.
  logs)
    case " $* " in
      # A scratch-instance tool's Job's log: the reason it failed, or its progress and, for create,
      # clone, set and start, its instance line, its tier, edition and zone the call's own. create and
      # clone name the instance as the tool does, the test's prefix, PART and a suffix of their own.
      # Its disk is FAKE_SCRATCH_DISK_GB or 7000 GiB, and its data cache is on where the call gives
      # --data-cache or FAKE_SCRATCH_DATA_CACHE is set. Its track_io_timing flag is on, but where
      # FAKE_SCRATCH_TRACK_IO is off (every answer but a set's, which turns it on as the tool's does)
      # or stuck (every answer).
      *" job/scratch-sql-"*)
        [ -z "${FAKE_SCRATCH_LOG_LOST:-}" ] || {
          echo 'Error from server (NotFound): pods "scratch-sql" not found' >&2
          exit 1
        }
        for a in "$@"; do [[ $a != job/scratch-sql-* ]] || name=${a#job/}; done
        mapfile -t sq < <(scratch_args "$name")
        if [ -e "$FAKE_DIR/sq.$name.lost.yaml" ]; then
          inst=loadtest-clone-${sq[2]}-$FAKE_SCRATCH_SUFFIX
          printf '%s: Secret %s-login written\n%s: operation 0a1b, a clone of %s\n' "$inst" "$inst" "$inst" "${sq[1]}"
          printf "scratch tool: operation 0a1b on %s failed: {'code': 'INTERNAL'}\n}\n}\n]\n}\n}\n" "$inst"
          exit 0
        fi
        if scratch_failed "$name"; then
          printf 'scratch tool: %s %s: waiting for the operation\n' "${sq[0]}" "${sq[1]}"
          printf 'scratch tool: %s %s: Cloud SQL refused the operation: quota exceeded for the tier\n' "${sq[0]}" "${sq[1]}"
          exit 0
        fi
        case ${sq[0]} in
          create) inst=loadtest-clone-${sq[1]}-$FAKE_SCRATCH_SUFFIX ;;
          set | start) inst=${sq[1]} ;;
          clone) inst=loadtest-clone-${sq[2]}-$FAKE_SCRATCH_SUFFIX ;;
          *)
            printf 'scratch tool: %s %s: done\n' "${sq[0]}" "${sq[1]}"
            [[ ${sq[0]} != failover ]] || printf 'operation {"clock": "sqladmin.googleapis.com", "endTime": "2026-12-29T08:17:23.123456789Z", "instance": "%s", "operation": "op-0", "operationType": "FAILOVER"}\n' "${sq[1]}"
            exit 0
            ;;
        esac
        tier=db-custom-32-212992 edition=ENTERPRISE zone=us-west1-b disk=PD_SSD prev="" cache=${FAKE_SCRATCH_DATA_CACHE:+true} tio=on wal="" available=${FAKE_SCRATCH_AVAILABILITY:-ZONAL}
        case ${FAKE_SCRATCH_TRACK_IO:-}:${sq[0]} in
          off:set | :*) ;;
          *) tio=off ;;
        esac
        for a in "${sq[@]}"; do
          [ "$prev" != --tier ] || tier=$a
          [ "$prev" != --edition ] || edition=$a
          [ "$prev" != --zone ] || zone=$a
          [ "$prev" != --storage-type ] || disk=$a
          [ "$a" != --data-cache ] || cache=true
          [ "$a" != --regional ] || available=REGIONAL
          [[ $a != max_wal_size=* ]] || wal=${a#*=}
          prev=$a
        done
        # prepare's 1x clone (PART ending in -m1) answers an address of its own.
        addr=${FAKE_SCRATCH_ADDRESS:-10.9.8.7}
        [[ ${sq[0]} != clone || ${sq[2]} != *-m1 ]] || addr=10.9.8.11
        printf 'scratch tool: %s %s: done\n' "${sq[0]}" "$inst"
        printf 'instance %s\n' "$(jq -cn --arg n "$inst" --arg a "$addr" --arg t "$tier" --arg e "$edition" --arg z "$zone" --arg d "$disk" \
          --arg g "${FAKE_SCRATCH_DISK_GB:-7000}" --argjson c "${cache:-false}" --arg tio "$tio" --arg wal "$wal" --arg av "$available" '{name: $n,
          secret: ($n + "-login"), address: $a, privateNetwork: "projects/example-project/global/networks/example-network",
          databaseVersion: "POSTGRES_18", zone: $z, tier: $t, edition: $e,
          availabilityType: $av, dataDiskType: $d, dataDiskSizeGb: $g, dataDiskProvisionedIops: null,
          dataDiskProvisionedThroughput: null, dataCacheEnabled: $c, databaseFlags: ({track_io_timing: $tio} + if $wal == "" then {} else {max_wal_size: $wal} end)}')"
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
        text=$(migrate_fail_text "$name")
        if [ -n "$text" ]; then echo "$text"; else echo 'migrate: completed release build fake'; fi
        ;;
      # A Dispatch pod's followed log (-f), its last line (--tail=1) or its lines from a second on
      # (--since-time), each behind the kubelet's time for it under --timestamps. FAKE_DIR/livelog.POD,
      # where a part writes one, is the pod's whole log with those times, and livelog.POD.follows says
      # how its next follows go, one a line and each used once: "N stall" gives the log's first N lines
      # and the start of the next, then nothing until it is killed; "N cut" gives them and ends. A
      # follow with no such line gives the whole log and ends once the listing holds the pod no more.
      # With no livelog the log is FAKE_DIR/followlog.POD, else the lines of its meaning-vector
      # prewarm, one in each build's words, among its other lines, and a follow ends once it is printed.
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
        elif [ -f "$FAKE_DIR/followlog.$pod" ]; then
          cat -- "$FAKE_DIR/followlog.$pod"
        else
          printf '%s\n' 'time=2026-12-22T10:00:00Z level=INFO msg="http: GET /readyz 200"' \
            'time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"' \
            'time=2026-12-22T10:00:02Z level=INFO msg="outbox: published 12"' \
            'time=2026-12-22T10:00:03Z level=INFO msg="dispatch: meaning vector prewarm session read 3 partitions"'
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
      *" deployment/dispatch-fill -c envoy-dispatch ")
        n=$(($(cat -- "$FAKE_DIR/search-build-reads" 2>/dev/null || echo 0) + 1))
        echo "$n" >"$FAKE_DIR/search-build-reads"
        case ${FAKE_SEARCH_BUILD:-} in
          runs) ;;
          never) n=2 ;;
          *) n=1 ;;
        esac
        failed='level=ERROR msg="dispatch: the background build of the search indexes failed; trying again later"'
        stages=('time=2026-12-22T09:00:00Z level=INFO msg="http: GET /readyz 200"'
          'time=2026-12-22T09:00:01Z level=INFO msg="dispatch: the search indexes are missing; this process builds them in the background now that it is ready"'$'\n''time=2026-12-22T09:00:01Z level=INFO msg="dispatch: building a search index" index=search_items_search_next leftover=false'
          'time=2026-12-22T09:01:40Z level=INFO msg="dispatch: built a search index" index=search_items_search_next took=1m38.6s'$'\n''time=2026-12-22T09:01:41Z '"$failed"' error="build the search index search_items_project_kind_author: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)" built="[{search_items_search built}]" retry=1m0s'
          'time=2026-12-22T09:02:42Z '"$failed"' error="build the search index search_items_project_kind_author: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)" built=[] retry=1m0s'$'\n''time=2026-12-22T09:03:43Z level=INFO msg="dispatch: building a search index" index=search_items_project_kind_author leftover=false'
          'time=2026-12-22T09:03:47Z level=INFO msg="dispatch: built a search index" index=search_items_project_kind_author took=4.2s'$'\n''time=2026-12-22T09:03:48Z level=INFO msg="dispatch: built the search indexes in the background; a search of the present now reads them" built=1 took=3m47s')
        if [ "${FAKE_SEARCH_BUILD:-}" = fails ]; then
          stages=("${stages[0]}" "${stages[1]}")
          for at in 09:01:40 09:03:20 09:05:00; do
            stages+=("time=2026-12-22T${at}Z $failed"' error="build the search index search_items_search_next: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)" built=[] retry=1m0s')
            [ "$at" = 09:05:00 ] || stages+=("time=2026-12-22T${at%:*}:59Z level=INFO msg=\"dispatch: building a search index\" index=search_items_search_next leftover=false")
          done
          n=${#stages[@]}
        fi
        printf '%s\n' "${stages[@]:0:n}"
        ;;
      # A Dispatch pod's whole log, which prepare reads for its meaning graphs' build lines: one for
      # each of meaning_vectors_p0_hnsw and meaning_vectors_p1_hnsw, or none with
      # FAKE_GRAPH_BUILT_NONE, among its other lines.
      *" -c envoy-dispatch ")
        echo 'time=2026-12-22T09:00:00Z level=INFO msg="http: GET /readyz 200"'
        [ -n "${FAKE_GRAPH_BUILT_NONE:-}" ] ||
          printf '%s\n' 'time=2026-12-22T09:10:00Z level=INFO msg="dispatch: built a meaning vector index" index=meaning_vectors_p0_hnsw took=12m30.25s' \
            'time=2026-12-22T10:12:03Z level=INFO msg="dispatch: built a meaning graph" index=meaning_vectors_p1_hnsw took=1h2m3.5s'
        echo 'time=2026-12-22T10:12:04Z level=INFO msg="outbox: published 12"'
        ;;
      *" job/recall-"*)
        for a in "$@"; do [[ $a != job/recall-* ]] || name=${a#job/}; done
        recall_end "$name"
        if [ "$code" = unstarted ]; then
          echo "Error from server (BadRequest): container \"recall\" in pod \"$name-r8m2c\" is waiting to start: CreateContainerConfigError" >&2
          exit 1
        fi
        [ "$code" = waiting ] || cat -- "$FAKE_DIR/recall.$name.log"
        ;;
      # A catalog Job's log: where catalog_answers, loadgen catalog-fetch's line and FAKE_DIR's
      # catalog-fixture.json framed as loadgen job-files frames it, in chunks of 48 KiB, the Job's
      # name its run; with FAKE_CATALOG=corrupt, one byte of the second chunk changed. Otherwise the
      # Catalog's refusal.
      *" job/catalog-"*)
        for a in "$@"; do [[ $a != job/catalog-* ]] || name=${a#job/}; done
        if ! catalog_answers "$name"; then
          echo 'loadgen catalog-fetch: listing the SKUs of Cloud SQL answered 401 Unauthorized'
          exit 0
        fi
        f=$FAKE_DIR/catalog-fixture.json
        bytes=$(stat -c %s "$f") n=$(( ($(stat -c %s "$f") + 49151) / 49152 ))
        echo "loadgen catalog-fetch: wrote the SKUs of Cloud SQL into /tmp/catalog/catalog.json"
        printf 'loadtest-file %s catalog.json begin %s %s %s\n' "$name" "$bytes" "$(sha256sum "$f" | cut -d' ' -f1)" "$n"
        for ((i = 1; i <= n; i++)); do
          chunk=$(tail -c "+$(((i - 1) * 49152 + 1))" "$f" | head -c 49152 | base64 -w0)
          if [ "${FAKE_CATALOG:-}" = corrupt ] && ((i == 2)); then
            if [ "${chunk:8:1}" = A ]; then chunk=${chunk:0:8}B${chunk:9}; else chunk=${chunk:0:8}A${chunk:9}; fi
          fi
          printf 'loadtest-file %s catalog.json %d/%d %s\n' "$name" "$i" "$n" "$chunk"
        done
        printf 'loadtest-file %s catalog.json end\n' "$name"
        ;;
      # A Dispatch pod's log with kubectl's timestamps: FAKE_DIR/podlog.POD where a part writes one.
      *" -c envoy-dispatch --timestamps "*)
        pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "logs") { print $(i + 1); exit } }' <<<"$*")
        [ ! -f "$FAKE_DIR/podlog.$pod" ] || cat -- "$FAKE_DIR/podlog.$pod"
        ;;
      *" -c envoy-listener --limit-bytes="*)
        [ ! -f "$FAKE_DIR/listener-copies" ] || echo 'level=INFO msg="ENVOY_GITHUB_CI_COPIES=on: each CI delivery is also published whole on GitHub'"'"'s lane, notifications.github.<owner>.<repo>.ci.<event>.<action>"'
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
    if [ ! -e "$4" ]; then
      echo "error: $4 doesn't exist in local filesystem" >&2
      exit 1
    fi
    if [ -n "${FAKE_CP_GROWING:-}" ] && [ "$(readlink -f -- "$4")" = "$(readlink -f -- "$FAKE_CP_GROWING")" ]; then
      echo 'error: archive/tar: write too long' >&2
      exit 1
    fi
    if [ -n "${FAKE_SEED_CP_FAIL:-}" ] && [[ $5 == restore-*:/work/seed/* ]]; then
      echo "error: unable to upgrade connection: Forbidden (user=system:serviceaccount:builds:issue, verb=create, resource=pods, subresource=exec)" >&2
      exit 1
    fi
    case $5 in
      drive-*:*) dst=$FAKE_DIR/drive${5#*:} ;;
      restore-*:*) dst=$FAKE_DIR/restore${5#*:} ;;
      recall-*-r8m2c:/work/check/*)
        if [ -n "${FAKE_RECALL_CP_FAIL:-}" ]; then
          echo "error: unable to upgrade connection: container not found (\"recall\")" >&2
          exit 1
        fi
        dst=${5%%-r8m2c:*}
        dst=$FAKE_DIR/recall-work.$dst${5#*:/work/check}
        ;;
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
  scale | wait | patch) ;;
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
  *contents/dispatch/main.go*) printf 'const (\n\tdatabaseVersion = "POSTGRES_18"\n)\n' ;;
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
# the settings JSON, indented as cmd/dispatch/settings.go writes it, of three settings, each of
# FAKE_BUILD_SETTINGS' names, DISPATCH_FINAL_METRICS_LOG where PROBE_LISTS_FINAL is set and
# DISPATCH_ROLES except where FAKE_NO_ROLES is set;
# FAKE_SETTINGS=fail exits 1, empty lists
# none, and unknown refuses settings as a build from before its settings table does. migrate
# --help answers migrate's usage where PROBE_CARRIES is set, else refuses migrate.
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
        for name in DISPATCH_LISTEN_HOST DISPATCH_PPROF_PORT DISPATCH_MIGRATE_STEP ${FAKE_BUILD_SETTINGS:-} ${PROBE_LISTS_FINAL:+DISPATCH_FINAL_METRICS_LOG} $([ -n "${FAKE_NO_ROLES:-}" ] || echo DISPATCH_ROLES); do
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
if [ "${FAKE_LOADGEN_FAIL:-}" = "$1" ]; then
  echo "fake loadgen: $1 failed" >&2
  exit 1
fi
if [ -n "${FAKE_REAL_LOADGEN:-}" ]; then
  case $1 in prewarm-rate | prewarm-report | job-files | upkeep-lines | kept-lines) exec "$FAKE_REAL_LOADGEN" "$@" ;; esac
fi
out="" prev=""
for a in "$@"; do
  [ "$prev" = -out ] && out=$a
  prev=$a
done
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
  # The target guard and the restore as the restore's pod runs them (the fake kubectl runs its
  # script here): each a line of FAKE_DIR/pod-calls, "guard DB [restore-create]" or "restore", DB
  # the database its -dsn-file names. As the guard does, it refuses database postgres but under
  # -restore-create, and under it a server that holds dispatch (FAKE_DIR/cloudsql-dispatch-db,
  # which the fake psql's create database makes), naming it. restore records the source as the
  # fake kubectl's does, or, with FAKE_RESTORE=refuse, refuses a changed part. Given -seed-manifest
  # (a manifest in the pod, "restore seed NAME ISSUE WAIT" its line), it writes waiting into its
  # -seed-dir, waits there for ready (at most FAKE_SEED_WAIT_S, 60 s), as loadgen's seed restore
  # does, then holds each part there to the manifest's SHA-256, naming a changed one, and records
  # the seed from that manifest; with no ready it ends naming its -seed-wait.
  copy)
    dsn="" create="" prev=""
    for a in "$@"; do
      [ "$prev" != -dsn-file ] || dsn=$a
      [ "$a" != -restore-create ] || create=" restore-create"
      prev=$a
    done
    db=$(sed -n -e 's/.* dbname=\([a-z_]*\) .*/\1/p' -e 's|^postgres://[^/]*/\([a-z_]*\)?.*|\1|p' "$dsn")
    printf 'guard %s%s\n' "$db" "$create" >>"$FAKE_DIR/pod-calls"
    if [ "$db" = postgres ] && [ -z "$create" ]; then
      echo 'loadgen copy: refusing Cloud SQL target: current_database() is "postgres", want "dispatch" or its ranking copy "dispatch_rank"' >&2
      exit 1
    fi
    if [ "$db" = postgres ] && [ -f "$FAKE_DIR/cloudsql-dispatch-db" ]; then
      echo 'loadgen copy: refusing Cloud SQL target: the server already holds database "dispatch", so a restore may not create it' >&2
      exit 1
    fi
    ;;
  restore)
    prefix="" seed="" issue="" dir="" wait="" prev=""
    for a in "$@"; do
      [ "$prev" != -dump-prefix ] || prefix=$a
      [ "$prev" != -seed-manifest ] || seed=$a
      [ "$prev" != -seed-issue ] || issue=$a
      [ "$prev" != -seed-dir ] || dir=$a
      [ "$prev" != -seed-wait ] || wait=$a
      prev=$a
    done
    if [ -n "$seed" ]; then
      printf 'restore seed %s %s %s\n' "${seed##*/}" "$issue" "$wait" >>"$FAKE_DIR/pod-calls"
      mkdir -p "$dir" && : >"$dir/waiting"
      for _ in $(seq $((${FAKE_SEED_WAIT_S:-60} * 10))); do
        [ ! -e "$dir/ready" ] || break
        read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
      done
      if [ ! -e "$dir/ready" ]; then
        echo "restore: no carrier finished the seed's parts: ${dir#"$FAKE_DIR"/restore}/ready was not there within the restore's -seed-wait $wait" >&2
        exit 1
      fi
      while IFS=' ' read -r file sha; do
        got=$(sha256sum <"$dir/$file" 2>/dev/null | cut -d' ' -f1)
        if [ "$got" != "$sha" ]; then
          echo "restore: part $file has SHA-256 ${got:-none}; the manifest says $sha" >&2
          exit 1
        fi
      done < <(jq -r '.seed.parts[] | "\(.file) \(.sha256)"' "$seed")
      jq -c --arg n "${seed##*/}" --arg i "$issue" '{kind: "seed", snapshot_time: .window.to, build_started_at: "2026-12-19T10:00:00Z", manifest_sha256: "abcd",
        seed_dump_sha256: .seed.dump_sha256, seed_manifest: $n, seed_issue: $i}' "$seed" >"$FAKE_DIR/restore-source" || exit 1
      exit 0
    fi
    printf 'restore\n' >>"$FAKE_DIR/pod-calls"
    if [ "${FAKE_RESTORE:-}" = refuse ]; then
      echo 'restore: part masked-post-data.sql: sha256 1111 differs from the manifest'"'"'s 2222; nothing was loaded' >&2
      exit 1
    fi
    jq -cn --arg s "${FAKE_RESTORE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" --arg p "$prefix" \
      '{kind: "dump", snapshot_time: $s, build_started_at: "2026-12-19T10:00:00Z", dump_prefix: $p, manifest_sha256: "abcd", release_last_migration: "20261217112819"}' >"$FAKE_DIR/restore-source"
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
  # The fake job-files: each named file of -step framed on standard output as loadgen job-files
  # frames it, in chunks of 48 KiB, under -run.
  job-files)
    step="" run="" names=()
    shift
    while [ $# -gt 0 ]; do
      case $1 in
        -step) step=$2 && shift 2 ;;
        -tree) exit 0 ;;
        -run) run=$2 && shift 2 ;;
        *) names+=("$1") && shift ;;
      esac
    done
    for n in "${names[@]}"; do
      f=$step/$n
      [ -f "$f" ] || { echo "loadgen job-files: open $f: no such file or directory" >&2; exit 1; }
      bytes=$(stat -c %s "$f") chunks=$((($(stat -c %s "$f") + 49151) / 49152))
      printf 'loadtest-file %s %s begin %s %s %s\n' "$run" "$n" "$bytes" "$(sha256sum "$f" | cut -d' ' -f1)" "$chunks"
      for ((i = 1; i <= chunks; i++)); do
        printf 'loadtest-file %s %s %d/%d %s\n' "$run" "$n" "$i" "$chunks" "$(tail -c "+$(((i - 1) * 49152 + 1))" "$f" | head -c 49152 | base64 -w0)"
      done
      printf 'loadtest-file %s %s end\n' "$run" "$n"
    done
    ;;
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
  # The fake kept-lines: the periods it was given kept as kept-periods.json, and one line kept.
  kept-lines)
    step="" periods="" prev=""
    for a in "$@"; do
      case $prev in -step) step=$a ;; -periods) periods=$a ;; esac
      prev=$a
    done
    cp -- "$step/$periods" "$FAKE_DIR/kept-periods.json" || exit 1
    printf '%s\n' '{"period":"hour","pod":"dispatch-5d9c","time":"2026-10-28T10:00:01Z","msg":"dispatch: committed a searchable write"}' | gzip -c >"$step/kept-lines.jsonl.gz"
    jq -n '{file: "kept-lines.jsonl.gz", lines: 1, bytes: 110, compressed_bytes: 100, by_message: {"dispatch: committed a searchable write": 1},
      pods: [{period: "hour", pod: "dispatch-5d9c", covers: true, gaps: [], planned: []}], taken_after_restart: []}' >"$step/kept-lines.json"
    ;;
  # The fake upkeep-lines: its args, one a line, in upkeep-runs, and a summary with the rebuilder started.
  upkeep-lines)
    out="" prev=""
    for a in "$@"; do
      [ "$prev" != -out ] || out=$a
      prev=$a
    done
    printf '%s\n' "$@" >>"$FAKE_DIR/upkeep-runs"
    jq -n --argjson n "$(($# - 3))" '{logs: $n, pods: ["dispatch-5d9c"], loop_started_pods: ["dispatch-5d9c"], rebuilder_started: true,
      started: [{pod: "dispatch-5d9c", table: "public.meaning_vectors_p_acme", statement: "rebuild", index: "public.meaning_vectors_p_acme_issue_hnsw"}],
      rebuilds: [], refused: {}, no_gauge_pods: [], gauge: {state: "read"}}' >"$out" || exit 1
    ;;
  # FAKE_ROUND_TRIP_LOST=N: the Nth reading of the run finds the instance refusing it.
  server-round-trip)
    dsn="" route="" prev=""
    for a in "$@"; do
      case $prev in -dsn-file) dsn=$(<"$a") ;; -route) route=$a ;; esac
      prev=$a
    done
    printf '%s %s\n' "$route" "$(sed 's|//[^@]*@|//LOGIN@|' <<<"$dsn")" >>"$FAKE_DIR/round-trips"
    if [ "$(wc -l <"$FAKE_DIR/round-trips")" = "${FAKE_ROUND_TRIP_LOST:-}" ]; then
      echo 'loadgen server-round-trip: connect to the instance: connection refused' >&2
      exit 1
    fi
    jq -cn --arg r "$route" '{at: "2026-10-28T12:00:00Z", route: $r, times: 1000, median_ms: 0.4123, p95_ms: 0.655}'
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
# The fake dispatch CLI: dispatch api --path /api/v1/issues/ISSUE/artifacts/SLUG/versions/N writes
# FAKE_DIR/artifacts/ISSUE/SLUG.vN's bytes, each call a line of FAKE_DIR/dispatch-api.log, and
# answers a version it holds none of, or every one under FAKE_DISPATCH_API_FAIL, as the CLI
# answers a refusal; anything else does nothing.
[ "${1:-}" = api ] && [ "${2:-}" = --path ] || exit 0
printf '%s\n' "$3" >>"$FAKE_DIR/dispatch-api.log"
re='^/api/v1/issues/([A-Z][A-Z0-9]*-[0-9]+)/artifacts/([a-z0-9-]+)/versions/([0-9]+)$'
[[ $3 =~ $re ]] || { echo "dispatch: GET $3: 404 Not Found" >&2; exit 1; }
file=$FAKE_DIR/artifacts/${BASH_REMATCH[1]}/${BASH_REMATCH[2]}.v${BASH_REMATCH[3]}
if [ -n "${FAKE_DISPATCH_API_FAIL:-}" ]; then
  echo "dispatch: GET $3: 403 Forbidden: {\"error\":\"the token may not read ${BASH_REMATCH[1]}\"}" >&2
  exit 1
fi
[ -f "$file" ] || { echo "dispatch: GET $3: 404 Not Found: {\"error\":\"no such version\"}" >&2; exit 1; }
cat -- "$file"
EOF

cat >"$bin/psql" <<'EOF'
#!/usr/bin/env bash
# The fake psql of the restore's and the SQL pod's scripts and of the recall pod's readiness wait,
# which the fake kubectl runs here: each
# call a line of FAKE_DIR/psql-runs, its arguments and login=env where the login reached it in its
# environment alone (PGUSER and PGPASSWORD the pod's DSN_USER and DSN_PASSWORD), else login=none,
# and a line "psql DB SQL" of FAKE_DIR/pod-calls. create database dispatch makes the server's
# dispatch (FAKE_DIR/cloudsql-dispatch-db) and refuses where it is there; the reads of the restored
# source and the database's size answer as the fake kubectl's do; a -f file runs, or fails as a
# statement Postgres refuses where FAKE_SQL_FILE_FAIL is set.
#
# A -f of a --before-multiply-sql file names itself in FAKE_DIR/before-running and holds until a
# second session's read of pg_locks has seen it (before-probed), at most 10 s, as a statement that
# holds its lock while the reader looks. That read answers the table such a file's session locks:
# the table of an `alter table T`, whose ACCESS EXCLUSIVE lock a write's lock waits on until
# lock_timeout, or of a `create index concurrently ... on T`, whose lock a write's lock is taken
# beside (before-lock keeps which, for the write's lock that follows); any other file locks no
# table. FAKE_BEFORE_LOCK_ERROR makes the write's lock fail otherwise. The settings read answers
# track_io_timing FAKE_TRACK_IO_TIMING or on. The read of the server's now() answers this host's
# clock, to the millisecond, as the server's to_char writes it.
#
# The copy's mark (a -f of mark.sql) makes the marker FAKE_DIR/copy-marker, naming its
# copy_instance, and refuses, as step 0a does, a copy already marked or a server that holds another
# database (the neighbour seed's, or FAKE_MARK_OTHER_DB's); the guard (a -f of guard.sql) passes a
# marked copy given both its prefixes and refuses any other, each refusal a statement's error.
login=none
if [ -n "${PGPASSWORD:-}" ] && [ "$PGPASSWORD" = "${DSN_PASSWORD:-}" ] && [ "${PGUSER:-}" = "${DSN_USER:-}" ]; then login=env; fi
printf '%s login=%s\n' "$*" "$login" >>"$FAKE_DIR/psql-runs"
db="" sql="" file="" prev=""
for a in "$@"; do
  case $prev in
    -d) db=$a ;;
    -c) sql=$a ;;
    -f) file=$a ;;
  esac
  prev=$a
done
printf 'psql %s %s\n' "$db" "${sql:-$file}" >>"$FAKE_DIR/pod-calls"
case $sql in
  "create database dispatch")
    if [ -f "$FAKE_DIR/cloudsql-dispatch-db" ]; then
      echo 'ERROR:  database "dispatch" already exists' >&2
      exit 1
    fi
    : >"$FAKE_DIR/cloudsql-dispatch-db"
    ;;
  "select record::text from loadtest_restore.source") cat -- "$FAKE_DIR/restore-source" || exit 1 ;;
  "select pg_database_size('dispatch')") echo "${FAKE_RESTORED_BYTES:-10737418240}" ;;
  "select to_char(now() at time zone 'UTC', "*) date -u +%Y-%m-%dT%H:%M:%S.%3NZ ;;
  # shellcheck disable=SC2086 # FAKE_NEIGHBOUR_DBS is a list of names, one a line here
  "select datname from pg_database where datname like"*) [ -z "${FAKE_NEIGHBOUR_DBS:-}" ] || printf '%s\n' $FAKE_NEIGHBOUR_DBS ;;
  # FAKE_DROP_HELD: each neighbour database's first drop fails with this error, as while another holds it.
  'drop database "loadtest_neighbour_'*)
    held=${sql#*\"} && held=$FAKE_DIR/drop-held-${held%%\"*}
    if [ -n "${FAKE_DROP_HELD:-}" ] && [ ! -e "$held" ]; then
      : >"$held"
      echo "ERROR:  $FAKE_DROP_HELD" >&2
      exit 1
    fi
    ;;
  "select datname from pg_database order by 1") printf '%s\n' cloudsqladmin dispatch postgres template0 template1 ;;
  "select name || '=' || current_setting(name) from pg_settings")
    printf '%s\n' work_mem=4MB "track_io_timing=${FAKE_TRACK_IO_TIMING:-on}" max_connections=1000 effective_cache_size=45GB shared_buffers=20480MB
    ;;
  "select name || '=' || setting from pg_settings") printf '%s\n' track_io_timing=on "max_wal_size=${FAKE_MAX_WAL_SIZE:-16384}" work_mem=4096 ;;
  "select extname || '=' || extversion from pg_extension order by 1") printf '%s\n' pg_stat_statements=1.11 vector=0.8.1 ;;
  "select l.relation::regclass from pg_locks "*)
    running=$(cat -- "$FAKE_DIR/before-running" 2>/dev/null) || running=""
    if [ -n "$running" ]; then
      body=$(cat -- "$running" 2>/dev/null) || body=""
      if [[ $body =~ alter\ table\ ([a-z_]+) ]]; then
        echo "${BASH_REMATCH[1]}"
        echo waits >"$FAKE_DIR/before-lock"
      elif [[ $body =~ create\ index\ concurrently\ [a-z0-9_]+\ on\ ([a-z_]+) ]]; then
        echo "${BASH_REMATCH[1]}"
        echo taken >"$FAKE_DIR/before-lock"
      fi
      : >"$FAKE_DIR/before-probed"
    fi
    ;;
  "begin; set local lock_timeout = '1s'; lock table "*)
    if [ -n "${FAKE_BEFORE_LOCK_ERROR:-}" ]; then
      echo 'ERROR:  permission denied for table embeddings' >&2
      exit 1
    elif [ "$(cat -- "$FAKE_DIR/before-lock" 2>/dev/null)" = waits ]; then
      echo 'ERROR:  canceling statement due to lock timeout' >&2
      exit 1
    fi
    ;;
  "select ic.relname from pg_inherits"*) printf '%s\n' meaning_vectors_p0_hnsw meaning_vectors_p1_hnsw meaning_vectors_p1_issue_hnsw catalog_document_graph ;;
  # The dump's snapshot a clone of a prepared copy holds (derive's read of its restore record).
  "select record->>'snapshot_time' from loadtest_restore.source") echo "${FAKE_DERIVE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" ;;
  # The meaning_vectors fill's row (prepare's PREPARE_FILL_SQL): FAKE_FILL_STATE where set, else
  # filling at the first read and done at every later one, so prepare's wait reads it again.
  "select case when done then 'done'"*)
    if [ -e "$FAKE_DIR/fill-paused-after-multiply" ] && [ ! -e "$FAKE_DIR/fill-resumed" ]; then
      echo paused
      exit 0
    fi
    if [ -n "${FAKE_FILL_STATE:-}" ] && [ ! -e "$FAKE_DIR/fill-resumed" ]; then
      echo "$FAKE_FILL_STATE"
    elif [ -f "$FAKE_DIR/fill-read" ]; then
      echo done
    else
      : >"$FAKE_DIR/fill-read"
      echo filling
    fi
    ;;
  "update public.meaning_vectors_fill set backup_ref = "*)
    if [ -e "$FAKE_DIR/fill-paused-after-multiply" ] && [ -n "${FAKE_FILL_RESUME_FAIL_AFTER_MULTIPLY:-}" ]; then
      echo 'ERROR: permission denied for table meaning_vectors_fill' >&2
      exit 1
    fi
    [ -z "${FAKE_FILL_RESUME_FAIL:-}" ] || { echo 'ERROR: permission denied for table meaning_vectors_fill' >&2; exit 1; }
    : >"$FAKE_DIR/fill-resumed"
    echo filling
    ;;
  "select to_regclass('public.search_items_search_next') is not null, to_regclass('public.search_items_search_old') is not null")
    case ${FAKE_SEARCH_LEFT:-} in
      old) echo 'f|t' ;;
      *) echo 'f|f' ;;
    esac
    ;;
  "select to_regclass('public."*") is not null")
    table=${sql#*public.}
    table=${table%%\'*}
    if [[ " ${FAKE_READY_ABSENT:-} " == *" $table "* ]]; then echo f; else echo t; fi
    ;;
  "with parts as ("*)
    echo "${FAKE_READY_GRAPHS:-ready}"
    ;;
  "with missing as ("*)
    echo "${FAKE_READY_RESIDENCY:-ready}"
    ;;
  "with names as ("*)
    if [ "${FAKE_SEARCH_INDEX:-}" = none ]; then echo pending:search_items_search; else echo "${FAKE_READY_SEARCH:-ready}"; fi
    ;;
  "select case when coalesce(bool_and(done and not paused)"*)
    if [ "${FAKE_FILL_STATE:-}" = paused ] && [ ! -e "$FAKE_DIR/fill-resumed" ]; then echo pending:meaning_vectors_fill; else echo ready; fi
    ;;
  "select case when coalesce(bool_and(done)"* | "select case when exists (select from public.search_word_projects where listed)"*)
    echo "${FAKE_READY_COUNTS:-ready}"
    ;;
  "select (select count(*) from pg_locks "*)
    case ${FAKE_SEARCH_BUILD:-}:$(cat -- "$FAKE_DIR/search-build-reads" 2>/dev/null || echo 0) in
      never:* | runs:[013]) echo '1|1' ;;
      *) echo '0|0' ;;
    esac
    ;;
  "select pg_get_indexdef(to_regclass('public.search_items_search'))")
    case ${FAKE_SEARCH_INDEX:-}:${FAKE_SEARCH_BUILD:-} in
      none:*) echo ;;
      *:runs) echo 'CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)' ;;
      *) echo 'CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)' ;;
    esac
    ;;
  # The related checks of a measured window as psql's one JSON document: of five rows, one in the
  # warm-up before the fake step's window (meta.json's 2026-10-28T10:00:00Z to 10:01:00Z), two in
  # it, one at its end and one in a later step, those the statement's created_at bounds hold (at or
  # after its >= bound, before its < or at or before its <= bound), a bound it does not give
  # holding every row, as Postgres reads the statement.
  *" from related_checks r where "*)
    rc_lo=$(sed -n "s/.*r\.created_at >= '\([^']*\)'.*/\1/p" <<<"$sql")
    read -r rc_op rc_hi < <(sed -n "s/.*r\.created_at \(<=\{0,1\}\) '\([^']*\)'.*/\1 \2/p" <<<"$sql") || :
    jq -cn --arg lo "$rc_lo" --arg op "${rc_op:-}" --arg hi "${rc_hi:-}" '
      def t: sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601;
      [["5f0c-warm", "2026-10-28T09:59:59.5+00:00", "LGA", "found", 12.5, false, null],
       ["5f0c-in-1", "2026-10-28T10:00:00+00:00", "LGA", "none", null, true, "slot_wait"],
       ["5f0c-in-2", "2026-10-28T10:00:59.5+00:00", "LGB", "found", 7, false, null],
       ["5f0c-end", "2026-10-28T10:01:00+00:00", "LGA", "found", 3, false, null],
       ["5f0c-later", "2026-10-28T10:30:00+00:00", "LGB", "found", 4, false, null]] as $all
      | {columns: ["id", "created_at", "project_key", "outcome", "cross_project_ms", "cross_project_dropped", "cross_project_drop_reason"],
         rows: [$all[] | select(($lo == "" or (.[1] | t) >= ($lo | t))
           and ($hi == "" or (if $op == "<=" then (.[1] | t) <= ($hi | t) else (.[1] | t) < ($hi | t) end)))]}'
    ;;
  # The recall pod's readiness read (RECALL_READY_SH), as Postgres answers it: the fill not done for
  # the first FAKE_RECALL_FILL_POLLS reads (FAKE_DIR/recall-ready-polls counts them) and done after,
  # then each key column of each valid btree index the instance holds: FAKE_DIR/recall-indexes where
  # the part wrote one, else the four pass indexes under the names Postgres gives them.
  "select 'fill', "*)
    polls=$(($(cat -- "$FAKE_DIR/recall-ready-polls" 2>/dev/null || echo 0) + 1))
    echo "$polls" >"$FAKE_DIR/recall-ready-polls"
    if ((polls > ${FAKE_RECALL_FILL_POLLS:-0})); then echo 'fill|true|||'; else echo 'fill|false|||'; fi
    if [ -f "$FAKE_DIR/recall-indexes" ]; then
      cat -- "$FAKE_DIR/recall-indexes"
    else
      printf '%s\n' 'key|issues|issues_project_key_status_idx|1|project_key' 'key|issues|issues_project_key_status_idx|2|status' \
        'key|search_items|search_items_project_key_kind_expr_idx|1|project_key' 'key|search_items|search_items_project_key_kind_expr_idx|2|kind' \
        "key|search_items|search_items_project_key_kind_expr_idx|3|(author ->> 'id'::text)" \
        'key|search_items|search_items_project_key_kind_issue_key_idx|1|project_key' 'key|search_items|search_items_project_key_kind_issue_key_idx|2|kind' \
        'key|search_items|search_items_project_key_kind_issue_key_idx|3|issue_key' \
        'key|search_items|search_items_project_key_kind_written_at_idx|1|project_key' 'key|search_items|search_items_project_key_kind_written_at_idx|2|kind' \
        'key|search_items|search_items_project_key_kind_written_at_idx|3|written_at'
    fi
    ;;
  # 114 is the test manifest's seed.migration.
  "select max(version) from schema_migrations") echo "${FAKE_SEED_MIGRATION:-114}" ;;
  "select to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null")
    if [ -n "${FAKE_SEED_OLD_IDS:-}" ]; then echo t; else echo f; fi
    ;;
  "begin; alter table loadtest.replay_ids set schema public;"*) : >"$FAKE_DIR/seed-ids-moved" ;;
  "select to_regnamespace('loadtest') is null") echo t ;;
  # The fake loadgen replay-creator-sql's statement.
  "-- replay fixture preparation "*)
    changed=1
    [ "${FAKE_FIXTURE:-}" != unverified ] || changed=0
    jq -cn --arg sha "${sql#-- replay fixture preparation }" --argjson n "$changed" \
      '{ran: true, seed_dump_sha256: $sha, project: "LINUX", person: "person-seed", events_changed: $n}'
    ;;
esac
case $file in
  */mark.sql)
    if [ -f "$FAKE_DIR/copy-marker" ] || [ -s "$FAKE_DIR/neighbour-runs" ] || [ -n "${FAKE_MARK_OTHER_DB:-}" ]; then
      echo "psql:$file:17: ERROR:  refusing to mark: not this copy's address, another database or session, no pg_read_all_stats, or already marked" >&2
      exit 3
    fi
    for a in "$@"; do [[ $a != copy_instance=* ]] || printf '%s\n' "${a#copy_instance=}" >"$FAKE_DIR/copy-marker"; done
    exit 0
    ;;
  */guard.sql)
    [ -z "${FAKE_GUARD_REFUSE_MARKED:-}" ] && [ -f "$FAKE_DIR/copy-marker" ] && [[ " $* " =~ \ neighbour_prefix=[^\ ] && " $* " =~ \ instance_prefix=[^\ ] ]] && exit 0
    echo "psql:$file:11: ERROR:  refusing: not the marked copy" >&2
    exit 3
    ;;
  # The index swap's putting main's index back: its three statements timed by \timing, then its read,
  # main's definition, valid.
  */swap-index.sql)
    printf '%s\n' 'Timing is on.' 'Time: 2.110 ms' 'Time: 1180123.456 ms (19:40.123)' 'Time: 0.912 ms' \
      'CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)|t'
    exit 0
    ;;
esac
if [ -n "$file" ]; then
  if [[ $file == */before-multiply-*.sql ]]; then
    rm -f -- "$FAKE_DIR/before-probed" "$FAKE_DIR/before-lock"
    printf '%s' "$file" >"$FAKE_DIR/before-running"
    for _ in $(seq 100); do
      [ ! -f "$FAKE_DIR/before-probed" ] || break
      read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
    done
    rm -f -- "$FAKE_DIR/before-running"
  fi
  if [ -n "${FAKE_SQL_FILE_FAIL:-}" ]; then
    echo "psql:$file:1: ERROR:  relation \"embeddings_missing\" does not exist" >&2
    exit 3
  fi
  echo 'CREATE INDEX'
fi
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

readonly argument_limit=100000 long_arguments=$tmp/long-arguments argument_checks=$tmp/argument-checks
cat >"$tmp/argument-check" <<EOF
argument_before=
for argument do
  [ \${#argument} -le $argument_limit ] || {
    printf '%s was given an argument of %s bytes, after "%.60s"\n' "\${0##*/}" \${#argument} "\$argument_before" >>"$long_arguments"
    echo "\${0##*/}: Argument list too long" >&2
    exit 126
  }
  argument_before=\$argument
done
EOF
sed -i "1a . '$tmp/argument-check'" "$bin"/*
mkdir -- "$argument_checks"
check_arguments_of() {
  local dir name
  local -A named=()
  for name in "$@"; do named[$name]=1; done
  while IFS= read -r -d : dir; do
    for name in "${!named[@]}"; do
      [ -f "$dir/$name" ] && [ -x "$dir/$name" ] || continue
      printf '#!/bin/sh\n. %q\n[ ! -x %q ] || exec %q "$@"\nexec %q "$@"\n' "$tmp/argument-check" "$bin/$name" "$bin/$name" "$dir/$name" >"$argument_checks/$name"
      unset "named[$name]"
    done
  done <<<"$real_path:"
  chmod +x "$argument_checks"/*
  hash -r
}
check_arguments_of_every_program() {
  local names=()
  mapfile -t names < <(cat -- "$here"/{cluster,shapes,scratch,standins,recall,prewindow,cilane}.sh "$here/../common.sh" | tr -cs 'A-Za-z0-9_.+-' '\n' | sort -u | grep '^[a-z]' | grep -vxE 'bash|env')
  check_arguments_of "${names[@]}"
}
check_arguments_of jq

export FAKE_DIR=$fake FAKE_NS=$ns FAKE_OPEN_DOCS_EMBEDDED=$here/../open-docs-2026-11-30.json
export FAKE_REPLAY_MANIFEST=$here/../replay-2026-10-26.json FAKE_REPLAY_RESIDUAL=$here/replay-residual.md
export LOADTEST_CLUSTER_ROOT=$tmp/root
export POD_UID=00000000-1111-2222-3333-444444444444 LEGION_ISSUE=TEST-1
export PATH="$argument_checks:$bin:$PATH"
unset FAKE_SAMPLE FAKE_CP_GROWING FAKE_LOADGEN_FAIL FAKE_QUIET FAKE_STORED_ORDER \
  FAKE_FAST_SLEEP FAKE_TYPING_RC \
  FAKE_PG_DF_SEQ FAKE_PG_DF_DELAY FAKE_RC_UNTIL_STOP FAKE_RC_UNTIL_KILL \
  FAKE_RUNNER_EXEC_FAIL FAKE_RUNNER_EXEC_FAIL_AT_STOP FAKE_RUNNER_EXEC_FAIL_AT_KILL FAKE_RUNNER_EXEC_FAIL_AT_START \
  FAKE_SLEEP_GATE FAKE_SLEEP_GATE_SECONDS FAKE_SLEEP_GATE_FROM FAKE_SLEEP_HOLD FAKE_SAMPLER_LOOKUP_GATE FAKE_DRIVING_SAMPLED \
  FAKE_IDENTITY_ANSWER FAKE_LISTENER_NO_PRINCIPAL FAKE_MINT_TOKEN FAKE_LOADGEN_NO_MINT FAKE_DAEMON_START_NAPS \
  FAKE_DRIVE_HOLD FAKE_DRIVE_SAMPLED FAKE_DRIVE_UNTIL_TERM FAKE_DRIVE_NO_HOLD FAKE_DRIVE_RC FAKE_DRIVE_LOST FAKE_DRIVE_LOST_ON FAKE_JUDGE_RC FAKE_METADATA_FAIL \
  FAKE_DRIVE_POD_WAIT_POLLS FAKE_REPLAY_NULL_DEFAULT FAKE_UV_FETCH \
  FAKE_MIGRATE FAKE_MIGRATE_IMAGE FAKE_MIGRATE_POLLS FAKE_MIGRATE_FAIL FAKE_MIGRATE_POD_GONE FAKE_NO_FINAL_METRICS_IMAGE FAKE_BUILD_SETTINGS FAKE_NO_ROLES FAKE_READYZ_MISSING FAKE_RC_FAIL_JOB \
  CLUSTER_TEST_OVERRIDE CLUSTER_TEST_JQ_FAULT FAKE_KILL_REMOVES FAKE_KILL_REPLACES CLUSTER_TEST_REFUSE \
  FAKE_HUB_DF_DIR FAKE_HUB_DF_FAIL FAKE_HUB_PVCS FAKE_RUN_OBJECTS_FAIL FAKE_EVENTS_FAIL \
  FAKE_POD_WATCH_FAIL FAKE_POD_WATCH_ERROR FAKE_SAMPLE_FILTER_REFUSE FAKE_DELIVERY_SETTINGS_FAIL \
  FAKE_SCRATCH_SQL_FAIL FAKE_SCRATCH_CLONES_LOST FAKE_SCRATCH_LOG_LOST FAKE_EXEC_DROPPED FAKE_SCRATCH_ADDRESS FAKE_HNSW FAKE_HNSW_M1_MISSING FAKE_COPY_MULTIPLE FAKE_JUDGE_INPUT_FAIL FAKE_NETWORK_FAIL FAKE_SESSIONS FAKE_SQL_FILE_FAIL FAKE_SEARCH_P95 \
  FAKE_NEIGHBOUR_DBS FAKE_DROP_HELD FAKE_GRAPH_COLD FAKE_GRAPH_COLD_PREWARM FAKE_PREWARM_RATE_NONE FAKE_GRAPH_LATE FAKE_GRAPH_STALL_BAD FAKE_GRAPH_UNMEASURED FAKE_FILL_STATE FAKE_SEARCH_BUILD FAKE_SEARCH_INDEX FAKE_SEARCH_LEFT \
  FAKE_GRAPH_HOLD FAKE_YIELD_AT_CURRENT FAKE_SCRATCH_TRACK_IO FAKE_MAX_WAL_SIZE FAKE_HUB_STREAMS FAKE_GRAPH_TAKES FAKE_CALIBRATE_PROFILE \
  FAKE_CI_LANE FAKE_CI_LANE_VIEW FAKE_CI_LANE_OWNERS FAKE_CI_LANE_FAIL FAKE_CI_LANE_SERVE_READS FAKE_CI_LANE_BACKFILL_RUNS \
  FAKE_CI_BACKFILL_RC FAKE_CI_LANE_EMPTY_BY_WINDOW FAKE_CI_LANE_MODE_BY_WINDOW FAKE_CI_LANE_GUARD FAKE_FIXTUREBUCKETS_FAIL \
  FAKE_HEALTHZ_COMMIT FAKE_CI_REPAIRS LOADTEST_CLUSTER_COMMIT FAKE_DRIVE_PARTIAL FAKE_SETTINGS FAKE_ROUND_TRIP_LOST \
  FAKE_NO_PROBE_PROJECTS FAKE_PRIVATE_PROJECT FAKE_REAL_LOADGEN FAKE_STALL_LINES FAKE_HANDOVER_FAIL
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
      pod("postgres-0"; "postgres"; [c("postgres")]),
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
  rm -f -- "$fake/lock.json" "$fake/applied.yaml" "$fake/created.yaml" "$fake/kubectl.log" "$fake/jq-argv.log" "$fake/seeded" "$fake/runner-starts" "$fake/runner-credentials" "$fake/loadgen.log" \
    "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls" "$fake/rc-kill-polls" "$fake/df-seq" \
    "$fake/sleep.log" "$fake/replay-template" "$fake/pod-dump" \
    "$fake/stored-order.log" "$fake/go-dispatch.log" "$fake/go-browsertype.log" "$fake/git.log" \
    "$fake/go-dispatch-tree.log" "$fake/go-subcommands.go" "$fake/runner-exec-fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/lock-get-started" "$fake/lock-get-go" \
    "$fake/fixturebuckets.log" "$fake/fixture-marker" "$fake/applies-ok.log" "$fake/allow-batched" \
    "$fake/identity-probes" "$fake/identity-probe-times" "$fake/identity-answers" "$fake/mint-help.log" "$fake/clock" \
    "$fake"/served-* "$fake/legion-settings-runs" "$fake/legion-publishing" "$fake/delivery-settings-runs" \
    "$fake/naps.log" "$fake/daemon-start-holds" "$fake/daemon-start-releases" \
    "$fake/guard-runs" "$fake/rank-clone-runs" "$fake/rank-clone-done" "$fake/copy-full-failed" "$fake/reuse-checks" \
    "$fake/drive-job.log" "$fake/drive-credentials" "$fake/drive-term" "$fake/drive-term-at" "$fake/drive-pod-wait-polls" "$fake/drive-lost" "$fake/drive-end" \
    "$fake/pods.role.drive.json" "$fake/cgroup-merge-roles.log" \
    "$fake/pods.role.restore.json" "$fake/restore-job.log" "$fake/restore-runs" "$fake/restore-stdin" "$fake/restore-source" "$fake/pod-cpu.log" "$fake"/podlog.* "$fake"/followlog.* "$fake"/livelog.* \
    "$fake/dispatch-delete.log" "$fake/replay-ids-move.sql" "$fake/fixture-preparation.sql" "$fake/mix-credentials-runs" \
    "$fake"/job.migrate-* "$fake/jobs.yaml" "$fake/job-events.log" "$fake/term-sent" "$fake/seed-migrated" "$fake/runner-running" \
    "$fake/run-objects.json" "$fake/events.json" "$fake/upkeep-runs" \
    "$fake"/sq.*.yaml "$fake/scratch-sql.yaml" "$fake/scratch-sql-calls" "$fake/scratch-sql-events" "$fake/failover-logins" "$fake/psql-runs" "$fake/pod-calls" \
    "$fake/cloudsql-dispatch-db" "$fake/hnsw-runs" "$fake/prewarm-runs" "$fake/job-files-runs" "$fake/judge-input-runs" "$fake/runner-cps" "$fake/kept-periods.json" \
    "$fake/neighbour-runs" "$fake/graph-runs" "$fake/graph-stall-logs" "$fake/fill-read" "$fake/fill-resumed" "$fake/fill-paused-after-multiply" "$fake/search-build-reads" "$fake/named.yaml" "$fake"/*-lock.json "$fake/mark-ready-runs" \
    "$fake/before-probed" "$fake/before-running" "$fake/before-lock" "$fake"/catalog.*.yaml "$fake/catalog-events" \
    "$fake"/recall.* "$fake/recall-events" "$fake/recall-ready-polls" "$fake/recall-indexes" "$fake"/secret.*.json "$fake/steps-current" "$fake/copy-marker" \
    "$fake/ci-lane" "$fake/ci-lane-reads" "$fake/ci-lane-calls" "$fake/ci-lane-evidence" "$fake/ci-backfill-runs" "$fake/ci-backfill-polled" \
    "$fake/github-fake-admin" "$fake/listener-copies" "$fake/listener-verify" "$fake/fixturebuckets-runs" "$fake/ci-lane-guarded" \
    "$fake/ci-backfill-pod.json" "$fake/ci-backfill-pod.log" "$fake/pods.role.ci-backfill.json" "$fake/git-head" "$fake/git-main-ref" \
    "$fake/ci-lane-id" "$fake/ci-repairs-reads" "$fake/calibrate-handed" "$fake/round-trips" "$fake/probe-visibility"
  rm -rf -- "$fake/runner" "$fake/bundle-fixture" "$fake/drive" "$fake/restore" "$fake"/recall-cm.* "$fake"/recall-work.* "$fake/graph-jobs" "$fake/window-end-files"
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
  pod_field metadata/labels/theorem.dev/omp-session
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

manifest_deadlines() {
  awk '$0 == "---" { n = 0; next }
    ++n == 1 { m = ($1 == "#" && $2 ~ /^[a-z-]+\.yaml:$/) ? substr($2, 1, length($2) - 1) : "" }
    m == "" && $0 == "  name: runner" { m = "runner.yaml" }
    m != "" && $1 == "activeDeadlineSeconds:" { print m, $2; m = "" }' "$@" | sort -u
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

readonly cluster_test_static_parts=" start-sites all-flags seed-fetch shape-refusals prepare-seed-refusals replay-mix-schedule-refusals long-histories "
check_part_end() {
  local label=$1 mark=$2 fake_dir=$3 check_pid=$BASHPID scan=$3/part-processes count
  marked_processes_gone term >/dev/null || true
  wait_for "the remaining processes of part $label to end (PIDs at the last poll)" marked_processes_gone wait
  [ ! -s "$long_arguments" ] || fail "part $label: a program was given an argument over $argument_limit bytes, near the $((128 * 1024)) that the kernel takes; pass it by a file or standard input"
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
FAKE_UNPUBLISHED_COMMIT="$commit_ok" run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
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
  for gone in "-token " "-listener-token " "-pg "; do
    [[ "$start " != *" $gone"* ]] || fail "loadgen $job is still given ${gone% } as a value: $start"
  done
  job_credentials "$job"
done
no_credential_in_args
pass "seed's loadgen jobs read the copy's credentials from files of mode 600 the runner writes for each job alone and removes when it ends, and no kubectl call carries one"

run_cluster step --namespace "$ns" smoke 1 --duration 1m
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
FAKE_STORED_ORDER=nosummary run_cluster replay --namespace "$ns" r16
((RC == 0)) || fail "replay r16 exited $RC"
jq -e --argjson k "$checker" '. == $k + {exit: 1, since: "2026-10-28T10:00:00Z", documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null, evidence: []}' \
  "$run_dir/steps/r16/stored-order.json" >/dev/null || fail "a stored-order run with no summary line does not record null counts: $(cat "$run_dir/steps/r16/stored-order.json" 2>/dev/null)"
grep -qF 'stored-order: open database: failed to connect' "$run_dir/steps/r16/stored-order.txt" || fail "stored-order.txt does not hold the command's standard error"
[ "$(grep -c -- "^-n $ns cp $run_dir/envoy-dispatch $runner_pod:/work/envoy-dispatch " "$fake/kubectl.log")" = 1 ] ||
  fail "envoy-dispatch was copied into the runner again although the runner held it since up"
! grep -rlF -- "$pg_password" "$run_dir"/steps/*/stored-order.txt "$run_dir"/steps/*/stored-order.json || fail "a stored-order file holds the Postgres password"
start=$(grep '^replay-r16 ' "$fake/runner-starts") || fail "replay r16 started no loadgen run in the runner"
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
OMP_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-memory 21Gi
((RC == 0)) || fail "up --dispatch-memory 21Gi exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run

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
    "theorem.dev/omp-session: \"$session_id\""; do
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

mark=$(wc -l <"$fake/kubectl.log")
odir=$run_dir/steps/od-pass
FAKE_DRIVE_SAMPLED=$odir/drive-cgroup.jsonl run_cluster open-docs --namespace "$ns" od-pass --multiple 2 --warmup 1m --duration 2m --updates-per-minute 0.5
((RC == 0)) || fail "open-docs od-pass exited $RC"
[ ! -e "$odir/step-failed.json" ] || fail "a drive that ended on its own left a step failure: $(cat "$odir/step-failed.json")"
job=$(job_doc)
for want in 'kind: Job' '  activeDeadlineSeconds: 1980' '          command: [sleep, "1980"]'; do
  grep -qxF -- "$want" <<<"$job" || fail "open-docs created no Job of the drive's deadline (1m + 2m + 30 min) with '$want': $job"
done
for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
  "theorem.dev/omp-session: \"$session_id\""; do
  [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "the drive's Job and its pod do not both carry '$want': $job"
done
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

(
  source "$cluster"
  RUN_DIR=$tmp/readiness-units
  mkdir -p "$RUN_DIR/logs"
  PREPARE_FILL_SECONDS=60 PREPARE_FILL_POLL_SECONDS=30
  now() { cat "$RUN_DIR/clock"; }
  sleep() { echo "$(( $(now) + $1 ))" >"$RUN_DIR/clock"; }
  restore_delete() { :; }
  sql_pod_psql() {
    printf '%s\n' "$*" >>"$RUN_DIR/queries"
    if [[ $* == *"to_regclass("* ]]; then
      printf '%s\n' "${READY_TABLES:-t|t}"
    elif [ -f "$RUN_DIR/pending" ]; then
      cat "$RUN_DIR/pending"
      [ "${READY_SETTLES:-}" != yes ] || rm -f "$RUN_DIR/pending"
    else
      echo ready
    fi
  }
  for stage in graphs residency search word-counts bm25-counts; do
    echo 0 >"$RUN_DIR/clock"
    echo "pending:$stage" >"$RUN_DIR/pending"
    READY_SETTLES=yes copy_ready_wait "$stage" "select '$stage'" 60 unit >"$RUN_DIR/control" 2>&1 ||
      fail "$stage readiness did not accept its settled control: $(cat "$RUN_DIR/control")"
    [ "$(cat "$RUN_DIR/clock")" = 30 ] || fail "$stage readiness did not read again after its pending state"
    echo 0 >"$RUN_DIR/clock"
    echo "pending:$stage" >"$RUN_DIR/pending"
    rc=0
    (copy_ready_wait "$stage" "select '$stage'" 60 unit) >"$RUN_DIR/refusal" 2>&1 || rc=$?
    ((rc == 1)) && grep -qF "$stage" "$RUN_DIR/refusal" && grep -qF "60 s" "$RUN_DIR/refusal" ||
      fail "$stage readiness did not refuse at its bound with the pending reason: $(cat "$RUN_DIR/refusal")"
    [ "$(cat "$RUN_DIR/clock")" = 60 ] || fail "$stage readiness ran past its bound"
  done
  rm -f "$RUN_DIR/pending"
  echo 0 >"$RUN_DIR/clock"
  rc=0
  (READY_TABLES=f copy_ready_optional residency "meaning_vectors_residency meaning_vectors_residency_epochs" 'select residency' 60 unit) >"$RUN_DIR/absent" 2>&1 || rc=$?
  ((rc == 0)) && grep -qF 'is absent: no public.meaning_vectors_residency' "$RUN_DIR/absent" ||
    fail "missing residency was not reported as absent: $(cat "$RUN_DIR/absent")"
  sql_pod_psql() { echo 'ERROR: permission denied for table meaning_vectors' >&2; return 1; }
  rc=0
  (copy_ready_wait graphs 'select graphs' 60 unit) >"$RUN_DIR/read-error" 2>&1 || rc=$?
  ((rc == 1)) && grep -qF 'permission denied' "$RUN_DIR/read-error" ||
    fail "a refused readiness read was mistaken for ready or pending: $(cat "$RUN_DIR/read-error")"
) || exit 1
pass "each copy readiness stage waits for its settled control, refuses pending work at its own bound, and reports a failed database read"

(
  source "$cluster"
  RUN=copy-count-control RUN_DIR=$tmp/fill-count-units COPY_DIR=/work/copy
  mkdir -p "$RUN_DIR"
  runner_exec() {
    [ "$FILL_CONTROL" != missing ] || return 1
    jq -cn --arg bad "$FILL_CONTROL" '
      {copy_id:"copy-count-control",fill:"search_items",expected:{ask:2,comment:3,document:5,issue:7,message:11}}
      | .actual = .expected
      | if $bad == "mismatch" then .actual.issue = 6
        elif $bad == "kind-missing" then del(.actual.message)
        elif $bad == "foreign" then .copy_id = "another-copy" else . end'
  }
  for FILL_CONTROL in settled missing mismatch kind-missing foreign; do
    rc=0
    (copy_fill_counts_check) >"$RUN_DIR/$FILL_CONTROL.log" 2>&1 || rc=$?
    if [ "$FILL_CONTROL" = settled ]; then
      ((rc == 0)) || fail "matching fill counts were refused: $(cat "$RUN_DIR/$FILL_CONTROL.log")"
    else
      ((rc == 1)) && grep -qF 'no server was started' "$RUN_DIR/$FILL_CONTROL.log" ||
        fail "$FILL_CONTROL fill counts were accepted: $(cat "$RUN_DIR/$FILL_CONTROL.log")"
      if [ "$FILL_CONTROL" = mismatch ]; then
        grep -qF 'issue' "$RUN_DIR/$FILL_CONTROL.log" || fail "a mismatched count does not name issue"
      elif [ "$FILL_CONTROL" = kind-missing ]; then
        grep -qF 'message' "$RUN_DIR/$FILL_CONTROL.log" || fail "a missing count does not name message"
      fi
    fi
  done
  for env in '{"DISPATCH_MEANING_VECTOR_ARMS":"off","DISPATCH_SEARCH_HEDGE_AFTER":"1s"}' '{"DISPATCH_MEANING_VECTOR_ARMS":"on"}'; do
    dispatch_env_compatible "$env" unit
  done
  rc=0
  (dispatch_env_compatible '{"DISPATCH_MEANING_VECTOR_ARMS":"on","DISPATCH_SEARCH_HEDGE_AFTER":"1s"}' unit) >"$RUN_DIR/incompatible.log" 2>&1 || rc=$?
  ((rc == 1)) && grep -qF 'cannot be combined' "$RUN_DIR/incompatible.log" ||
    fail "vector arms and a search hedge were accepted together"
) || exit 1
pass "fill counts require all five exact counts of this copy; vector arms accept no search hedge"

(
  source "$cluster"
  CMD=copy STATE=$tmp/image-migration-control.json
  printf '%s\n' '{"images":{"dispatch":"example/image"},"restore":{"dump_prefix":"dump/"}}' >"$STATE"
  rc=0
  (copy_image_migration_require dispatch) >"$tmp/image-migration-refusal" 2>&1 || rc=$?
  ((rc == 1)) && grep -qF 'no recorded successful migrate step' "$tmp/image-migration-refusal" ||
    fail "a restored dump without a migration record was accepted: $(cat "$tmp/image-migration-refusal")"
) || exit 1
pass "a restored dump without successful image migration proof refuses before copy writes"

(
  source "$cluster"
  CMD=prepare STATE=$tmp/seed-fill-control.json RUN_DIR=$tmp/seed-fill-control
  mkdir -p "$RUN_DIR/logs"
  printf '%s\n' '{"restore":{"kind":"seed"}}' >"$STATE"
  copy_guard() { :; }
  sql_pod_up() { :; }
  sql_pod_psql() { echo paused; }
  restore_delete() { :; }
  rc=0
  (prepare_fill) >"$RUN_DIR/refusal" 2>&1 || rc=$?
  ((rc == 1)) && grep -qF 'meaning_vectors fill is paused' "$RUN_DIR/refusal" &&
    grep -qF 'no server was started' "$RUN_DIR/refusal" ||
    fail "a paused seed fill was not refused: $(cat "$RUN_DIR/refusal")"
) || exit 1
pass "a paused seed fill is refused without starting a server"

(
  source "$cluster"
  RUN=writer-control RUN_DIR=$tmp/prepare-writer STATE=$tmp/prepare-writer/state.json COPY_DIR=/work/copy
  mkdir -p "$RUN_DIR"
  printf '%s\n' '{"restore":{"snapshot":"snapshot","build_started_at":"started"},"dispatch_env":{"DISPATCH_EXAMPLE":"on"},"fill_resumes":{"source":{"backup_ref":"gs://example/dump/"}}}' >"$STATE"
  printf '%s\n' '{"name":"example-instance"}' >"$RUN_DIR/instance.json"
  printf '%s\n' 'select true' >"$RUN_DIR/guard.sql"
  OPT[guard-sql]=$RUN_DIR/guard.sql
  SCRATCH_STEPS='[]' SCRATCH_SIZE=42 PREPARE_SEED_FIXTURE=null PREPARE_GRAPH_BUILD_TIMEOUT=2h PREPARE_DISK='{"bytes":42}'
  SCRATCH_SETTINGS='{"track_io_timing":"on"}' SCRATCH_TRACK_IO='{"after":"on"}' PREPARE_LARGEST_GRAPH=null PREPARE_LARGEST_GRAPH_NOTE=""
  PREPARE_SEARCH_INDEX='CREATE INDEX example' SCRATCH_FROZEN_AT=frozen PREPARE_MARK='{"sha256":"mark"}'
  PREPARE_GUARD_BEFORE=refused PREPARE_GUARD_AFTER=passed PREPARE_SEARCH_NEXT=f PREPARE_SEARCH_OLD=f
  jq -cn '{payload:("x" * 150000)}' >"$RUN_DIR/payload.json"
  PREPARE_GRAPH_DROP=$(cat "$RUN_DIR/payload.json")
  PREPARE_SEARCH_BUILD=$PREPARE_GRAPH_DROP PREPARE_BEFORE_WRITES="[$PREPARE_GRAPH_DROP]"
  PREPARE_DATABASES='["dispatch","postgres"]'
  copy_image_migrated() { return 1; }
  runner_put() { :; }
  runner_exec() { :; }
  (prepare_ship) >"$RUN_DIR/output.log" 2>&1 ||
    fail "prepare's writer rejected an oversized report: $(cat "$RUN_DIR/output.log")"
  jq -e --slurpfile payload "$RUN_DIR/payload.json" '
    .meaning_graphs_dropped == $payload[0] and .search_index_build == $payload[0]
      and .before_multiply == [$payload[0]] and .database_size_bytes == 42
      and .databases_before_neighbours == ["dispatch","postgres"]
      and .dispatch_env == {"DISPATCH_EXAMPLE":"on"}' "$RUN_DIR/prepare.json" >/dev/null ||
    fail "prepare's writer changed an oversized input"
  PREPARE_SEARCH_BUILD=''
  rc=0
  (prepare_ship) >"$RUN_DIR/empty.log" 2>&1 || rc=$?
  ((rc != 0)) && grep -qF 'PREPARE_SEARCH_BUILD' "$RUN_DIR/empty.log" ||
    fail "prepare's writer accepted an empty JSON input or lost its name: $(cat "$RUN_DIR/empty.log")"
  PREPARE_SEARCH_BUILD='{not-json'
  rc=0
  (prepare_ship) >"$RUN_DIR/malformed.log" 2>&1 || rc=$?
  ((rc != 0)) && grep -qiE 'parse|JSON' "$RUN_DIR/malformed.log" ||
    fail "prepare's writer accepted malformed JSON or lost its cause: $(cat "$RUN_DIR/malformed.log")"
  PREPARE_SEARCH_BUILD=$PREPARE_GRAPH_DROP
  rm -f "$RUN_DIR/instance.json"
  rc=0
  (prepare_ship) >"$RUN_DIR/missing.log" 2>&1 || rc=$?
  ((rc != 0)) && grep -qF 'instance.json' "$RUN_DIR/missing.log" ||
    fail "prepare's writer accepted an unreadable input or lost its path: $(cat "$RUN_DIR/missing.log")"
) || exit 1
pass "prepare's writer preserves oversized JSON and refuses malformed or unreadable inputs"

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
  NS=$ns
  digest=sha256:$(printf '%064d' 7)
  values=(NAMESPACE=loadtest RUN_ID=lt-20261028t120000-abcd STORAGE_CLASS=premium-rwo DISPATCH_NAME=dispatch DISPATCH_ROLE=dispatch DISPATCH_BUILD= "DISPATCH_COMMAND=[/usr/local/bin/envoy-dispatch]"
    "OIDC_ISSUER=http://oidc-issuer.$ns.svc:8080"
    "ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest" "LISTENER_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest"
    "PG_IMAGE=mirror.gcr.io/pgvector/pgvector@$digest" "SOCAT_IMAGE=mirror.gcr.io/alpine/socat@$digest"
    "RUNNER_IMAGE=mirror.gcr.io/library/debian@$digest" "NATS_IMAGE=registry.example.com/hub/nats@$digest")
  mapfile -t -O "${#values[@]}" values < <(pg_tier 16 60 | jq -r '"PG_TIER=\(.tier)", "PG_CPU=\(.cpu)", "PG_MEMORY=\(.memory)",
    (.settings | to_entries[] | "PG_\(.key | ascii_upcase)=\(.value)")')
  values+=(PG_VOLUME=100Gi NATS_CLAIM=114Gi DISPATCH_MEMORY=32Gi "PG_PASSWORD=$(random_hex 24)" "DISPATCH_TOKEN=$(random_hex 32)" "LISTENER_TOKEN=$(random_hex 32)" "SIGNING_KEY=$(random_hex 32)"
    "PUSH_VAPID_KEY=$(printf 'v%.0s' {1..43})"
    "STUB_CHAT_KEY=$(random_hex 32)" "SIGN_IN_CLIENT_SECRET=$(random_hex 32)" SIGN_IN_ISSUER_IP=10.96.0.77 FILE_STORE_IP=10.96.0.78 "STUB_BROKER_KEY=$(random_hex 32)" LEGION_STATE_TOKEN_URLS=
    "ACCOUNT_JWT=fake-jose-header.fake-claims.fake-signature" "OIDC_KEY_ID=$(printf 'k%.0s' {1..43})"
    "OIDC_KEY_X=$(printf 'x%.0s' {1..43})" "OIDC_KEY_Y=$(printf 'y%.0s' {1..43})"
    "DSN_HOST=postgres.loadtest.svc" DSN_PORT=5432 DSN_LOGIN_SECRET=postgres-credentials DSN_SSLMODE=disable
    DSN_INSTANCE=postgres DSN_DBNAME=dispatch DATABASE_URL_KEY=DATABASE_URL PG_COMPUTE_CLASS=dispatch-scratch-db
    DISPATCH_SERVICE=dispatch DISPATCH_API=true DISPATCH_ROLES= DISPATCH_CPU=16 DISPATCH_REPLICAS=0 DISPATCH_MIGRATE_STEP= DISPATCH_FINAL_METRICS_LOG=1
    DISPATCH_LISTENER_REPLICAS=0 GRACE_SECONDS=35 PRESTOP_SECONDS=5 MIGRATE_NAME=migrate-dispatch MIGRATE_DEADLINE=1800 RUNNER_DEADLINE=43200
    RUNNER_CPU=8 RUNNER_MEMORY=16Gi RUNNER_COMPUTE_CLASS= ENVOY_SERVICE=dispatch-listener)
  mapfile -t -O "${#values[@]}" values < <(probe_values /healthz)
  local deadlines=() dcmd
  for dcmd in prepare derive shape tenfold replay-mix; do deadlines+=("$(CMD=$dcmd JOB_DEADLINE_SECONDS=172800 job_pod_deadline "$RUNNER_DEADLINE_SECONDS")"); done
  deadlines+=("$(CMD=shape JOB_DEADLINE_SECONDS="" job_pod_deadline "$RUNNER_DEADLINE_SECONDS")")
  [ "${deadlines[*]}" = "172800 172800 172800 43200 43200 43200" ] ||
    fail "the pods' deadlines of prepare, derive, shape, tenfold and replay-mix in a Job of 172800 s, and of shape in none, are not the Job's for the campaign's runs and 12 hours for the others: ${deadlines[*]}"
  grep -qx '  activeDeadlineSeconds: 172800' <(render_manifest "$MANIFESTS/runner.yaml" "${values[@]/#RUNNER_DEADLINE=43200/RUNNER_DEADLINE=172800}" OMP_SESSION=) ||
    fail "runner.yaml does not render the run's deadline as the runner Job's activeDeadlineSeconds"
  out=$(render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" OMP_SESSION=)
  [ "$(grep -cx '              ephemeral-storage: 10Gi' <<<"$out")" = 2 ] && grep -qx '            sizeLimit: 8Gi' <<<"$out" ||
    fail "runner.yaml does not size /work at 8Gi within 10Gi of ephemeral storage: $(grep -n 'sizeLimit\|ephemeral-storage' <<<"$out")"
  for setting in "${POOL_SETTINGS[@]}"; do
    values+=("$setting=")
  done
  manifests=(secrets.yaml.tmpl postgres.yaml nats.yaml oidc-issuer.yaml listener.yaml dispatch-listener.yaml dispatch.yaml runner.yaml stub-identity.yaml)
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
  out=$(render_manifest "$MANIFESTS/dispatch-listener.yaml" "${values[@]}") || fail "dispatch-listener.yaml did not render"
  [ "$(grep -cx '              cpu: 500m' <<<"$out")" = 2 ] && [ "$(grep -cx '              memory: 1Gi' <<<"$out")" = 2 ] ||
    fail "dispatch-listener does not request and limit production's 500m CPU and 1Gi memory"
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
    out=$(render_manifest "$MANIFESTS/dispatch-migrate.yaml" "$setting=$value" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") ||
      fail "dispatch-migrate.yaml did not render with $setting=$value"
    ! grep -qF "{name: $setting," <<<"$out" || fail "dispatch-migrate.yaml renders the Deployment's $setting into the migrate Job"
    for m in dispatch.yaml dispatch-migrate.yaml; do
      out=$(render_manifest "$MANIFESTS/$m" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render"
      ! grep -qF "{name: $setting," <<<"$out" || fail "$m renders $setting for a run that sets none"
    done
  done
  for m in dispatch.yaml dispatch-migrate.yaml; do
    out=$(render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782" \
      "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render with the Legion bindings"
    grep -qxF "            - {name: DISPATCH_LEGION_STATE_TOKEN_URLS, value: \"LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782\"}" <<<"$out" ||
      fail "$m renders no binding of each project's bearer to the Legion stand-in"
    out=$(render_manifest "$MANIFESTS/$m" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render"
    ! grep -qF DISPATCH_LEGION_STATE_TOKEN_URLS <<<"$out" || fail "$m renders Legion bindings for a run that binds none"
    ! (render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://legion.legion.svc:13370" \
      "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") >/dev/null 2>&1 || fail "$m rendered a Legion bearer bound to a URL other than the stand-in's"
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
  evictable=$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | grep -v ' "false"$' || true)
  [ "$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | wc -l)" -ge 12 ] ||
    fail "the safe-to-evict census read fewer pods than the manifests make: $(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | tr '\n' ' ')"
  [ -z "$evictable" ] || fail "a pod the manifests make does not carry cluster-autoscaler.kubernetes.io/safe-to-evict: \"false\": $(tr '\n' ' ' <<<"$evictable")"
  out=$(render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 RESTORE_WORK=3Gi RESTORE_EPHEMERAL=4Gi \
    DUMP_BUCKET=example-dump-bucket DUMP_PREFIX=dumps/2026-12-19T03:00:00Z "${values[@]}") || fail "restore.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$out" || fail "restore.yaml keeps a placeholder once rendered"
  [ "$(grep -cx '              ephemeral-storage: 4Gi' <<<"$out")" = 2 ] && grep -qx '            sizeLimit: 3Gi' <<<"$out" ||
    fail "restore.yaml does not size /work and the pod's storage as given: $(grep -n 'sizeLimit\|ephemeral-storage' <<<"$out")"
  grep -qF 'value: "postgres.loadtest.svc"' <<<"$out" &&
    [ "$(grep -c 'name: postgres-credentials' <<<"$out")" = 2 ] &&
    grep -qF 'key: user' <<<"$out" && grep -qF 'key: password' <<<"$out" ||
    fail "the incluster SQL pod lacks its host or Secret-backed login"
  for want in 'serviceAccountName: dispatch-copy-restore' 'driver: gcsfuse.csi.storage.gke.io' \
    'bucketName: example-dump-bucket' 'mountOptions: "implicit-dirs,only-dir=dumps/2026-12-19T03:00:00Z"' \
    'gke-gcsfuse/volumes: "true"' "image: mirror.gcr.io/pgvector/pgvector@$digest" 'activeDeadlineSeconds: 86400'; do
    grep -qF -- "$want" <<<"$out" || fail "restore.yaml does not carry '$want'"
  done
  [ "$(grep -c 'readOnly: true' <<<"$out")" = 2 ] || fail "restore.yaml does not mount the dump read-only, in the pod and the CSI volume"
  [ "$(grep -cx '        dispatch-loadtest/role: restore' <<<"$out")" = 1 ] || fail "the restore Job's pod template carries no role label restore"
  ! (render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 RESTORE_WORK=1Gi RESTORE_EPHEMERAL=2Gi \
    DUMP_BUCKET=example-dump-bucket DUMP_PREFIX=dumps/a,uid=0 "${values[@]}") >/dev/null 2>&1 ||
    fail "restore.yaml took a DUMP_PREFIX holding a comma, which would add a mount option"
  render_all() {
    local m
    for m in "${manifests[@]}"; do
      render_manifest "$MANIFESTS/$m" "$@" && printf -- '---\n'
    done
  }
  rendered=$(render_all "${values[@]}") || fail "the manifests did not render with a session"
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with "\"$session_id\"")" ] ||
    fail "the pods the manifests make do not each carry the session in double quotes: $(pod_sessions <<<"$rendered")"
  [ "$(grep -c 'theorem.dev/omp-session' <<<"$rendered")" = 8 ] ||
    fail "the session label is on an object that is no pod: $(grep -n 'theorem.dev/omp-session' <<<"$rendered")"
  nosession=()
  for kv in "${values[@]}"; do
    [[ $kv == OMP_SESSION=* ]] || nosession+=("$kv")
  done
  rendered=$(render_all "${nosession[@]}" OMP_SESSION=) || fail "the manifests did not render with an empty session"
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with -)" ] && ! grep -q 'theorem.dev/omp-session' <<<"$rendered" ||
    fail "a manifest rendered with an empty session still holds the session label: $(grep -n 'theorem.dev/omp-session' <<<"$rendered")"
  grep -qxF '        theorem.dev/omp-session: "123"' <(render_manifest "$MANIFESTS/runner.yaml" "${nosession[@]}" OMP_SESSION=123) ||
    fail "runner.yaml does not write a session of digits in double quotes"
  (render_manifest "$MANIFESTS/runner.yaml" "${nosession[@]}" "OMP_SESSION=$(printf 'a%.0s' {1..63})") >/dev/null 2>&1 ||
    fail "render refused a session of 63 characters, the most a label value holds"
  for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
    refusal=$( (render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" "OMP_SESSION=$bad") 2>&1) &&
      fail "render accepted the session '$bad', which is no label value"
    [[ $refusal == *"OMP_SESSION value '$bad' is not a valid label_value"* ]] ||
      fail "render's refusal of the session '$bad' does not name it: $refusal"
  done
  if (render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim) 2>/dev/null; then
    fail "render accepted an image given by tag"
  fi
  if (render_manifest "$MANIFESTS/runner.yaml" NAMESPACE=loadtest) 2>/dev/null; then
    fail "render accepted a manifest with placeholders left"
  fi
  if (render_manifest "$MANIFESTS/dispatch-listener.yaml" "${values[@]}" \
    OIDC_ISSUER=https://container.googleapis.com/v1/projects/example-project/locations/us-west1/clusters/example) 2>/dev/null; then
    fail "render accepted a listener issuer outside the namespace"
  fi
  refusal=$( (render_manifest "$MANIFESTS/dispatch-listener.yaml" "${values[@]}" OIDC_ISSUER=http://oidc-issuer.kube-system.svc:8080) 2>&1) &&
    fail "render accepted another namespace's issuer, http://oidc-issuer.kube-system.svc:8080"
  [[ $refusal == *"OIDC_ISSUER value 'http://oidc-issuer.kube-system.svc:8080' is not a valid issuer"* ]] ||
    fail "render's refusal of another namespace's issuer does not name it: $refusal"
  if (render_manifest "$MANIFESTS/oidc-issuer.yaml" "${values[@]}" "OIDC_KEY_X=x'y") 2>/dev/null; then
    fail "render accepted a key coordinate that is not 43 base64url characters"
  fi
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${values[@]}" 'ACCOUNT_JWT=a.b.c|x') 2>&1) &&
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
pass "every manifest renders with no placeholder left and every image by digest; a tag, a missing value, an issuer outside the namespace or of another namespace, a key or token of another shape and a session that is no label value are refused, the token and the keys redacted; the eight pods carry the session label in double quotes and no other object does, and with an empty session none does"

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

reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 6940Gi
{ ((RC != 0)) && grep -q -- '--pg-volume 6940Gi is more than the 6939Gi the namespace.s quota leaves for the Postgres claim (requests.storage 7032Gi, of which the hub.s 3 claims of 31Gi take 93Gi)' "$tmp/out"; } ||
  fail "up accepted --pg-volume 6940Gi, a Gi past what the quota leaves beside the hub's claims: $(cat "$tmp/out")"
no_create || fail "up created something before refusing --pg-volume 6940Gi"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  tenfold_claim=$(awk -v s="$SOURCE_SIZE_GIB_DEFAULT" -v m="$TENFOLD_CLAIM_MULTIPLE" -v f="$PG_CLAIM_FILL" 'BEGIN { v = s * m / f; c = int(v); if (c < v) c++; print c }')
  ((tenfold_claim == 6426 && tenfold_claim <= PG_VOLUME_MAX_GI)) ||
    fail "tenfold's default Postgres claim is ${tenfold_claim}Gi, which does not fit in the ${PG_VOLUME_MAX_GI}Gi the quota leaves beside the hub's claims"
)
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 1000 --claim-multiple 7
{ ((RC != 0)) && grep -q -- 'at multiple 7 with 30% free is 10000Gi, more than the 6939Gi' "$tmp/out"; } ||
  fail "up accepted a claim of 10000Gi for a 1000 GiB source at multiple 7: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 642.6
{ ((RC != 0)) && grep -q -- '--source-size-gib and --claim-multiple size the claim together' "$tmp/out"; } ||
  fail "up accepted --source-size-gib without --claim-multiple: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi --source-size-gib 10 --claim-multiple 7
{ ((RC != 0)) && grep -q -- '--pg-volume and --source-size-gib/--claim-multiple both size the Postgres claim' "$tmp/out"; } ||
  fail "up accepted --pg-volume beside --source-size-gib and --claim-multiple: $(cat "$tmp/out")"
no_create || fail "up created something before refusing the claim's flags"
pass "up refuses a Postgres claim past what the quota leaves beside the hub's claims, and either claim flag alone or beside --pg-volume, before it creates anything"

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
  export FAKE_RUNNER_EXEC_FAIL=$unreach_fail
  rm -f -- "$fake/runner-stops" "$fake/runner-kills"
  : >"$unreach_fail"
  rc=0
  (FAKE_RUNNER_ENDED="Failed OOMKilled" runner_wait step-dead 7200 "$RUN_DIR/logs" >"$unreach_print" 2>"$unreach_out") || rc=$?
  { ((rc != 0)) && [ ! -s "$unreach_print" ] && grep -qF 'has ended (Failed OOMKilled)' "$unreach_out" && [ "$(grep -c '^wait step-dead poll' "$tmp/timer-unreach")" = 0 ]; } ||
    fail "a wait of 2 hours on a runner pod killed for its memory did not end at its first poll, naming why (exit $rc): $(cat "$unreach_out")"
  for held in shape_pause_end swap_ask; do
    rc=0
    (export FAKE_RUNNER_ENDED="Failed OOMKilled" SHAPE_PAUSE_START_S SHAPE_PAUSE_MAX_SECONDS=7200 SWAP_ASK_SECONDS=7200 SWAP_STEP=swap SWAP_MODE=run
      SHAPE_PAUSE_START_S=$(now)
      runner_exec() { :; }
      runner_put() { :; }
      kube_read() { return 1; }
      "$held") >"$unreach_out" 2>&1 || rc=$?
    { ((rc != 0)) && grep -qF 'ended (Failed OOMKilled)' "$unreach_out"; } ||
      fail "$held waited on for a runner pod that ended (exit $rc): $(cat "$unreach_out")"
  done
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
pass "a runner pod that stops answering exec bounds the wait past its deadline, after its TERM, after the SIGKILL it could not send and after the SIGKILL the pod took before it went, each end naming the runner pod and giving no exit status, so the step command ends and its heartbeat stops renewing the lock, while a TERM between the disk watcher's failed act and its next nap leaves it without a second act, and one inside its read of the volume leaves it without acting at all"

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

local commit_roll=dddddddddddddddddddddddddddddddddddddddd

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-rollout
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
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
}

part_runner_job() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-job
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run

grep -qx 'apiVersion: batch/v1' "$fake/created.yaml" || fail "the runner manifest is not batch/v1: $(cat "$fake/created.yaml")"
grep -qx 'kind: Job' "$fake/created.yaml" || fail "the runner manifest is not a Job"
grep -qE '^  name: runner$' "$fake/created.yaml" || fail "the runner Job is not named runner"
grep -qE '^  backoffLimit: 0$' "$fake/created.yaml" || fail "the runner Job has no backoffLimit 0"
grep -qE '^ +restartPolicy: Never$' "$fake/created.yaml" || fail "the runner Job's pod has no restartPolicy Never"
grep -qE '^ +activeDeadlineSeconds: 43200$' "$fake/created.yaml" || fail "the runner Job has no activeDeadlineSeconds 43200"
! grep -qE '^ +ttlSecondsAfterFinished:' "$fake/created.yaml" || fail "the runner Job sets ttlSecondsAfterFinished, so its pod would go before down deletes it"
! grep -qE '^ +serviceAccountName:' "$fake/created.yaml" || fail "the runner Job names a serviceAccountName"
grep -qE '^ +automountServiceAccountToken: false$' "$fake/created.yaml" || fail "the runner Job's pod does not keep automountServiceAccountToken false"
{ [ "$(grep -cxE ' +cpu: "8"' "$fake/created.yaml")" = 2 ] && [ "$(grep -cxE ' +memory: 16Gi' "$fake/created.yaml")" = 2 ]; } ||
  fail "the runner's requests and limits are not 8 CPU and 16Gi: $(grep -nE ' (cpu|memory):' "$fake/created.yaml")"
! grep -q 'cloud.google.com/compute-class' "$fake/created.yaml" || fail "the runner of an up that names no ComputeClass selects one"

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
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-size
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --runner-cpu 16 --runner-memory 32Gi --runner-compute-class dispatch-scratch-db
((RC == 0)) || fail "up with a sized runner exited $RC: $(cat "$tmp/out")"
{ [ "$(grep -cxE ' +cpu: "16"' "$fake/created.yaml")" = 2 ] && [ "$(grep -cxE ' +memory: 32Gi' "$fake/created.yaml")" = 2 ] &&
  grep -qxE ' +cloud.google.com/compute-class: "dispatch-scratch-db"' "$fake/created.yaml"; } ||
  fail "the sized runner is not 16 CPU and 32Gi on dispatch-scratch-db: $(grep -nE ' (cpu|memory):|compute-class' "$fake/created.yaml")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the sized runner's run exited $RC: $(cat "$tmp/out")"
for arg in "--runner-cpu 0|--runner-cpu '0' is not a whole number of CPUs" "--runner-memory 32|--runner-memory '32' is not a whole number of Gi" \
  "--runner-compute-class a/b|--runner-compute-class 'a/b' is not a ComputeClass name"; do
  reset_fake
  # shellcheck disable=SC2086 # the flag and its value
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" ${arg%%|*}
  { ((RC == 1)) && grep -qF -- "${arg#*|}" "$tmp/out" && [ ! -f "$fake/lock.json" ]; } || fail "up took ${arg%%|*}, or took the lock first: $(cat "$tmp/out")"
done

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
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on
((RC == 0)) || fail "up --database cloudsql with a passing guard exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
jq -e '.dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}' "$run_dir/state.json" >/dev/null ||
  fail "up did not record its --dispatch-env in state.json: $(jq -c .dispatch_env "$run_dir/state.json")"
grep -qF -- 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on' "$fake/kubectl.log" ||
  fail "up did not set its --dispatch-env on the Dispatch Deployment: $(grep -F 'set env' "$fake/kubectl.log")"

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
pass "up --database cloudsql names the database by address and login: it refuses production's address, applies no Postgres StatefulSet, runs the target guard in the runner, applies Dispatch at 0 replicas with the login Secret's secretKeyRefs and a command that composes DATABASE_URL, sets and records its --dispatch-env, and holds no part of the Secret's password on any command line"
}

part_own_names() {
local phase_code
local -a phase_starts
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-own-names
export "${dsn_sentinel_env[@]}"
for bad in Own7 own7- "$(printf 'a%.0s' {1..31})"; do
  LOADTEST_RUN_NAME=$bad run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
  { ((RC != 0)) && grep -qF "LOADTEST_RUN_NAME '$bad' is not" "$tmp/out"; } || fail "up took LOADTEST_RUN_NAME '$bad': exit $RC: $(cat "$tmp/out")"
done
LOADTEST_RUN_NAME=own7 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
{ ((RC != 0)) && grep -qF 'a run with a name of its own (LOADTEST_RUN_NAME own7) takes --database cloudsql' "$tmp/out"; } ||
  fail "up took a run with a name of its own on the in-cluster database: exit $RC: $(cat "$tmp/out")"
no_create || fail "up created something before refusing a run's name"

write_lock "$other_run" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
other_lock=$(cat "$fake/lock.json")
LOADTEST_RUN_NAME=own7 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up of a run named own7 beside another run's lock exited $RC: $(cat "$tmp/out")"
[ "$(cat "$fake/lock.json")" = "$other_lock" ] || fail "up of own7 changed the other run's lock: $(cat "$fake/lock.json")"
[ -f "$fake/own7-lock.json" ] || fail "up of own7 took no lock of its own"
run=$(jq -r .data.run "$fake/own7-lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
[[ $run =~ ^lt-[0-9]{8}t[0-9]{6}-[0-9a-f]{4}$ ]] || fail "own7's run id is not one cluster.sh makes: $run"
named_docs=$(PATH=$real_path python3 -c 'import sys,yaml,json
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d: print(json.dumps(d))' "$fake/named.yaml") || fail "named.yaml does not parse as YAML"
names=$(jq -r '.metadata.name // ""' <<<"$named_docs" | grep -v '^$' | sort -u)
for want in own7-dispatch-loadtest-lock own7-dispatch own7-dispatch-pprof own7-listener own7-nats own7-nats-headless own7-nats-box own7-nats-config \
  own7-oidc-issuer own7-runner own7-storage own7-stub-identity own7-stub-chat own7-stub-broker own7-dispatch-credentials own7-listener-credentials \
  own7-stub-file-store-account own7-migrate-probe; do
  grep -qxF "$want" <<<"$names" || fail "own7 made no $want: $(tr '\n' ' ' <<<"$names")"
done
! grep -v '^own7-' <<<"$names" || fail "own7 named objects without its prefix: $(grep -v '^own7-' <<<"$names" | tr '\n' ' ')"
unselected=$(jq -r 'select(.kind == "Service") | .metadata.name + " " + ([.spec.selector // {} | to_entries[] | .key + "=" + .value] | join(","))' <<<"$named_docs" |
  grep -vE "dispatch-loadtest/run=$run(,|\$)|app.kubernetes.io/instance=own7-nats(,|\$)" || true)
[ -z "$unselected" ] || fail "Services of own7 select pods other than its own: $unselected"
hosts=$(grep -oE "[-a-z0-9]+\.$ns\.svc" "$fake/named.yaml" | sort -u)
[ -z "$(grep -vE '^own7-' <<<"$hosts" | grep -vxF "storage.$ns.svc")" ] || fail "own7's pods dial hosts of the namespace not its own: $(tr '\n' ' ' <<<"$hosts")"
jq -e '.file_store_ip == "10.96.0.78"' "$run_dir/state.json" >/dev/null || fail "state.json does not keep Service own7-storage's cluster IP: $(jq -c .file_store_ip "$run_dir/state.json")"
grep -qF "get service own7-storage -o jsonpath={.spec.clusterIP}" "$fake/kubectl.log" || fail "up did not read Service own7-storage's cluster IP"
grep -qzF $'        - ip: "10.96.0.78"\n          hostnames: [storage.'"$ns"$'.svc.cluster.local]\n' <<<"$(doc_of Deployment own7-dispatch "$fake/named.yaml")" ||
  fail "own7's Dispatch does not resolve the file store's host to its own Service: $(doc_of Deployment own7-dispatch "$fake/named.yaml" | grep -A6 hostAliases)"
named=$(grep -oE '(^| )((deployment|statefulset|job|service|svc|configmap|secret)s?[/ ][a-z0-9][-a-z0-9.]*|job-name=[-a-z0-9]+)' "$fake/kubectl.log" | sed 's/^ //' | sort -u)
[ -n "$named" ] || fail "kubectl.log names no object"
! grep -vE '([/ ]|=)own7-' <<<"$named" || fail "a kubectl call names an object that is not own7's: $(grep -vE '([/ ]|=)own7-' <<<"$named" | tr '\n' ' ')"
jq -e '[.deployments[].name] == ["own7-dispatch"]' "$run_dir/state.json" >/dev/null || fail "state.json's Deployments are not own7's: $(jq -c .deployments "$run_dir/state.json")"

# shellcheck disable=SC2016 # expanded by the command under test
phase_code='main() {
  CMD=replay-mix
  parse "namespace run" "" "$@"
  use_run
  PREWINDOW_PROBES_DIR=$RUN_DIR/steps/owned-prewindow/phase-probes
  prewindow_rooms_start owned-prewindow 1 1m || return 1
  prewindow_rooms_end owned-prewindow /work/steps/owned-prewindow
}'
LOADTEST_RUN_NAME=own7 FAKE_DRIVE_UNTIL_TERM=1 FAKE_FAST_SLEEP="1 10" run_cluster_override "$phase_code" --namespace "$ns"
((RC == 0)) || fail "own7's pre-window open-documents drive exited $RC: $(cat "$tmp/out")"
cmp -s "$run_dir/steps/owned-prewindow/phase-rooms/open-docs.json" "$fake/runner/work/steps/owned-prewindow/phase-rooms.json" ||
  fail "own7's pre-window open-documents drive did not return its report to the runner"
{ [ "$(grep -c '^create ' "$fake/drive-job.log")" = 1 ] && [ "$(grep -c '^delete ' "$fake/drive-job.log")" = 1 ] &&
  [ ! -e "$fake/pods.role.drive.json" ]; } ||
  fail "own7's pre-window open-documents drive did not create and remove its Job: $(cat "$fake/drive-job.log")"
mapfile -t phase_starts < <(grep -F -- ' /work/loadgen open-docs -url ' "$fake/kubectl.log")
((${#phase_starts[@]} == 1)) ||
  fail "own7's pre-window phase did not start exactly one open-documents drive: ${phase_starts[*]}"
[[ ${phase_starts[0]} == *" /work/loadgen open-docs -url http://own7-dispatch.$ns.svc:8766 "* ]] ||
  fail "own7's pre-window open-documents drive targeted a Dispatch Service other than its own: ${phase_starts[0]}"
[ "$(cat "$fake/lock.json")" = "$other_lock" ] ||
  fail "own7's pre-window open-documents drive changed the other run's lock"
pass "a named run's pre-window open-documents drive holds its documents, returns its report and removes its Job, targeting only its own Dispatch Service beside another run's lock"

# shellcheck disable=SC2016 # expanded by the command under test
local own_run='main() { CMD=copy; parse "namespace run" "" "$@"; use_run; '
LOADTEST_RUN_NAME=own7 run_cluster_override "$own_run"'copy_load_state; apply_dispatch_rank; }' --namespace "$ns"
((RC == 0)) || fail "applying own7's ranking Dispatch exited $RC: $(cat "$tmp/out")"
named_docs=$(PATH=$real_path python3 -c 'import sys,yaml,json
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d: print(json.dumps(d))' "$fake/named.yaml") || fail "named.yaml does not parse as YAML"
local stopped stop linger=$tmp/linger-labels
for stopped in own7-dispatch own7-listener own7-dispatch-rank; do
  jq -r --arg n "$stopped" 'select(.kind == "Deployment" and .metadata.name == $n) | .spec.template.metadata.labels | to_entries[] | .key + "=" + .value' \
    <<<"$named_docs" | sort -u >"$linger"
  [ -s "$linger" ] || fail "named.yaml holds no pod labels of $stopped"
  rm -f "$linger.listed"
  if [ "$stopped" = own7-listener ]; then stop="dispatch_stop() { :; }; stop_copy"; else stop="scale_to $stopped 0"; fi
  LOADTEST_RUN_NAME=own7 FAKE_LINGER_LABELS=$linger FAKE_FAST_SLEEP=2 run_cluster_override "$own_run$stop; }" --namespace "$ns"
  ((RC == 0)) || fail "stopping $stopped exited $RC: $(cat "$tmp/out")"
  [ "$(wc -l 2>/dev/null <"$linger.listed")" = 3 ] ||
    fail "stopping $stopped went on while its pod still ran (labels $(tr '\n' ' ' <"$linger")): $(grep -F -- '-o name' "$fake/kubectl.log" | tail -1)"
done
pass "stopping a named run's Dispatch, listener or ranking Dispatch waits until its last pod is gone"

LOADTEST_RUN_NAME=own7 run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of own7 exited $RC: $(cat "$tmp/out")"
[ ! -f "$fake/own7-lock.json" ] || fail "down of own7 left its lock"
[ "$(cat "$fake/lock.json")" = "$other_lock" ] || fail "down of own7 changed the other run's lock"
pass "a run with a name of its own (LOADTEST_RUN_NAME) comes up beside another run's lock with a lock and objects of its own, each named NAME-..., its Services selecting its own pods, its pods dialling its own Services and the file store's host aliased to its own, every kubectl call naming its own objects, and down leaves the other run's lock; a bad name and the in-cluster database are refused before anything is made"
}

# named_calls_hold VERB: fails where a kubectl call of the run own7 names an object without the run's
# name in it, or selects by a label whose value the run's manifests hold only with the prefix added or
# taken off, as a wait that finds no pod and goes on does.
named_calls_hold() {
  local named docs labels sent
  named=$(grep -oE '(^| )((deployment|statefulset|job|service|svc|configmap|secret|pvc)s?[/ ][a-z0-9][-a-z0-9.]*|job-name=[-a-z0-9]+)' "$fake/kubectl.log" | sed 's/^ //' | sort -u)
  [ -n "$named" ] || fail "$1 under a name of its own: kubectl.log names no object"
  ! grep -vF own7- <<<"$named" || fail "$1 under a name of its own names an object that is not own7's: $(grep -vF own7- <<<"$named" | tr '\n' ' ')"
  docs=$(PATH=$real_path python3 -c 'import sys,yaml,json
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d: print(json.dumps(d))' "$fake/named.yaml") || fail "named.yaml does not parse as YAML"
  labels=$(jq -r '.. | objects | .labels? // empty | objects | to_entries[] | .key + "=" + (.value | tostring)' <<<"$docs" | sort -u)
  while IFS= read -r sent; do
    ! grep -qxF -- "$sent" <<<"$labels" || continue
    ! grep -qxF -- "${sent/=own7-/=}" <<<"$labels" && ! grep -qxF -- "${sent/=/=own7-}" <<<"$labels" ||
      fail "$1 under a name of its own selects pods by $sent, which no object of the run carries: $(grep -m1 -F -- "$sent" "$fake/kubectl.log")"
  done < <(grep -oE -- '-l [^ ]+' "$fake/kubectl.log" | cut -c4- | tr , '\n' | grep -F = | sort -u)
}

part_named_prepare() {

prepare_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-named-prepare
LOADTEST_RUN_NAME=own7 FAKE_MIGRATE=carries FAKE_SEARCH_BUILD=runs run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare under a name of its own exited $RC: $(cat "$tmp/out")"
named_calls_hold prepare
pass "prepare under a name of its own names and selects only what its manifests hold under that name"
}

part_named_shape() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-named-shape
LOADTEST_RUN_NAME=own7 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --neighbour-profile "$nprofile" \
  --prewarm restart,stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank --prewarm-duration 1m --prewarm-at 30s
((RC == 0)) || fail "shape under a name of its own exited $RC: $(cat "$tmp/out")"
named_calls_hold shape
pass "shape under a name of its own names and selects only what its manifests hold under that name"
}

part_named_calibrate() {

calibrate_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-named-calibrate
LOADTEST_RUN_NAME=own7 FAKE_CALIBRATE_PROFILE=$nprofile run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
((RC == 0)) || fail "calibrate under a name of its own exited $RC: $(cat "$tmp/out")"
named_calls_hold calibrate
pass "calibrate under a name of its own names and selects only what its manifests hold under that name"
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
nonats=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns STATE=$run_dir/state.json
  mapfile -t values < <(manifest_values)
  RENDER_WITHOUT_GITHUB_FAKE=1 render_manifest "$MANIFESTS/dispatch.yaml" DISPATCH_NAME=dispatch-m1 DISPATCH_SERVICE=dispatch-m1 DISPATCH_ROLE=dispatch-m1 "${values[@]}"
) || fail "dispatch.yaml did not render for a Dispatch with no NATS on the fake's run"
grep -qx '  name: dispatch-m1' <<<"$nonats" &&
  ! grep -qE '(name|key): (DISPATCH_GITHUB_API_BASE|DISPATCH_APP_|DISPATCH_MERGE_WINDOW_|DISPATCH_MERGE_BOT_|DISPATCH_MERGE_GROUP_CANCELS)' <<<"$nonats" ||
  fail "a Dispatch with no NATS rendered with the GitHub fake's settings: $(grep -nE 'GITHUB|DISPATCH_APP_|MERGE' <<<"$nonats")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the github-fake run exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-none
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up with no fake exited $RC: $(cat "$tmp/out")"
! grep -qE '(name|key): (DISPATCH_GITHUB_API_BASE|DISPATCH_APP_|DISPATCH_VERDICT_APP_ID|DISPATCH_MERGE_WINDOW_|DISPATCH_MERGE_BOT_|ENVOY_WEBHOOKS|ENVOY_GITHUB_WEBHOOK_SECRET|ENVOY_CI_VERIFY)|^  ENVOY_GITHUB_WEBHOOK_SECRET:' "$fake/applied.yaml" ||
  fail "a run that names no fake applied a GitHub App, a base, a merge window or a GitHub route, which run only with the fake"
run_cluster down --namespace "$ns"
pass "up --github-fake sample names the fake's Service as the copy's DISPATCH_GITHUB_API_BASE with a throwaway 2048-bit App key from the run's Secret and no DISPATCH_DEV_SIGNIN, gives the copy's listener production's GitHub route with ENVOY_CI_VERIFY=on and a throwaway webhook secret kept in the listener's Secret and state.json, records the fake in state.json, keeps the key and the secret off every command line, refuses a bad delay and a missing image, and a run with no fake gets none of them; a Dispatch with no NATS renders on the fake's run with none of the fake's settings"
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
[ ! -s "$fake/guard-runs" ] || fail "a refused copy ran a target guard"

rm -f "$fake/applied.yaml"
run_cluster copy --namespace "$ns" "${copy_args[@]}"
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
grep -qE 'scale deployment dispatch-rank --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the ranking Dispatch to 1"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy did not rank the source once: $(cat "$fake/rank-clone-runs" 2>/dev/null)"
grep -q -- '-server http://dispatch-rank.loadtest-test.svc:8766' "$fake/rank-clone-runs" || fail "the source's ranking does not go through the dispatch-rank server: $(cat "$fake/rank-clone-runs")"
grep -q 'DSN_DBNAME=dispatch_rank' "$fake/rank-clone-runs" || fail "the source's ranking does not read dispatch_rank: $(cat "$fake/rank-clone-runs")"
grep -q -- '-out /work/copy' "$fake/rank-clone-runs" || fail "the source's ranking does not write /work/copy: $(cat "$fake/rank-clone-runs")"
grep -qE 'scale deployment dispatch-rank --replicas 0' "$fake/kubectl.log" || fail "copy did not scale dispatch-rank to 0"
grep -qE 'delete deployment/dispatch-rank service/dispatch-rank service/dispatch-rank-pprof' "$fake/kubectl.log" ||
  fail "copy did not delete every object the ranking render made: $(grep 'delete deployment/dispatch-rank' "$fake/kubectl.log" || echo none)"
[ "$(grep -oE '^copy-[a-z-]+ sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)" = copy-rank-make,copy-rank-drop,copy-multiply,copy-probe,copy-seed-finish,copy-rank-copy ] ||
  fail "copy's runner jobs did not run in order: $(grep -oE '^copy-[a-z-]+ sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -recovery-point $copy_recovery -build-start $copy_build_start( |$)" "$fake/runner-starts" ||
  fail "the multiply call lacks -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -recovery-point and -build-start: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -qxF 'cluster.sh: copy: multiplying the copy (-multiple 10, private projects: 2)' "$tmp/out" ||
  fail "copy did not log how many private projects the multiply scrubs: $(grep -F 'multiplying the copy' "$tmp/out")"
! grep -qE 'ACME|BETA' "$tmp/out" || fail "copy printed a private project's key to its log: $(grep -E 'ACME|BETA' "$tmp/out")"
! grep -q -- '-max-multiple' "$fake/runner-starts" || fail "a run whose claim up sized for no multiple passed -max-multiple"
grep -qE '/work/loadgen copy -probe-projects .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the probe call is not loadgen copy -probe-projects through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
# shellcheck disable=SC2016
grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -timeout 15m( sh)?$' "$fake/runner-starts" ||
  fail "the seed-finish call is not loadgen seed-finish -pg-file with copy's own -timeout 15m: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -qE '/work/loadgen copy -rank -rank-side copy .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the copy ranking is not loadgen copy -rank -rank-side copy through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
jq -e '.ready_at | strings' "$fake/runner/work/copy/copy.json" >/dev/null && [ ! -e "$fake/mark-ready-runs" ] ||
  fail "copy's ranking did not mark the copy ready, or a later step wrote its ready time: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null) $(cat "$fake/mark-ready-runs" 2>/dev/null)"
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the copy's Dispatch to 1"
[ "$(grep -c -- "-recovery-point $copy_recovery -build-start $copy_build_start" "$fake/runner-starts")" = 1 ] ||
  fail "a call other than the multiply carries -recovery-point or -build-start: $(grep -- /work/loadgen "$fake/runner-starts")"
[ "$(jq -r '"\(.copy.snapshot) \(.copy.build_start) \(.copy.multiple)"' "$run_dir/state.json")" = "$copy_recovery $copy_build_start 10" ] ||
  fail "state.json does not record the source's snapshot, its build's start and the multiple: $(jq -c .copy "$run_dir/state.json")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$fake/guard-runs" "$fake/rank-clone-runs" ||
  fail "a recorded command line holds the database's password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the copy run exited $RC: $(cat "$tmp/out")"
pass "cluster.sh copy runs its steps in order on the fakes -- the guards on dispatch and dispatch_rank, the ranking copy made, the source's ranking through dispatch-rank, the ranking copy dropped, the multiply, the probe projects and seed-finish through the copy's Dispatch, and the copy's ranking -- each loadgen copy call's flags are right, a missing or malformed flag is refused by name before any step, and no command line holds the database's password"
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

part_copy_resumes() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-resumes
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
export FAKE_COPY_FULL_FAIL_ONCE=1
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 1)) || fail "copy whose multiply failed exited $RC, not 1: $(cat "$tmp/out")"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "the first copy did not rank the source once"
[ -f "$fake/rank-clone-done" ] || fail "the first copy left no source-ranking marker in the step directory"
[ "$(grep -c '^copy-multiply ' "$fake/runner-starts")" = 1 ] || fail "the first copy did not start the multiply once"
kubectl_lines=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}" --resume
((RC == 0)) || fail "copy --resume exited $RC: $(cat "$tmp/out")"
first_scale=$(tail -n +"$((kubectl_lines + 1))" "$fake/kubectl.log" | grep -oE 'scale deployment dispatch --replicas [0-9]+' | head -n 1)
[ "$first_scale" = "scale deployment dispatch --replicas 0" ] ||
  fail "copy --resume's first scale of the copy's Dispatch is '$first_scale', not to 0 before the multiply"
grep -qF "step 2 is skipped" "$tmp/out" || fail "copy --resume did not skip the source's ranking: $(cat "$tmp/out")"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy --resume ranked the source again: $(cat "$fake/rank-clone-runs")"
[ "$(grep -c '^copy-rank-make ' "$fake/runner-starts")" = 1 ] || fail "copy --resume made the ranking copy again"
[ "$(grep -c '^copy-multiply ' "$fake/runner-starts")" = 2 ] || fail "copy --resume did not run the multiply again"
grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "copy --resume did not reach the copy's ranking (step 5)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the resumed copy exited $RC: $(cat "$tmp/out")"
pass "copy resumes: after a failed multiply, copy --resume skips the source's ranking (already in the step directory) and runs the multiply again, then the probe projects, seed-finish and the copy's ranking"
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
  --dump-prefix "$restore_prefix"
{ ((RC != 0)) && grep -qF "restore: reading state.json's values for manifests/restore.yaml failed, so nothing was changed" "$tmp/out"; } ||
  fail "restore whose read of state.json's values failed did not stop naming the read: exit $RC: $(tail -n 3 "$tmp/out")"
writes=$(own_calls_since "$mark" | grep -E -- "^-n $ns (scale|apply|create|delete|exec) " || true)
[ -z "$writes" ] || fail "a refused restore changed the copy: $writes"

run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --jobs 8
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
grep -qF "restore done: the dump's snapshot $restore_snapshot, the restore's start $restore_start; database dispatch is 10.0 GiB" "$tmp/out" ||
  fail "restore did not print both times and the size: $(cat "$tmp/out")"
grep -qF -- "needs a 100Gi claim, more than this run's 10Gi; bring the copy up again with --source-size-gib 10.0 --claim-multiple 7" "$tmp/out" ||
  fail "restore did not refuse a claim too small for the restored database: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restore exited $RC: $(cat "$tmp/out")"

pod_up "$tmp/root-restore-refused"
FAKE_RESTORE=refuse run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 1)) || fail "restore of a refused dump exited $RC, not 1: $(cat "$tmp/out")"
{ grep -qF 'loadgen restore ended with 1' "$tmp/out" && grep -qF 'masked-post-data.sql' "$tmp/out"; } ||
  fail "restore's refusal does not carry loadgen's message naming the part: $(cat "$tmp/out")"
grep -qF 'masked-post-data.sql' "$run_dir/logs/restore.log" || fail "restore.log does not hold loadgen's refusal"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the restore Job of a refused dump was not deleted"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1
{ ((RC != 0)) && grep -qF 'holds a restore that did not finish' "$tmp/out"; } || fail "copy took a database whose restore did not finish: $(cat "$tmp/out")"
! grep -q '^copy-' "$fake/runner-starts" 2>/dev/null || fail "copy started a step on an unfinished restore"
run_cluster down --namespace "$ns"
pass "restore stops Dispatch, empties database dispatch, runs loadgen restore in a Job of the restore identity with the dump's prefix mounted alone and the DSN on standard input, deletes the Job, records the snapshot and size and prints both times, refuses a claim too small for the restored database, a refused dump and a malformed flag before any change, and copy refuses an unfinished restore"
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

part_copy_pod() {

local from
export FAKE_MIGRATE=carries
pod_up "$tmp/root-copy-pod" --source-size-gib 10 --claim-multiple 7
from=$(wc -l <"$fake/kubectl.log")
jq '.image_migrations = {dispatch:{stale:true}}' "$run_dir/state.json" >"$run_dir/state.tmp" &&
  mv "$run_dir/state.tmp" "$run_dir/state.json"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 0)) || fail "restore exited $RC: $(cat "$tmp/out")"
jq -e '.image_migrations == null' "$run_dir/state.json" >/dev/null ||
  fail "restore kept a successful migration record for the database it replaced"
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
FAKE_MIGRATE_FAIL='migrate: test restore migration refused' run_cluster copy --namespace "$ns" --private-projects none \
  --baseline-documents 130089 --baseline-comments 268870 --baseline-asks 13293
((RC != 0)) && grep -qF 'migrate: test restore migration refused' "$tmp/out" ||
  fail "copy did not run and refuse the restored database's failed migrate step: $(cat "$tmp/out")"
! grep -q '^copy-' "$fake/runner-starts" || fail "copy wrote before its restored database's migration succeeded"
run_cluster copy --namespace "$ns" --private-projects none --baseline-documents 130089 --baseline-comments 268870 \
  --baseline-asks 13293 --mix "$replay_mix_file"
((RC == 0)) || fail "copy on the pod exited $RC: $(cat "$tmp/out")"
in_order "migrate=$(job_event poll migrate-dispatch "$from" Complete)" "copy=$(kline '# copy-rank-make')"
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

part_replay_mix_schedule_refusals() {
local bad flags cmd problems="" case_hour case_duration case_flags expected f schedule_bad=$tmp/schedule-bad
mkdir -p "$schedule_bad"
printf '{not json\n' >"$schedule_bad/not-json.json"
for f in 'schema-2|.schema = 2' 'counts-1|.counts = [1]' 'factors-1|.factors = [1]' 'total-0|.total = 0'; do
  jq "${f#*|}" "$replay_schedule_file" >"$schedule_bad/${f%%|*}.json"
done
export LOADTEST_CLUSTER_ROOT=$tmp/root-schedule-refusals
for cmd in replay-mix tenfold; do
  for bad in \
    "peak|1m|--schedule $tmp/no-schedule.json|--schedule '$tmp/no-schedule.json' is not a file" \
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
pass "replay-mix and tenfold refuse, before any kubectl or runner call, a missing or malformed --schedule, a start minute without one or outside 0 to 59, a window past the hour's end, --mix-hour day and a numeric --mix-hour other than the schedule's"
}

part_replay_mix() {
local bad flags
replay_mix_setup "$tmp/root-replay-mix"
mkdir -p "$tmp/mix-mount/..data"
cp "$replay_mix_file" "$tmp/mix-mount/..data/${replay_mix_file##*/}"
ln -sfn "..data/${replay_mix_file##*/}" "$tmp/mix-mount/${replay_mix_file##*/}"
local replay_kinds=$tmp/replay-graph-kinds.json
printf '{"bounds":{"issue":{"key":"issue","column":"embedding_prefix","predicate":"kind = '"'"'issue'"'"'","bound":5100,"large_when":">="},"ask_part":{"key":"ask","column":"embedding_prefix","predicate":"kind = '"'"'ask_part'"'"'","bound":10000,"large_when":">"}}}\n' >"$replay_kinds"
local top_up=$tmp/replay-top-up.json
printf '{"schema":1,"source":{"day":"2026-12-26","hour":"2026-12-26T20:00:00Z"},"routes":[]}\n' >"$top_up"
run_cluster probe-visibility --namespace "$ns" private
((RC == 0)) || fail "probe-visibility private before replay-mix --probe exited $RC: $(cat "$tmp/out")"
run_cluster replay-mix --namespace "$ns" smoke --mix "$tmp/mix-mount/${replay_mix_file##*/}" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --mix-top-up "$top_up" --probe both --graph-bound 'issue>=5100' --graph-bound 'ask_part>10000' --graph-kinds "$replay_kinds"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
runner_mix=$fake/runner/work/steps/smoke/${replay_mix_file##*/}
if ! { [ -f "$runner_mix" ] && [ ! -L "$runner_mix" ] && cmp -s "$runner_mix" "$replay_mix_file"; }; then
  fail "replay-mix put the mix into the runner as $(ls -l "$runner_mix" 2>&1), not as the file its ConfigMap link names"
fi
cmp -s "$top_up" "$fake/runner/work/steps/smoke/mix-top-up-${top_up##*/}" ||
  fail "replay-mix did not copy the top-up file's bytes into the runner"
grep -q 'name: DISPATCH_FINAL_METRICS_LOG' "$fake/applied.yaml" || fail "the copy's Dispatch does not carry DISPATCH_FINAL_METRICS_LOG"
grep -q 'name: dispatch-pods' "$fake/applied.yaml" || fail "replay-mix did not apply the headless Service dispatch-pods"
grep -q -- 'logs dispatch-5d9c -c envoy-dispatch -f' "$fake/kubectl.log" || fail "replay-mix did not follow the Dispatch pod's log"
for v in "$run_dir/steps/smoke" "$fake/runner/work/steps/smoke"; do
  gzip -dc -- "$v/final-metrics-dispatch-5d9c.log" | grep -qxF 'time=2026-12-22T10:00:02Z level=INFO msg="outbox: published 12"' ||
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
in_order "embed-stop=$(rline2 stub-embed-smoke 'kill -TERM')" "embed-log=$(rline 'cp /work/logs/stub-embed-smoke.log /work/steps/smoke/stub-embed.log')" "judge-input=$judge"
! grep -q -- '-embed-query-delays' "$fake/judge-input-runs" || fail "judge-input took -embed-query-delays from a run without it: $(cat "$fake/judge-input-runs")"
! grep -q -- '-base-build' "$fake/judge-input-runs" || fail "judge-input took -base-build from a run that is no shape run on the base's build: $(cat "$fake/judge-input-runs")"
grep -qE '^pg-smoke .*/work/loadgen pg-statements -step /work/steps/smoke -meta /work/steps/smoke/meta.json -pg-file [^ ]+ -meaning-graphs -bound issue>=5100 -bound ask_part>10000( |$)' "$fake/runner-starts" ||
  fail "replay-mix ran pg-statements without -meta or without -meaning-graphs at each --graph-bound: $(grep '^pg-' "$fake/runner-starts")"
[ ! -e "$fake/runner/work/steps/smoke/meaning-graphs.json" ] && ! grep -qF 'the meaning graphs are not read' "$tmp/out" ||
  fail "replay-mix given --graph-bound recorded its meaning graphs as not read: $(cat "$fake/runner/work/steps/smoke/meaning-graphs.json" 2>/dev/null)"
bus=$(rline 'stream info ENVOY_NOTIFICATIONS --json')
{ [ -n "$bus" ] && ((bus < run_at)); } || fail "replay-mix did not read its bus stream's info before the run (kubectl.log lines ${bus:-none}, run $run_at)"
jq -e '.config.name == "ENVOY_NOTIFICATIONS" and .config.allow_atomic == true and .config.metadata["dispatch.stream-generation"] == "9" and (.config | has("allow_batched") | not) and (has("allow_batched_set_by_setup") | not)' "$run_dir/steps/smoke/bus-stream.json" >/dev/null ||
  fail "replay-mix wrote no bus-stream.json of the stream's info as made, with no allow_batched and no mark of the run's setup: $(cat "$run_dir/steps/smoke/bus-stream.json" 2>/dev/null)"
! grep -q 'stream edit ENVOY_NOTIFICATIONS' "$fake/kubectl.log" || fail "a run without --bus-allow-batched edited ENVOY_NOTIFICATIONS"
cmp -s "$run_dir/steps/smoke/bus-stream.json" "$fake/runner/work/steps/smoke/bus-stream.json" || fail "replay-mix did not put bus-stream.json into the runner's step directory"
grep '^replay-mix-smoke ' "$fake/runner-starts" | grep -qF -- ',stand_ins,bus_stream,ci_lane ' || fail "replay-mix's run does not declare the bus_stream part: $(grep '^replay-mix-smoke ' "$fake/runner-starts")"
grep -qE 'job-files .*bus-stream.json' "$fake/kubectl.log" || fail "job-files did not ship bus-stream.json"
start=$(grep '^replay-mix-smoke ' "$fake/runner-starts") || fail "replay-mix started no loadgen run in the runner"
for want in "run -source mix" "-events 0 " "-requests 0 " "-mix /work/steps/smoke/mix-2026-11-30.json" \
  "-copy /work/copy/copy.json" "-mix-hour peak" "-rate-multiple 10" "-session-multiple 1" "-duration 2m" "-mix-top-up /work/steps/smoke/mix-top-up-${top_up##*/}" \
  "-probe both" "-pg-file /work/secrets/replay-mix-smoke."; do
  [[ $start == *"$want"* ]] || fail "replay-mix's run is missing '$want': $start"
done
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
grep -q -- "-targets dispatch-pods.$ns.svc:8766 " "$fake/runner-starts" || fail "the per-process sampler does not scrape port 8766: $(grep scrape-processes "$fake/runner-starts")"
[ ! -s "$fake/pod-cpu.log" ] || fail "replay-mix on a database outside the pod ran loadgen pod-cpu: $(cat "$fake/pod-cpu.log")"
for badhour in 24 29; do
  run_cluster replay-mix --namespace "$ns" "badhour$badhour" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour "$badhour" --duration 1m
  { ((RC != 0)) && grep -qF "not day, peak or a UTC hour (00 to 23)" "$tmp/out"; } ||
    fail "replay-mix accepted --mix-hour $badhour (only 00-23 are hours): $(cat "$tmp/out")"
done
for bad in "--merges-per-day lots|--merges-per-day 'lots' is not a number above 0" \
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
pass "replay-mix: the Service, the log followers, the sampler on port 8766, pg-statements -meaning-graphs, run -source mix, the SIGTERM to pg-statements before the drain, the final lines, judge-input and job-files, in that order, driving the mix with the copy's DSN; no db-cpu.json for a database outside the pod; malformed or unseeded merges refused by name"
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

part_shape_visibility() {
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-visibility
printf 'private\n' >"$fake/probe-visibility"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
{ ((RC != 0)) && grep -qF '(private projects: PROBEA, PROBEB)' "$tmp/out" && grep -qF 'shape: loadgen copy -check-visibility public refused the copy' "$tmp/out" &&
  grep -qF "a run whose up names $prep, which the clone was made from. cluster.sh probe-visibility --namespace $ns public makes PROBEA and PROBEB public" "$tmp/out"; } ||
  fail "shape without --probe on a clone whose probe projects are private exited $RC, or its refusal lacks the projects, the prepared copy or the command: $(cat "$tmp/out")"
! grep -qE 'scale deployment (listener|dispatch) --replicas 1' "$fake/kubectl.log" && ! grep -qF 'copy -check-complete' "$fake/kubectl.log" ||
  fail "shape started a server on a clone it refuses: $(grep -E 'scale deployment' "$fake/kubectl.log")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] && [ ! -f "$fake/lock.json" ] || fail "the refused shape did not run down and delete its clone: $(scratch_verbs)"
pass "shape without --probe starts no server on a clone that holds a private project: it names the projects, the copy the clone was made from and the command, runs down and deletes the clone"
}

part_shape_visibility_probe() {
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-visibility-probe
FAKE_GRAPH_COLD=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours --probe both
((RC == 0)) || fail "shape --probe on a clone whose probe projects are public exited $RC: $(cat "$tmp/out")"
in_order "private=$(kline '/work/loadgen copy -probe-visibility private -target cloudsql ')" "dispatch=$(kline 'scale deployment dispatch --replicas 1')" \
  "check=$(kline '/work/loadgen copy -check-visibility private -target cloudsql ')" "graphs=$(kline 'graph-walkable')"
! grep -qF -- '-check-visibility public' "$fake/kubectl.log" || fail "shape --probe held its clone to no private project"
pass "shape --probe makes its clone's probe projects private before a server starts, and the check before its replay takes them"
}

part_replay_mix_scheduled() {
local problems=""
replay_mix_setup "$tmp/root-replay-schedule" --layout split --api-replicas 2 --github-fake sample \
  --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})" \
  --merge-window-no-record "the test's merge window worker has no record of the day"
split_pods
export FAKE_DRIVE_UNTIL_TERM=1 FAKE_FAST_SLEEP="$FAKE_FAST_SLEEP 1 10"
mkdir -p "$tmp/schedule-mount/..data"
cp "$replay_schedule_file" "$tmp/schedule-mount/..data/${replay_schedule_file##*/}"
ln -s "..data/${replay_schedule_file##*/}" "$tmp/schedule-mount/${replay_schedule_file##*/}"
local mounted_schedule=$tmp/schedule-mount/${replay_schedule_file##*/}
export FAKE_LOADGEN_FAIL=replay-plan
run_cluster replay-mix --namespace "$ns" shaped --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --mix-hour 22 --duration 1m --schedule "$mounted_schedule" --schedule-start-minute 59 \
  --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the shaped run sends no delivery"
unset FAKE_LOADGEN_FAIL
{ ((RC != 0)) && grep -qF -- "replay-mix: loadgen replay-plan -source mix refused --schedule '$mounted_schedule' with the copy's record $run_dir/tmp/replay-mix-shaped-copy.json; nothing was started: fake loadgen: replay-plan failed" "$tmp/out"; } ||
  fail "replay-mix went on past loadgen replay-plan's refusal of its schedule: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ -z "$(rline "-n $ns apply ")" ] && [ -z "$(rline "-n $ns create ")" ] && [ ! -e "$run_dir/steps/shaped" ] &&
  ! grep -qE '^[^ ]*shaped ' "$fake/runner-starts" 2>/dev/null; } ||
  fail "replay-mix applied, created or started something before loadgen replay-plan refused its schedule"
run_cluster replay-mix --namespace "$ns" shaped --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --mix-hour 22 --duration 1m \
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
[ "$(grep -cxF -- "replay-plan -source mix -schedule $mounted_schedule -schedule-start-minute 59 -duration 1m -mix $replay_mix_file -mix-hour 22 -copy $run_dir/tmp/replay-mix-shaped-copy.json -rate-multiple 10 -session-multiple 1" "$fake/loadgen.log")" = 2 ] ||
  problems+="loadgen replay-plan did not check the run's schedule against the copy's record once a run: $(grep '^replay-plan' "$fake/loadgen.log")"$'\n'
[ -z "$problems" ] || fail "${problems%$'\n'}"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the scheduled replay exited $RC: $(cat "$tmp/out")"
pass "replay-mix copies the schedule's bytes through a ConfigMap link, keeping its base name, and gives the measured run -schedule and -schedule-start-minute 59 once each, through the hour's exact end, while the pre-window phase's run gets neither; before it applies or starts anything, loadgen replay-plan -source mix on the copy's record checks the schedule, once, and its refusal stops it"
}

# followed_logs_check: the follows of four Dispatch pods' logs. dispatch-busy's first follow falls
# silent within a second that holds three lines, and within a line; its second is cut within a line;
# its third ends with the pod. dispatch-quiet logs one line and then nothing, and its follow does not
# end with the pod. dispatch-anew's container ends, and the one that replaces it logs too.
# dispatch-last's follow is silent before the last line of a pod that is gone when it is asked about.
# Then the two streams of a shape run, item 2's and the prewarm's, whose first follows fall silent.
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
  followed_calls() { [ "$(grep -cE -- "logs $1 -c envoy-dispatch $2" "$fake/kubectl.log")" -ge "$3" ]; }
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
  printf '1 stall\n1 stall\n' >"$fake/livelog.dispatch-stream.follows"
  for tries in 1 2; do followed_line "2026-12-28T10:00:0$tries.000000001" "$tries"; done | tee "$fake/livelog.dispatch-stream" | cut -d' ' -f2- >"$dir/stream"
  (
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    CMD=shape NS=$ns RUN=$run RUN_DIR=$dir/run REPLAY_LOG_SILENT_SECONDS=2 REPLAY_LOG_QUIET_SECONDS=3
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
    RUNNER_POD=$runner_pod SHAPE_PREWARM_LOG_PATTERN=n=2
    runner_exec() { mkdir -p "$fake/runner/work/steps/followed"; }
    followed_pods dispatch-stream=1
    after_hour_follow '[{"pod": "dispatch-stream", "running": true, "started_at": "1"}]' "$dir/step" /work/steps/followed
    replay_prewarm_stream_start followed
    followed_streams() {
      cmp -s "$dir/stream" "$fake/runner/work/steps/followed/after-dispatch-stream.log" && cmp -s "$dir/stream" "$dir/step/after-dispatch-stream.log" &&
        [ "$(cat "$fake/runner/work/steps/followed/$(prewarm_log_file followed)")" = "dispatch-stream: $(tail -n1 "$dir/stream")" ]
    }
    followed_wait "the streams of a shape run did not bring the line that came after their first follows fell silent" followed_streams
    after_hour_streams_stop
    replay_prewarm_stream_stop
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

part_replay_mix_pod() {

pod_up "$tmp/root-replay-mix-pod"
export FAKE_FAST_SLEEP=$replay_fast_sleep
base=$(wc -l <"$fake/kubectl.log")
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
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on the pod exited $RC: $(cat "$tmp/out")"
followed_logs_check
pass "replay-mix on the copy's Postgres pod writes db-cpu.json from the run's cgroup samples over the step's window and ships it with job-files"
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
grep -qE '^pg-fd /work/loadgen pg-statements -step /work/steps/fd -meta /work/steps/fd/meta\.json -pg-file [^ ]+$' "$fake/runner-starts" ||
  fail "replay-mix with no --graph-bound ran pg-statements with -meaning-graphs: $(grep '^pg-' "$fake/runner-starts")"
grep -qF 'replay-mix fd: the meaning graphs are not read at the window'"'"'s edges: replay-mix was given no --graph-bound' "$tmp/out" &&
  jq -e '.meaning_graphs == null and (.meaning_graphs_unmeasured | test("no --graph-bound"))' "$fake/runner/work/steps/fd/meaning-graphs.json" >/dev/null ||
  fail "replay-mix with no --graph-bound did not say and record that it read no meaning graph: $(cat "$fake/runner/work/steps/fd/meaning-graphs.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fault-delay: the route-delay hook set on Dispatch with DISPATCH_TEST_HOOKS=1 before the run, and no plant hook; with no --graph-bound, pg-statements reads no meaning graph and the step's meaning-graphs.json says why"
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
hz=$(rline2 'exec dispatch-5d9c' /healthz)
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
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb dep img_a img_b probe_a probe_b job_a done_a scale_a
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
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fleet: two build Deployments behind the one dispatch Service, each at its replicas, --drain-at scaling one build to 0 at its offset, images.json and loadgen fleet-peers for fleet.json; each build probed, the one that carries migrate started only after its migrate Job completed, with DISPATCH_MIGRATE_STEP=on and waited for on /readyz, the one that does not with neither, ready on /healthz; with the stub embedder every replay-mix starts, the run's own dispatch stays at 0 and the builds embed through the stub"
}

part_replay_mix_rollback_after_ddl() {
local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_step=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
local image jobfiles probe job done_ apply scale ready dep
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
OMP_SESSION_ID=$session_id run_cluster run-job --name lt-20261203t010101-ab12 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- up --database cloudsql --dispatch-image "$envimg" --db-login-secret scratch1
((RC == 0)) || fail "run-job exited $RC: $(cat "$tmp/out")"
[ ! -s "$fake/kubectl.log" ] || fail "run-job made a kubectl call: $(cat "$fake/kubectl.log")"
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
[ "$(jq .spec.template.spec.terminationGracePeriodSeconds <<<"$job")" = 600 ] ||
  fail "run-job's pod has no 600 s to delete the scratch instance of a Job that is deleted or past its deadline: $(jq -c .spec.template.spec <<<"$job")"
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
jq -e --arg s "$session_id" '.spec.template.metadata.labels["theorem.dev/omp-session"] == $s
  and [.spec.template.spec.containers[0].env[] | select(.name == "DISPATCH_SESSION_ID") | .value] == [$s]' <<<"$job" >/dev/null ||
  fail "run-job's pod does not carry the caller's session as its label and to cluster.sh: $(jq -c '.spec.template | [.metadata.labels, .spec.containers[0].env]' <<<"$job")"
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
local top_up=$tmp/run-job-top-up.json
printf '{"schema":1,"routes":[]}\n' >"$top_up"
run_cluster run-job --name lt-20261203t010101-cd34 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- tenfold --mix "$mixfile" --mix-top-up "$top_up" --schedule "$replay_schedule_file" --schedule-start-minute 39 --dump-bucket example-dump-bucket --dump-prefix dumps/2026-12-19T03:00:00Z/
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
[ "$(jq -r '.data["mix-top-up"]' <<<"$cm")" = "$(cat "$top_up")" ] ||
  fail "the ConfigMap does not carry the top-up file's bytes"
jq -e --arg p "$mountdir/mix-top-up/${top_up##*/}" '.spec.template.spec.containers[0].args | index("--mix-top-up") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  fail "the Job's top-up path loses its base name"
local problems="" file_flags=(mix schedule reuse-copy identity-sample broker-sample embed-sample legion-sample file-store-sample webhook-rates background-base github-fake-graphql-costs)
[ "$(jq -r '.data.schedule' <<<"$cm")" = "$(cat "$replay_schedule_file")" ] ||
  problems+="the ConfigMap does not carry the schedule's bytes"$'\n'
jq -e --arg p "$mountdir/schedule/${replay_schedule_file##*/}" '.spec.template.spec.containers[0].args | index("--schedule") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  problems+="the Job's schedule path loses its base name"$'\n'
jq -e --arg p "schedule/${replay_schedule_file##*/}" '.spec.template.spec.volumes[0].configMap.items | any(.key == "schedule" and .path == $p)' <<<"$job" >/dev/null ||
  problems+="the schedule volume item does not map its unchanged key to its base name"$'\n'
[ -z "$problems" ] || fail "${problems%$'\n'}"
! grep -qF -- "$mixfile" "$tmp/out" || fail "run-job left the local mix path in the manifest: $(grep -F -- "$mixfile" "$tmp/out")"
run_job_kinds "$doc"
local chatfile=$tmp/run-job-chat-sample.json gwfile=$tmp/run-job-gateway-sample.json mwfile=$tmp/run-job-merge-window-sample.json flag file
echo '{"day": "2026-12-01", "source": "a test", "lines": ["chat"]}' >"$chatfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": ["gateway"]}' >"$gwfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": [{"message": "mw"}]}' >"$mwfile"
run_cluster run-job --name lt-20261203t010101-ef56 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 \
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
run_cluster run-job --name graphql-costs --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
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
run_cluster run-job --name all-files --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- "${all_files[@]}"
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
run_cluster run-job --name privacy --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- up --chat-sample "$raw"
((RC == 0)) || fail "run-job could not filter the raw sample: $(cat "$tmp/out")"
! grep -q private "$tmp/out" || fail "raw sample fields reached the ConfigMap"
jq -e '.items[] | select(.kind == "ConfigMap") | .data["chat-sample"] | fromjson | .from == "2026-11-30T04:00:00Z" and (.lines[0] | contains("steps="))' "$tmp/out" >/dev/null ||
  fail "filtered sample lost its window or timing fields"
[ "$(sha256sum "$raw")" = "$source_before" ] || fail "sample filtering rewrote the operator input"
FAKE_SAMPLE_FILTER_REFUSE=1 run_cluster run-job --name privacy --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- up --chat-sample "$raw"
{ ((RC != 0)) && ! grep -q '"kind":' "$tmp/out" && ! grep -q private "$tmp/out"; } ||
  fail "run-job printed a manifest or the refused sample after filtering failed: $(cat "$tmp/out")"
local bigmix=$tmp/run-job-bigmix.json
head -c 1048577 /dev/zero | tr '\0' x >"$bigmix"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$bigmix" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job accepted a --mix file over the ConfigMap's 1 MiB limit"
grep -qF '1 MiB' "$tmp/out" || fail "run-job's refusal of an over-limit file does not name the limit: $(cat "$tmp/out")"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --schedule "$bigmix"
{ ((RC != 0)) && grep -qF -- '--schedule' "$tmp/out" && grep -qF '1 MiB' "$tmp/out"; } ||
  fail "run-job accepted a schedule over 1 MiB or did not name its limit"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 up
((RC != 0)) || fail "run-job accepted args with no -- separator"
grep -qF -- '--' "$tmp/out" || fail "run-job's refusal of a missing -- does not name it: $(cat "$tmp/out")"
run_cluster run-job --name x --namespace dispatch-scratch --image not-a-digest --active-deadline-seconds 10 -- up
((RC != 0)) || fail "run-job accepted an --image that is not a digest"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" -- up
((RC != 0)) || fail "run-job accepted a missing --active-deadline-seconds"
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
  grep -qF "the last 40 lines of $run_dir/logs/seed.log:" "$tmp/out"; } ||
  fail "in-cluster seed's stop did not print the last lines of the seed's log (exit $RC): $(cat "$tmp/out")"
FAKE_RC_FAIL_JOB=seed run_cluster seed --namespace "$ns"
{ ((RC != 0)) && grep -qF "loadgen seed ended with 1" "$tmp/out" && ! grep -qF 'the last 40 lines of' "$tmp/out"; } ||
  fail "seed's stop outside in-cluster mode printed a log's lines or did not stop (exit $RC): $(cat "$tmp/out")"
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
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file"
((RC == 0)) || fail "start --reuse-copy exited $RC: $(cat "$tmp/out")"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "start --reuse-copy ran no target guard: $(cat "$fake/guard-runs" 2>/dev/null)"
# shellcheck disable=SC2016 # The recorded command retains its positional parameter literally.
grep -qE -- '-copy-id "\$1".* sh copy-20261201T040000Z-m10$' "$fake/reuse-checks" || fail "start --reuse-copy did not check the file's copy-id for completeness: $(cat "$fake/reuse-checks" 2>/dev/null)"
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "start --reuse-copy did not scale the copy's Dispatch to 1"
guard_at=$(grep -n 'copy -check-target' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
check_at=$(grep -n 'copy -check-complete' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
scale_at=$(grep -n 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$guard_at" ] && [ -n "$check_at" ] && [ -n "$scale_at" ] && ((guard_at < check_at && check_at < scale_at)) ||
  fail "start --reuse-copy's order is not guard, completeness check, scale (lines $guard_at, $check_at, $scale_at)"
listener_up_before_dispatch 0 ||
  fail "start --reuse-copy on a database outside the pod, whose up started no listener, did not scale the listener to 1 and read ENVOY_NOTIFICATIONS before it scaled Dispatch up (kubectl.log: $(listener_lines 0))"
grep -q '^reuse-seed-finish sh -c' "$fake/runner-starts" || fail "start --reuse-copy started no runner job reuse-seed-finish: $(grep -oE '^[a-z-]+ sh -c' "$fake/runner-starts")"
grep -qE '/work/loadgen seed-finish -pg-file ' "$fake/runner-starts" ||
  fail "start --reuse-copy's reuse-seed-finish is not loadgen seed-finish -pg-file: $(grep -- /work/loadgen "$fake/runner-starts")"
healthz_at=$(grep -n 'http://127.0.0.1:8766/healthz' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
finish_at=$(grep -n 'sh reuse-seed-finish sh -c' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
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

reuse_up "$tmp/root-reuse-image"
jq '.image_migrated = true' "$reuse_file" >"$reuse_file.tmp" && mv "$reuse_file.tmp" "$reuse_file"
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file"
((RC == 0)) && grep -qF -- ' -image-migrated -timeout ' "$fake/runner-starts" ||
  fail "a reused image-migrated copy lost its schema-aware seed finish: $(cat "$tmp/out")"
jq -e '.copy_image_migrated == true' "$run_dir/state.json" >/dev/null ||
  fail "start did not keep the reused copy's image-migrated mode"
run_cluster down --namespace "$ns"
pass "start reads image-migrated mode from the reused copy record"
}

part_reuse_foreign() {

reuse_up "$tmp/root-reuse-foreign"
local malformed=$tmp/reuse-copy-malformed.json invalid
for invalid in '""' '7' 'null' '[]'; do
  jq --argjson id "$invalid" '.copy_id = $id' "$reuse_file" >"$malformed"
  run_cluster start --namespace "$ns" --reuse-copy "$malformed"
  ((RC != 0)) || fail "start --reuse-copy accepted a copy record without a nonempty string ID"
  { [ ! -s "$fake/reuse-checks" ] && [ ! -s "$fake/guard-runs" ] && ! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log"; } ||
    fail "start --reuse-copy ran a check or scaled Dispatch for a malformed copy ID"
done
FAKE_REUSE=foreign run_cluster start --namespace "$ns" --reuse-copy "$reuse_file"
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
export FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
local mix_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf "${embed_args[@]}")
local fimg fake_args dump_args=(--dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --private-projects "ACME,BETA")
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
  "${cloudsql_args[*]} --dump-bucket $restore_bucket --private-projects ACME,BETA --recovery-point $copy_recovery|--recovery-point is for a source no restore loaded; the copy reads" \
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
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA "${fake_args[@]}" "${big_args[@]}"
{ ((RC != 0)) && grep -qF "is 6426Gi, more than the 6390Gi the namespace's quota leaves for the Postgres claim (requests.storage 7032Gi, of which the hub's 3 claims of 214Gi take 642Gi); its window of 30 + 50400 s at --rate-multiple 10 and its pre-window phase of 0 s at --background-multiple 0 write 364140 B/s × (10 × (30 + 50400) + 0 × 0) = 183635802000 B (171.0 GiB) into each hub pod, which under the store watch's 80% stop line need a claim of 214Gi" "$tmp/out"; } ||
  fail "tenfold took hub claims for a 14 h window that the quota cannot hold beside its Postgres claim: $(cat "$tmp/out")"
no_create || fail "tenfold created something before refusing hub claims the quota cannot hold"
export FAKE_LOADGEN_FAIL=schedule-check
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA "${fake_args[@]}" "${mix_args[@]}" --schedule "$replay_schedule_file" --schedule-start-minute 39
unset FAKE_LOADGEN_FAIL
{ ((RC != 0)) && grep -qF "tenfold: loadgen schedule-check refused --schedule '$replay_schedule_file'; nothing was started: fake loadgen: schedule-check failed" "$tmp/out"; } ||
  fail "tenfold went on past its loadgen's refusal of the schedule: exit $RC: $(tail -n 3 "$tmp/out")"
grep -qxF -- "schedule-check -schedule $replay_schedule_file -schedule-start-minute 39 -duration 2m -mix $replay_mix_file -mix-hour peak" "$fake/loadgen.log" ||
  fail "tenfold did not give loadgen schedule-check the run's schedule, window, mix and hour: $(grep '^schedule-check' "$fake/loadgen.log")"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold created something or took the lock before loadgen schedule-check refused its schedule"
local before=0 from
[ ! -f "$fake/kubectl.log" ] || before=$(wc -l <"$fake/kubectl.log")
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA "${fake_args[@]}" "${mix_args[@]}"
((RC == 0)) || fail "tenfold exited $RC: $(cat "$tmp/out")"
from=$(awk -v b="$before" 'NR > b && index($0, "scale deployment listener --replicas 0") { print NR; exit }' "$fake/kubectl.log")
[ -n "$from" ] || fail "tenfold's restore did not stop the listener: $(listener_lines "$before")"
listener_up_before_dispatch "$from" ||
  fail "tenfold on a dump did not scale the listener its restore stopped back to 1 and read ENVOY_NOTIFICATIONS before the copy scaled a Dispatch up (kubectl.log: $(listener_lines "$from"))"
[ -n "$(doc_of StatefulSet postgres)" ] || fail "tenfold's up applied no Postgres StatefulSet"
grep -q '^ *storage: 6426Gi$' "$fake/applied.yaml" || fail "tenfold's claim is not 642.6 GiB at multiple 7 with 30% free (6426Gi): $(grep -n 'storage:' "$fake/applied.yaml")"
grep -q '^ *storage: 20Gi$' "$fake/applied.yaml" || fail "tenfold's 2 min window at multiple 10 did not take the hub claims' floor, 20Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" || fail "tenfold's restore did not load the dump: $(cat "$fake/restore-runs" 2>/dev/null)"
grep -qE "/work/loadgen copy -target incluster .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -max-multiple 7 -private-projects ACME,BETA -out /work/copy -copy-id [^ ]+ -write-targets-from " "$fake/runner-starts" ||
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
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${fake_args[@]}" "${mix_args[@]}" \
  --schedule "$replay_schedule_file" --schedule-start-minute 39
((RC == 0)) || fail "tenfold --database cloudsql exited $RC: $(cat "$tmp/out")"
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
pass "tenfold refuses production's data without --github-fake before external work, requires the webhook rates or their no-record reason with the fake, and leaves --merges-per-day optional; it runs up, restore, copy, replay-mix and down in order on the copy's Postgres pod with the claim of production's size at multiple 7 and the copy choosing its multiple from production's counts, writes the database's CPU, leaves the judge's input in the Job's log and runs no judge; on a database outside the pod it restores nothing; its refusals come before anything is created, loadgen schedule-check's of the schedule among them; its measured run carries -schedule and -schedule-start-minute only when --schedule is given, with the schedule's bytes copied into the step, after loadgen replay-plan checked the schedule against the new copy's record"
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
{ grep -q '^pr-heads sh -c' "$fake/runner-starts" &&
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
grep -qE '^tf [^ ]+ .* stand-ins\.json( |$)' "$fake/job-files-runs" || fail "replay-mix did not ship stand-ins.json with the step's files: $(cat "$fake/job-files-runs")"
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
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" --reuse-copy "${bad%%|*}" "${phase_args[@]}" \
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tfr
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold --reuse-copy took a phase it cannot hold to the copy's multiple: $(tail -n 3 "$tmp/out")"
  no_create || fail "tenfold created something before refusing a phase above the reused copy's multiple"
done
export FAKE_LOADGEN_FAIL=replay-plan
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" --reuse-copy "$reuse_file" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tfr --schedule "$replay_schedule_file"
unset FAKE_LOADGEN_FAIL
{ ((RC != 0)) && grep -qF "tenfold: loadgen replay-plan -source mix refused --schedule '$replay_schedule_file' with the copy's record $reuse_file; nothing was started: fake loadgen: replay-plan failed" "$tmp/out"; } ||
  fail "tenfold --reuse-copy went on past its loadgen's refusal of the schedule against the reused copy: exit $RC: $(tail -n 3 "$tmp/out")"
grep -qxF -- "replay-plan -source mix -schedule $replay_schedule_file -schedule-start-minute 0 -duration 2m -mix $replay_mix_file -mix-hour peak -copy $reuse_file -rate-multiple 10 -session-multiple 1" "$fake/loadgen.log" ||
  fail "tenfold --reuse-copy did not give loadgen replay-plan the reused copy's record: $(grep '^replay-plan' "$fake/loadgen.log")"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --reuse-copy created something or took the lock before loadgen replay-plan refused its schedule"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" \
  --reuse-copy "$reuse_file" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tfr
((RC == 0)) || fail "tenfold --reuse-copy exited $RC: $(cat "$tmp/out")"
[ -n "$(doc_of Deployment dispatch)" ] || fail "tenfold --reuse-copy's up applied no Dispatch Deployment"
[ -s "$fake/reuse-checks" ] || fail "tenfold --reuse-copy ran no completeness check"
# shellcheck disable=SC2016 # The recorded command retains its positional parameter literally.
grep -qE -- '-copy-id "\$1".* sh copy-20261201T040000Z-m10$' "$fake/reuse-checks" || fail "tenfold --reuse-copy did not check the file's copy-id: $(cat "$fake/reuse-checks")"
! grep -q '^copy-multiply ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy multiply; it must reuse the finished copy"
! grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy ranking; it must reuse the finished copy"
grep -q '^replay-mix-tfr ' "$fake/runner-starts" || fail "tenfold --reuse-copy did not run replay-mix"
in_order "reuse=$(kline 'copy -check-complete')" "private=$(kline '/work/loadgen copy -probe-visibility private ')" "check=$(kline '/work/loadgen copy -check-visibility private ')" "replay=$(kline 'run -source mix')"
grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold --reuse-copy's replay-mix did not run the mix"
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
pass "tenfold --reuse-copy runs up, start --reuse-copy (its guard and completeness check) with no copy step, then replay-mix and down, in that order, running no judge; with --schedule, loadgen replay-plan checks it against the reused copy's record before up makes anything"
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
for want in "          image: $image" '          command: [/usr/local/bin/envoy-dispatch, migrate]' '  backoffLimit: 2' \
  '      restartPolicy: OnFailure' '          terminationMessagePolicy: FallbackToLogsOnError'; do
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

local err='migrate: migrate database: 20261219120000_split_roles: column "roles" of relation "server_processes" already exists'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-failed
export FAKE_MIGRATE=carries
FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step that failed: $(cat "$tmp/out")"
{ grep -qF 'the migrate step failed: the Job migrate-dispatch of ' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "up's stop does not name the step's error: $(cat "$tmp/out")"
! grep -qE -- 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "up scaled a server of a build whose migrate step failed"
grep -qF -- "$err" "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log || fail "logs/migrate-dispatch.log does not keep the Job's log"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed step exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-pod-gone
FAKE_MIGRATE_POD_GONE=1 FAKE_MIGRATE_POLLS=2 FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step whose pod the Job controller deleted: $(cat "$tmp/out")"
stop=$(grep -F 'the migrate step failed: the Job migrate-dispatch of ' "$tmp/out") || stop=""
{ grep -qF -- "$err" <<<"$stop" && ! grep -qF 'timed out waiting for the condition' <<<"$stop"; } ||
  fail "up's stop does not name the message the deleted pod left while the Job ran: $(cat "$tmp/out")"
grep -qF -- "$err" "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log ||
  fail "logs/migrate-dispatch.log does not keep the deleted pod's last message: $(cat "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log)"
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
pass "a migrate Job that fails stops up, naming the step's error, with no server scaled, also where the Job controller deleted its pod; --no-migrate-job runs no Job and stops on /readyz's answer"
}

part_migrate_failed_rolls() {

local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_fleet=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb old jobfiles
local err='migrate: migrate database: 20261219120000_split_roles: column "roles" of relation "server_processes" already exists'
export FAKE_MIGRATE=carries
replay_mix_setup "$tmp/root-migrate-failed-roll"
old=$(jq -r .images.dispatch "$run_dir/state.json")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollout-at 30s --to-commit "$commit_roll"
((RC != 0)) || fail "replay-mix went on past the to-build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--rollout-at stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix's stop does not name the step's error: $(cat "$tmp/out")"
{ [ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$old" ] && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ]; } ||
  fail "state.json moved to the build whose migrate step failed: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qxF "          image: $old" <<<"$(doc_of Deployment dispatch)" || fail "a Deployment was rolled to the build whose migrate step failed"
grep -qx 'replay-mix-mf' "$fake/runner-stops" || fail "the run's loadgen run was not stopped: $(cat "$fake/runner-stops" 2>/dev/null)"

base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-fleet --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$commit_ok:1,$commit_fleet:1"
((RC != 0)) || fail "replay-mix --fleet went on past a build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--fleet stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix --fleet's stop does not name the step's error: $(cat "$tmp/out")"
[ -n "$(jobs_created migrate-dispatch-aaaaaaaaaaaa "$base")" ] || fail "replay-mix --fleet ran no migrate Job of its first build"
! grep -q '^  name: dispatch-[0-9a-f]\{12\}$' "$fake/applied.yaml" || fail "replay-mix --fleet rendered a build Deployment although the first build's migrate step failed"
! awk -v b="$base" 'NR > b && /scale deployment dispatch-[0-9a-f]+ --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "replay-mix --fleet scaled a build up although the first build's migrate step failed"
[ -z "$(rline 'run -source mix')" ] || fail "replay-mix --fleet started the replay although a build's migrate step failed"

base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-rb --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_roll"
((RC != 0)) || fail "replay-mix --rollback-after-ddl went on past the older build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--rollback-after-ddl stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix --rollback-after-ddl's stop does not name the step's error: $(cat "$tmp/out")"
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
      if (text ~ /scale_to +("\$\{P\})?(dispatch-)?listener"?([ ;)]|$)/) next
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
  [dispatch_start]=guarded
  [dispatch_rollout]=guarded
  [copy_run]=guarded
  [replay_prepare_start_dispatch]=guarded
  [replay_fleet_build_up]=guarded
  [replay_rollback_after_ddl]=guarded
  [after_hour_servers_up]=guarded
  [up_run]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [redeploy_apply]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [github_fake_start]="exempt: it renders each Deployment at 0 replicas again with the merge window, of the build state.json names, whose probe set its migrate step setting and readiness path; dispatch_start, which its callers run next, runs the migrate step before it scales any of them"
  [stub_embed_start]="exempt: it rolls the run's own Deployments, of the build whose probe and migrate step ran before its servers first started, to a render that adds the stub embedder"
  [replay_phase_stop_pods]="exempt: it scales the run's own api and rooms Deployments, of the build whose probe and migrate step ran before its servers first started, back to their replicas once step 4 of the pre-window phase, which runs on layout split and so beside no --fleet build, has seen their pods gone"
  [replay_prewindow]="exempt: it scales the run's own dispatch-worker, of the build whose probe and migrate step ran before its servers first started, back to its replicas at step 7 of the pre-window phase, which runs on layout split and so beside no --fleet build, after its step 2 scaled it to 0"
  [prepare_natsfree_apply]="exempt: it renders a Dispatch with no NATS at 0 replicas; prepare_fill and prepare_m1_build scale it"
  [prepare_fill]="exempt: prepare_run runs it after prepare_migrate, which runs the head's build's migrate step on dispatch wherever up's probe of the build's image found migrate (state.json migrate_step) and up took no --no-migrate-job, as dispatch_start's condition is"
  [prepare_m1_build]="exempt: it starts the head's build on the 1x clone, a clone of dispatch made after prepare_migrate and prepare_fill ran that build on it"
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
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
api=$(doc_of Deployment dispatch)
{ [ -n "$api" ] && [ -z "$(doc_of Deployment dispatch-worker)" ]; } || fail "layout all does not render one Deployment of Dispatch"
! grep -q 'DISPATCH_ROLES' <<<"$api" || fail "layout all sets DISPATCH_ROLES"
selects "$(doc_of Service dispatch)" "$api" || fail "layout all's Service does not select its pods"
jq -e '.layout == "all" and .deployments == [{name: "dispatch", roles: ["all"], replicas: 1, cpu: "16", memory: "32Gi", pools: {}}]' \
  "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not keep layout all"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"

for bad in "--layout both|--layout 'both' is not all" "--api-replicas 2|--api-replicas is only for --layout split" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_OUTBOX=2|sizes DISPATCH_POOL_SIZE_OUTBOX, a pool the api,rooms Deployment does not open" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_NOPE=2|holds 'DISPATCH_POOL_SIZE_NOPE=2', which is not SETTING=SIZE" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_SHARED=0|gives DISPATCH_POOL_SIZE_SHARED '0', not a whole number" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_SHARED=8,DISPATCH_POOL_SIZE_SHARED=9|gives DISPATCH_POOL_SIZE_SHARED twice" \
  "--layout split --worker-cpu 0|--worker-cpu '0' is not whole cores"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing ${bad%%|*}"
done
pass "layout all still renders the one Deployment of every role with no roles setting, and every malformed layout flag is refused by name before anything is created"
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
)
pass "the sampler streams every Dispatch pod of every Deployment, the worker's among them, and each line names the pod's Deployment"
}

part_layout_json() {

replay_mix_setup "$tmp/root-layout-json" --layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi \
  --api-pools DISPATCH_POOL_SIZE_SHARED=48 --worker-cpu 4 --worker-memory 8Gi
split_pods
printf '{"at":"2026-12-20T10:00:00.000000Z","role":"dispatch","deployment":"dispatch-worker","pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,"throttled_usec":0,"cpu_max":"400000 100000","memory_current":1,"inactive_file":0,"memory_max":"max","error":""}\n' >>"$run_dir/cgroup.jsonl"
FAKE_CP_GROWING=$run_dir/cgroup.jsonl run_cluster replay-mix --namespace "$ns" lj --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix on layout split exited $RC: $(cat "$tmp/out")"
jq -e '. == {layout: "split",
  deployments: [{name: "dispatch", roles: ["api", "rooms"], replicas: 2, cpu: "8", memory: "16Gi", pools: {DISPATCH_POOL_SIZE_SHARED: "48"}},
    {name: "dispatch-worker", roles: ["worker"], replicas: 1, cpu: "4", memory: "8Gi", pools: {}}],
  pods: [{pod: "dispatch-a1", deployment: "dispatch", roles: ["api", "rooms"]}, {pod: "dispatch-a2", deployment: "dispatch", roles: ["api", "rooms"]},
    {pod: "dispatch-worker-w1", deployment: "dispatch-worker", roles: ["worker"]}]}' "$run_dir/steps/lj/layout.json" >/dev/null ||
  fail "layout.json does not give the layout, each Deployment and each pod's Deployment and roles: $(cat "$run_dir/steps/lj/layout.json" 2>/dev/null)"
cmp -s "$run_dir/steps/lj/layout.json" "$fake/runner/work/steps/lj/layout.json" || fail "layout.json did not reach the runner's step directory"
grep -qF '"pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,' "$fake/runner/work/steps/lj/cgroup.jsonl" 2>/dev/null ||
  fail "the run's cgroup samples did not reach the runner's step directory"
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
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on layout split exited $RC: $(cat "$tmp/out")"
pass "replay-mix writes layout.json (the layout, each Deployment's roles, replicas, pod size and pool sizes, each pod's Deployment and roles), puts it and the cgroup samples in the runner's step directory before judge-input, logs the copy's Deployments, pods and endpoints at the window's start, stops each Deployment, and refuses --fleet on layout split"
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

local envimg oldimg mix_args incluster_args seed_fake_args bad seed_flags flags run_dir created seedfin_at mult_at run_at created_at trigger_at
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
grep -qE "/work/loadgen copy -target incluster .* -multiple 1 -private-projects none -out /work/copy -copy-id [^ ]+ -recovery-point $created -write-targets-from 1970-01-01T00:00:00Z -write-targets-to $seed_to( |$)" "$fake/runner-starts" ||
  fail "tenfold --seed's multiply is not at multiple 1, with no private project, from the seed's created_at $created, with the seed's own events before $seed_to, its end, as its write targets: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
seedfin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
mult_at=$(grep -n -m1 'copy-multiply' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'run -source mix' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$seedfin_at" ] && [ -n "$mult_at" ] && [ -n "$run_at" ] && ((seedfin_at < mult_at && mult_at < run_at)); } ||
  fail "tenfold --seed's order is not the seed, the copy, replay-mix (kubectl.log lines $seedfin_at, $mult_at, $run_at)"
grep '^replay-mix-ts ' "$fake/runner-starts" | grep -qF -- ' -attribution-stage 120 -attribution-repos cybermonklabs/legion,theorem-labs/agent-infra ' ||
  fail "tenfold --seed's replay does not stage the attribution pass as its window opens: $(grep '^replay-mix-ts ' "$fake/runner-starts")"
grep -q 'create database dispatch template dispatch_seed' "$fake/kubectl.log" || fail "tenfold --seed did not make database dispatch again from the seed"
created_at=$(awk '/create database dispatch template dispatch_seed/ { print NR; exit }' "$fake/kubectl.log")
trigger_at=$(awk -v t='psql -X -U dispatch -d dispatch -v ON_ERROR_STOP=1 -At -c -- the commit-time trigger of loadgen trigger-sql' 'index($0, t) { n = NR } END { print n }' "$fake/kubectl.log")
{ [ -n "$trigger_at" ] && ((created_at < trigger_at)); } ||
  fail "tenfold --seed did not install loadgen trigger-sql's commit trigger on database dispatch once it made it again (create at kubectl.log line $created_at, trigger at ${trigger_at:-none})"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed did not run down (the lock is still there)"
pass "in-cluster tenfold --seed runs up, the seed (loadgen seed, seed-refs, seed-finish) and no restore, makes database dispatch again from it with loadgen trigger-sql's commit trigger, copies at multiple 1 with no private project from the seed's own created_at, then replay-mix, whose run stages the attribution pass as its window opens, and down; it refuses the dump's flags, --database cloudsql and copy's flags beside it, --seed-image without it, --seed with no --github-fake or no --merges-per-day, and a --background-multiple above --seed-multiple, before anything is created"
}

part_tenfold_seed_stops() {

local envimg oldimg mix_args incluster_args seed_fake_args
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

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-runner-log
FAKE_STAND_IN_DOWN=stub-broker run_cluster tenfold "${incluster_args[@]}" "${seed_fake_args[@]}" --seed "${mix_args[@]}"
{ ((RC != 0)) && grep -qF 'its log is /work/logs/stub-broker.log in the runner pod' "$tmp/out" &&
  grep -qF 'the last 40 lines of /work/logs/stub-broker.log in the runner pod:' "$tmp/out" && grep -qxF 'fake runner log tail' "$tmp/out"; } ||
  fail "in-cluster, the stop that names the stand-in's log in the runner pod did not print its last lines (exit $RC): $(tail -n 5 "$tmp/out")"
pass "in-cluster, a stop of tenfold --seed that names a stand-in's log in the runner pod prints its last lines"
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

local refusal='20261111210103 refuses: ' mark restore creates create complete scale prepare err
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
  grep -qF "$err" "$tmp/out" || fail "replay-prepare lost the migrate error: $(cat "$tmp/out")"
  [ -z "$(kube_after "$mark" 'scale deployment dispatch --replicas 1')" ] || fail "replay-prepare scaled Dispatch after a failed migration"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-prepare exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "replay-prepare prepares the restored fixture before one fail-fast migrate Job and never repairs or retries a failed migration"
}

part_copy_rank_migrate() {

local mark job create complete scale clone make dep image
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
{ tail -n1 "$tmp/out" | grep -F 'copy: the migrate step failed: the Job migrate-dispatch-rank of ' | grep -qF -- "$err"; } ||
  fail "copy's stop does not name the ranking copy's migrate step and its error: $(tail -n1 "$tmp/out")"
[ -z "$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')" ] || fail "copy scaled dispatch-rank on a ranking copy whose migrate step failed"
! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null || fail "copy applied dispatch-rank on a ranking copy whose migrate step failed"
[ ! -s "$fake/rank-clone-runs" ] || fail "copy ranked the source through a dispatch-rank whose migrate step failed"
unset FAKE_MIGRATE
pass "a failed migrate step of the ranking copy stops copy with the step's error before dispatch-rank is applied, scaled or ranked through"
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
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job carried --mix and --reuse-copy files of 1200000 bytes together"
grep -qF "the files the cluster.sh args name are 1200000 bytes together (--mix '$mix' 600000 bytes, --reuse-copy '$chat' 600000 bytes), over the 1 MiB (1048576 bytes)" "$tmp/out" ||
  fail "run-job's refusal of files over 1 MiB together does not name each file and the sum: $(cat "$tmp/out")"
head -c 524288 /dev/zero | tr '\0' x >"$mix"
head -c 524288 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --dump-bucket example-dump-bucket
((RC == 0)) || fail "run-job refused files of exactly 1048576 bytes together: $(cat "$tmp/out")"
total=$(jq '[.items[] | select(.kind == "ConfigMap") | .data[] | length] | add' "$tmp/out")
[ "$total" = 1048576 ] || fail "run-job's ConfigMap does not carry the two files' 1048576 bytes: $total"
printf x >"$schedule"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --schedule "$schedule"
{ ((RC != 0)) && grep -qF '1048577 bytes together' "$tmp/out" && grep -qF -- "--schedule '$schedule' 1 bytes" "$tmp/out"; } ||
  fail "run-job omitted the schedule from the combined 1 MiB bound"
head -c 524287 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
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
grep -q '^replay-mix-wp .* -step-parts pod_restarts,pg_statements,hub_store,layout,background,stand_ins,bus_stream,ci_lane ' "$fake/runner-starts" ||
  fail "loadgen run did not declare its pod, statements, hub, layout, background, stand-in and bus stream parts: $(grep '^replay-mix-wp ' "$fake/runner-starts")"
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
grep -qE -- "get --raw /api/v1/namespaces/$ns/pods\\?watch=1&labelSelector=dispatch-loadtest%2Frun%3D$run&resourceVersion=4242&timeoutSeconds=[0-9]+$" "$fake/kubectl.log" ||
  fail "replay-mix did not watch the run's pods from the start listing's resourceVersion: $(grep -F -- 'watch=1' "$fake/kubectl.log")"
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
  for c in "10 10 1h 1h 26327322000 31" "10 10 3h 1h 52545402000 62" "10 10 15m 15m 6663762000 20" \
    "1 2 5m 10m 447892200 20" "1 - - 5m 120166200 20"; do
    read -r r m t w bytes gi <<<"$c"
    OPT=([rate-multiple]=$r [duration]=$w)
    [ "$m" = - ] || OPT+=([background-multiple]=$m [phase-duration]=$t)
    hub_claim_inputs
    hub_claim_size
    [ "$HUB_NEED_BYTES $HUB_NEED_GI" = "$bytes $gi" ] ||
      fail "a run at --rate-multiple $r, --background-multiple $m, --phase-duration $t and --duration $w needs $HUB_NEED_BYTES B and a ${HUB_NEED_GI}Gi claim, not $bytes B and ${gi}Gi: $HUB_NEED_WORDS"
  done
  OPT=()
  streams=$RUN_DIR/$HUB_STREAM_READINGS
  rm -f -- "$streams"
  printf '%s\n' '1000000 5000' '1500000 5000' '3000000 5000' >"$fake/hub-streams"
  utc_now() { date -u -d "@$hub_clock" +%Y-%m-%dT%H:%M:%SZ; }
  for hub_clock in "$clock_start" $((clock_start + 900)) $((clock_start + 1800)); do
    FAKE_HUB_STREAMS=$fake/hub-streams hub_stream_poll "$streams" || fail "the read of each stream's bytes through nats-box failed"
  done
  unset -f utc_now
  hub_store_json "$clock_start" $((clock_start + 1800)) >"$tmp/hub-store-streams.json"
  jq -e --arg a "$(date -u -d "@$clock_start" +%Y-%m-%dT%H:%M:%SZ)" --arg b "$(date -u -d "@$((clock_start + 1800))" +%Y-%m-%dT%H:%M:%SZ)" \
    '.streams == [{stream: "ENVOY_NOTIFICATIONS", replicas: 3, first_at: $a, last_at: $b, first_bytes: 1000000, last_bytes: 3000000, growth_bytes_per_hour: 4000000,
        max_bytes: 134833684480, discard: "old"},
      {stream: "KV_interests", replicas: 3, first_at: $a, last_at: $b, first_bytes: 5000, last_bytes: 5000, growth_bytes_per_hour: 0,
        max_bytes: 50776440832, discard: "new"}]
    and .stream_growth_bytes_per_hour_per_replica == 4000000 and .max_file_store == 206158430208' "$tmp/hub-store-streams.json" >/dev/null ||
    fail "hub-store.json does not give each stream's growth an hour over the run with its limit, one hub pod's growth and the hub's max_file_store: $(jq -c '{streams, stream_growth_bytes_per_hour_per_replica, max_file_store}' "$tmp/hub-store-streams.json")"
  grep -qF -- "exec nats-box-7f6d -c nats-box -- sh -c for s in \$(nats --server \"\$1\" stream ls --names); do nats --server \"\$1\" stream info \"\$s\" --json; done sh nats://nats.$ns.svc:4222" "$fake/kubectl.log" ||
    fail "the streams' bytes were not read with nats stream info --json of each stream nats stream ls names, in the run's nats-box: $(grep -F 'stream ls' "$fake/kubectl.log" | tail -n 2)"
  pass "hub-store.json gives each stream's growth an hour over the run from its stored bytes, read through the run's nats-box, its replicas and its own limit (max_bytes, discard), one hub pod's growth an hour, and the hub's max_file_store from its monitoring endpoint"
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
{ ((RC == 1)) && grep -qF "up: the hub's claims nats-js-nats-1, nats-js-nats-2 (31Gi each) did not exist within 120 s of its apply; the run's claims sum to 193Gi (the Postgres claim of 100Gi and the hub's 3 × 31Gi), and a namespace quota below them (requests.storage, which the runner cannot read) is the usual cause" "$tmp/out"; } ||
  fail "up with the claims of nats-1 and nats-2 missing did not die naming them, their size, the run's sum of claims and the quota (exit $RC): $(cat "$tmp/out")"
! grep -q ' rollout status ' "$fake/kubectl.log" || fail "up waited on a rollout with the hub's claims missing: $(grep ' rollout status ' "$fake/kubectl.log")"
[ "$(grep -cF -- "-n $ns get pvc -l dispatch-loadtest/run=$claims_run -o name" "$fake/kubectl.log")" = 13 ] && [ "$(grep -cx 10 "$fake/sleep.log")" = 12 ] ||
  fail "up did not read the run's claims every 10 s for 120 s: $(grep -c ' get pvc ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused up exited $RC: $(cat "$tmp/out")"
reset_fake
unset FAKE_HUB_PVCS
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --nats-volume 1467Gi --pg-volume 2632Gi
{ ((RC == 1)) && grep -qF -- "--pg-volume 2632Gi is more than the 2631Gi the namespace's quota leaves for the Postgres claim (requests.storage 7032Gi, of which the hub's 3 claims of 1467Gi take 4401Gi)" "$tmp/out"; } ||
  fail "up did not reserve all three 1467Gi hub claims before checking the Postgres claim: exit $RC: $(cat "$tmp/out")"
no_create || fail "up created something before refusing claims above the namespace's quota"
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --nats-volume 1467Gi
((RC == 0)) || fail "up with every hub claim there exited $RC: $(cat "$tmp/out")"
{ [ "$(jq -r .hub_claim_gi "$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/state.json")" = 1467 ] &&
  [ "$(grep -c '^ *storage: 1467Gi$' "$fake/applied.yaml")" = 1 ]; } ||
  fail "up --nats-volume 1467Gi did not size the hub's three claims and record the size: $(grep -n 'storage:' "$fake/applied.yaml")"
{ [ "$(grep -c ' get pvc -l ' "$fake/kubectl.log")" = 1 ] && ! grep -qx 10 "$fake/sleep.log" 2>/dev/null; } ||
  fail "up with every hub claim there did not read them once and go on: $(grep -c ' get pvc -l ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "up reads the run's hub claims after its applies and, with any missing after 120 s, dies naming them, their size and the run's sum of claims before any rollout wait; with every claim there it reads them once and goes on, and --nats-volume sizes each of the three"
}

readonly tool_configmap=example-scratch-tool tool_key=scratch-tool.py
tool_args=(--instance-prefix "$cloudsql_prefix" --tool-configmap "$tool_configmap" --tool-key "$tool_key")
readonly scratch_image=gcr.io/google.com/cloudsdktool/google-cloud-cli@sha256:98c1ee595323614b2047419ac313080c65c033d166eca1f8d642ea6925d47a25
readonly scratch_addr=10.9.8.7
scratch_env() {
  export "DSN_HOST=$scratch_addr" DSN_PORT=5432 DSN_USER=postgres "DSN_PASSWORD=$cloudsql_pw" DSN_SSLMODE=require "DSN_INSTANCE=$1"
}
delete_after() {
  date -u -d "@$((EPOCHSECONDS + $1 * 3600))" +%Y-%m-%dT%H:%M:%SZ
}
export FAKE_SCRATCH_SUFFIX=q7x2k9
scratch_full() {
  printf '%s%s-%s' "$cloudsql_prefix" "$1" "$FAKE_SCRATCH_SUFFIX"
}
scratch_doc() {
  awk '/^---$/ { if (doc != "") last = doc; doc = ""; next } { doc = doc $0 "\n" } END { printf "%s", last }' "$fake/scratch-sql.yaml" |
    PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))'
}
scratch_verbs() { cut -d' ' -f2- "$fake/scratch-sql-calls" 2>/dev/null || true; }
kline() { grep -nF -- "$1" "$fake/kubectl.log" | cut -d: -f1 | if [ "${2:-first}" = last ]; then tail -n1; else head -n1; fi; }
in_order() {
  local kv prev="" ok=true
  for kv in "$@"; do
    [ -n "${kv#*=}" ] || ok=false
    if [ -n "$prev" ] && [ -n "${kv#*=}" ] && ((prev >= ${kv#*=})); then ok=false; fi
    prev=${kv#*=}
  done
  "$ok" || fail "out of order or missing (kubectl.log lines): $*"
}

part_scratch_sql() {

local part=t1 inst bad args doc job inst_file created read_at deleted other_image da far long
inst=$(scratch_full "$part")
da=$(delete_after 4) far=$(delete_after 37) long=$(printf 'p%.0s' {1..40})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-scratch-sql FAKE_FAST_SLEEP=10
inst_file=$LOADTEST_CLUSTER_ROOT/instances/instance-$inst.json
for bad in "create Bad_Part $da|PART 'Bad_Part' is not" "create $long $da|PART '$long' is not" \
  "create $part 2020-01-01T00:00:00Z|DELETE_AFTER '2020-01-01T00:00:00Z' is not a UTC time" "create $part $far|DELETE_AFTER '$far' is not a UTC time" \
  "create $part ${da%Z}|DELETE_AFTER '${da%Z}' is not a UTC time" "create $part 4|DELETE_AFTER '4' is not a UTC time" \
  "create $part $da --tier db-custom-2-7680;id|--tier 'db-custom-2-7680;id' is not" "create $part $da --flag max_connections|--flag 'max_connections' is not" \
  "create $part $da --edition STANDARD|--edition 'STANDARD' is not" "set $inst|set takes NAME and at least one SHAPE flag" \
  "set $inst --tier db-custom-2-7680 --zone us-central1-a|--zone is create's alone" "keep $inst $da|VERB 'keep' is not one of" \
  "clone $inst $da|clone takes SOURCE PART DELETE_AFTER" "clone other-instance $part $da|'other-instance' is not a scratch instance's name" \
  "restart other-instance|'other-instance' is not a scratch instance's name"; do
  read -r -a args <<<"${bad%%|*}"
  run_cluster instance --namespace "$ns" "${tool_args[@]}" "${args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "instance took ${bad%%|*}: $(cat "$tmp/out")"
done
run_cluster instance --namespace "$ns" --tool-configmap "$tool_configmap" --tool-key "$tool_key" delete "$inst"
{ ((RC != 0)) && grep -qF -- '--instance-prefix <prefix> is required' "$tmp/out"; } || fail "instance took no --instance-prefix: $(cat "$tmp/out")"
run_cluster instance --namespace "$ns" --instance-prefix "$cloudsql_prefix" --tool-key "$tool_key" delete "$inst"
{ ((RC != 0)) && grep -qF -- '--tool-configmap <name> is required' "$tmp/out"; } || fail "instance took no --tool-configmap: $(cat "$tmp/out")"
run_cluster instance --namespace "$ns" "${tool_args[@]}" --scratch-sql-image not-a-digest delete "$inst"
{ ((RC != 0)) && grep -qF -- "--scratch-sql-image 'not-a-digest' is not" "$tmp/out"; } || fail "instance took an image named by no digest: $(cat "$tmp/out")"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused instance call created the tool's Job: $(cat "$fake/scratch-sql-calls")"

run_cluster instance --namespace "$ns" "${tool_args[@]}" create "$part" "$da" --tier db-custom-N4-48-393216 --edition ENTERPRISE_PLUS --regional \
  --data-cache --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200 --flag max_connections=500 --flag cloudsql.iam_authentication=on --zone us-central1-a
((RC == 0)) || fail "instance create exited $RC: $(cat "$tmp/out")"
doc=$(scratch_doc) || fail "the tool's Job is not YAML: $(cat "$fake/scratch-sql.yaml")"
jq -e --arg p "$part" --arg da "$da" '.spec.template.spec.containers[0].args == ["create", $p, $da, "--tier", "db-custom-N4-48-393216", "--edition", "ENTERPRISE_PLUS",
  "--regional", "--data-cache", "--storage-type", "HYPERDISK_BALANCED", "--iops", "60000", "--throughput", "1200", "--flag", "max_connections=500",
  "--flag", "cloudsql.iam_authentication=on", "--zone", "us-central1-a"]' <<<"$doc" >/dev/null ||
  fail "the tool's Job does not carry the verb and its arguments as its args list: $(jq -c '.spec.template.spec.containers[0].args' <<<"$doc")"
jq -e --arg img "$scratch_image" --arg cm "$tool_configmap" --arg key "$tool_key" '.spec.template.spec as $s | $s.containers[0] as $c
  | $c.image == $img and $c.command == ["python3", ("/opt/dispatch-scratch-sql/" + $key)]
  and $s.serviceAccountName == "dispatch-copy-restore" and $s.automountServiceAccountToken == true and $s.restartPolicy == "Never"
  and $s.hostAliases == [{ip: "199.36.153.8", hostnames: ["sqladmin.googleapis.com"]}]
  and $s.volumes[0].configMap.name == $cm and ($s.volumes[0].configMap | has("items") | not)
  and $c.volumeMounts[0].mountPath == "/opt/dispatch-scratch-sql" and $c.volumeMounts[0].readOnly == true
  and .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 9900
  and ([$c.env[] | select(.name == "DISPATCH_SCRATCH_WAIT") | .value] == ["7200"])' <<<"$doc" >/dev/null ||
  fail "the tool's Job is not the pinned image running the ConfigMap's script from /opt/dispatch-scratch-sql as the restore identity, with the whole ConfigMap mounted there, sqladmin.googleapis.com at Google's private address, backoffLimit 0, the tool's wait and a margin as its deadline and DISPATCH_SCRATCH_WAIT that deadline less the margin: $doc"
jq -e --arg i "$inst" --arg a "$scratch_addr" '.name == $i and .address == $a and .secret == ($i + "-login") and .tier == "db-custom-N4-48-393216"
  and .edition == "ENTERPRISE_PLUS" and .zone == "us-central1-a"' "$inst_file" >/dev/null 2>&1 ||
  fail "instance create did not keep the tool's instance line under the name the tool gave: $(ls "$LOADTEST_CLUSTER_ROOT/instances")"
grep -qF "\"address\":\"$scratch_addr\"" "$tmp/out" || fail "instance create did not print the instance line: $(cat "$tmp/out")"
job=$(jq -r .metadata.name <<<"$doc")
created=$(awk -v j="$job" '$1 == "create" && $2 == j { print $3 }' "$fake/scratch-sql-events")
read_at=$(kline "logs job/$job")
deleted=$(awk -v j="$job" '$1 == "delete" && $2 == j { print $3 }' "$fake/scratch-sql-events")
in_order "create=$created" "log=$read_at" "delete=$deleted"

rm -f -- "$inst_file"
: >"$fake/scratch-sql-calls"
FAKE_SCRATCH_SQL_FAIL=create run_cluster instance --namespace "$ns" "${tool_args[@]}" create "$part" "$da"
((RC == 1)) || fail "a failed create exited $RC, not 1: $(cat "$tmp/out")"
{ grep -qF 'Cloud SQL refused the operation: quota exceeded for the tier' "$tmp/out" && grep -qF 'ended Failed (exit 1)' "$tmp/out" && grep -qF 'It is not retried' "$tmp/out"; } ||
  fail "the tool's failure does not carry its reason, its exit status and that it is not retried: $(cat "$tmp/out")"
[ "$(wc -l <"$fake/scratch-sql-calls")" = 1 ] || fail "a failed create ran the tool more than once: $(cat "$fake/scratch-sql-calls")"
[ "$(scratch_verbs)" = "create $part $da" ] || fail "a create without --zone gave the tool a zone: $(scratch_verbs)"
job=$(scratch_doc | jq -r .metadata.name)
grep -q "^delete $job " "$fake/scratch-sql-events" || fail "the failed tool's Job $job was not deleted: $(cat "$fake/scratch-sql-events")"
[ -z "$(ls "$LOADTEST_CLUSTER_ROOT/instances/"instance-*.json 2>/dev/null)" ] || fail "a failed create kept an instance file: $(ls "$LOADTEST_CLUSTER_ROOT/instances")"

other_image=gcr.io/example/scratch-tool@sha256:$(printf 'c%.0s' {1..64})
run_cluster instance --namespace "$ns" "${tool_args[@]}" --scratch-sql-image "$other_image" delete "$inst"
((RC == 0)) || fail "instance delete exited $RC: $(cat "$tmp/out")"
[ "$(scratch_doc | jq -c '[.spec.template.spec.containers[0].image, .spec.template.spec.containers[0].args]')" = "[\"$other_image\",[\"delete\",\"$inst\"]]" ] ||
  fail "instance --scratch-sql-image did not run delete in that image: $(scratch_doc | jq -c .spec.template.spec.containers[0])"
pass "cluster.sh instance validates the verb and each argument (create's and clone's PART, every full NAME, and a DELETE_AFTER that is no UTC time after now and within 36 hours among them) before any Job, runs the tool in a Job of the pinned image (or --scratch-sql-image's) as the restore identity with the whole ConfigMap mounted and the verb and its arguments as the args list, keeps a create's instance line under the name the tool gave, names a failed verb's reason and exit status and runs it once, and deletes the Job after reading its log either way"
}

restore_cloudsql_setup() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  export "${dsn_sentinel_env[@]}"
}

part_restore_cloudsql() {

local run run_dir doc want
restore_cloudsql_setup "$tmp/root-restore-cloudsql"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --db-empty
{ ((RC != 0)) && grep -qF -- '--db-empty is only for --database cloudsql' "$tmp/out"; } || fail "up on the pod took --db-empty: $(cat "$tmp/out")"
no_create || fail "up created something before refusing --db-empty"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --db-empty
((RC == 0)) || fail "up --database cloudsql --db-empty exited $RC: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "up --db-empty ran a target guard on an instance that holds no dispatch yet: $(cat "$fake/guard-runs")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
FAKE_EXEC_DROPPED="loadgen restore" run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --jobs 8
((RC == 0)) || fail "restore into the Cloud SQL instance, whose exec lost its connection, exited $RC: $(cat "$tmp/out")"
[ "$(grep -oE '^exec-ended$|delete job -l .*role=restore' "$fake/kubectl.log" | cut -d' ' -f1 | paste -sd' ')" = "exec-ended delete" ] ||
  fail "the restore's Job was deleted before the restore had ended, once its exec had lost its connection: $(grep -nE '^exec-ended$|delete job -l' "$fake/kubectl.log")"
[ "$(sed -n 1,5p "$fake/pod-calls")" = "guard postgres restore-create
psql postgres create database dispatch
guard dispatch
restore
psql dispatch create extension if not exists pg_stat_statements" ] ||
  fail "the restore's pod did not run the guard on postgres before create database, then the guard on dispatch before the restore: $(cat "$fake/pod-calls")"
[ ! -s "$fake/guard-runs" ] || fail "something opened the instance from the runner before the restore's guard: $(cat "$fake/guard-runs")"
doc=$(awk '/^# restore.yaml:/ { on = 1; doc = "" } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml")
for want in "name: $cloudsql_secret" 'key: user' 'key: password' "value: \"$cloudsql_host\"" 'value: require' "value: \"$cloudsql_instance\"" \
  "bucketName: $restore_bucket" 'serviceAccountName: dispatch-copy-restore'; do
  grep -qF -- "$want" <<<"$doc" || fail "the restore Job lacks '$want': $doc"
done
! grep -q 'login=none' "$fake/psql-runs" || fail "a psql of the restore's pod had its login from somewhere other than its environment: $(grep login=none "$fake/psql-runs")"
[ "$(grep -c -- ' -dsn-file ' "$fake/loadgen.log")" = 3 ] || fail "loadgen in the restore's pod did not read each DSN from a file: $(cat "$fake/loadgen.log")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/loadgen.log" "$fake/psql-runs" "$fake/restore-runs" "$fake/created.yaml" "$run_dir" ||
  fail "the login's password is on a command line or in a recorded file"
jq -e --arg s "$restore_snapshot" --arg p "$restore_prefix" --arg r "$restore_start" '.restore.snapshot == $s and .restore.dump_prefix == $p
  and .restore.build_started_at == $r and .restore.size_bytes == 10737418240' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the restore: $(jq -c .restore "$run_dir/state.json")"
grep -qF "restore done: the dump's snapshot $restore_snapshot, the restore's start $restore_start; database dispatch is 10.0 GiB" "$tmp/out" ||
  fail "restore did not print both times and the size: $(cat "$tmp/out")"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the restore Job was not deleted once: $(cat "$fake/restore-job.log")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF 'restored from a dump, whose snapshot the copy reads' "$tmp/out"; } || fail "copy took --recovery-point after the restore: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restore exited $RC: $(cat "$tmp/out")"
pass "restore on a Cloud SQL instance runs in its pod, in order, the guard on postgres with -restore-create, create database dispatch, the guard on dispatch, loadgen restore and pg_stat_statements, with the login from the run's Secret in the pod's env alone, and records the restore as the pod's does; up --db-empty opens nothing on the instance"
}

part_restore_cloudsql_held() {

local run_dir
restore_cloudsql_setup "$tmp/root-restore-cloudsql-held"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --db-empty
((RC == 0)) || fail "up --db-empty exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
: >"$fake/cloudsql-dispatch-db"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 1)) || fail "restore into an instance that holds dispatch exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'already holds database "dispatch"' "$tmp/out" || fail "the refusal does not name dispatch: $(cat "$tmp/out")"
[ "$(cat "$fake/pod-calls")" = "guard postgres restore-create" ] || fail "the restore's pod went on after its guard refused: $(cat "$fake/pod-calls")"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the refused restore's Job was not deleted"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the refused restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster down --namespace "$ns"
pass "restore refuses a Cloud SQL instance that holds dispatch before any write"
}

part_restore_cloudsql_tenfold() {

local restore_at runner_guard_at
local mix_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf --warmup 45s "${embed_args[@]}")
restore_cloudsql_setup "$tmp/root-restore-cloudsql-tenfold"
export FAKE_FAST_SLEEP='70 30' FAKE_MIGRATE=carries
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA --recovery-point "$copy_recovery" "${mix_args[@]}"
{ ((RC != 0)) && grep -qF -- '--recovery-point is for a source no restore loaded' "$tmp/out"; } ||
  fail "tenfold took --recovery-point beside the dump: $(cat "$tmp/out")"
no_create || fail "tenfold created something before refusing --recovery-point beside the dump"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA "${mix_args[@]}" --github-fake sample --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})" \
  --merge-window-no-record "the test's merge window worker has no record of the day" --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "tenfold --database cloudsql with the dump exited $RC: $(cat "$tmp/out")"
grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" || fail "tenfold's restore did not load the dump: $(cat "$fake/restore-runs" 2>/dev/null)"
restore_at=$(kline 'exec restore-q8x4m -c restore')
runner_guard_at=$(kline "-c runner -- sh -c DSN_DBNAME=")
in_order "restore=$restore_at" "runner-guard=$runner_guard_at"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -private-projects ACME,BETA -out /work/copy -copy-id [^ ]+ -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply on the restored instance is not from the dump's snapshot at the default counts: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
! grep -q -- '-recovery-point' "$fake/runner-starts" || fail "a call on the restored instance carries -recovery-point"
grep -q -- '-warmup 45s ' "$fake/runner-starts" || fail "tenfold --warmup 45s did not reach loadgen run: $(grep -- 'run -source mix' "$fake/runner-starts")"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down"
pass "tenfold --database cloudsql restores the dump in place of --recovery-point, which it refuses beside the dump"
}

prepare_setup() {
  part=prep1 before=$tmp/before-multiply.sql fill=$tmp/fill.sql index=$tmp/before-index.sql mark=$tmp/mark-0a.sql guard=$tmp/guard-g1.sql
  nprofile=$tmp/neighbour-profile.json nschema=$tmp/neighbour-schema.json
  inst=$(scratch_full "$part") m1inst=$(scratch_full "$part-m1")
  printf '{"schema": 1, "groups": [{"name": "broker"}, {"name": "daemons"}]}\n' >"$nprofile"
  printf '{"schema": 1, "databases": [{"name": "broker", "tables": []}]}\n' >"$nschema"
  da=$(delete_after 24)
  printf 'alter table embeddings add column vector_a2 vector(1536);\n' >"$before"
  printf 'call fill_meaning_vectors_to_done();\n' >"$fill"
  printf 'create index concurrently embeddings_a2_idx on embeddings (id);\n' >"$index"
  printf -- '-- the mark: copy_scratch.marker for :copy_instance\n' >"$mark"
  printf -- '-- the guard: the marked copy alone\n' >"$guard"
  prep_core=(--instance-part "$part" --delete-after "$da" --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000
    --flag max_connections=1000 --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --private-projects ACME,BETA --multiple 10
    --before-multiply-sql "$before" --before-multiply-sql "$fill" --before-multiply-sql "$index" "${tool_args[@]}"
    --mark-sql "$mark" --guard-sql "$guard" --neighbour-prefix loadtest_neighbour_)
  prep_base=("${prep_core[@]}" --neighbour-profile "$nprofile" --neighbour-schema "$nschema")
  prep_args=("${prep_base[@]}" --prod-address "$cloudsql_prod_addr" --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --graph-build-timeout 18h)
  export FAKE_FAST_SLEEP='70 30 10' FAKE_COPY_MULTIPLE=12 FAKE_MIGRATE=carries
  scratch_env "$inst"
}

part_prepare_refusals() {

local bad flags i
prepare_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare
for bad in "|--prod-address <ip> is required" "--prod-address $cloudsql_prod_addr --db-host 10.1.1.1|prepare takes no --db-host" \
  "--prod-address $cloudsql_prod_addr --database incluster|prepare takes no --database" \
  "--prod-address $cloudsql_prod_addr --flag shared_buffers=50GB|keeps Cloud SQL's default shared_buffers" \
  "--prod-address $cloudsql_prod_addr --recovery-point $copy_recovery|prepare takes no --recovery-point" \
  "--prod-address $cloudsql_prod_addr --maintenance-work-mem 2GB|prepare takes no --maintenance-work-mem" \
  "--prod-address $cloudsql_prod_addr --instance $inst|prepare takes no --instance" \
  "--prod-address $cloudsql_prod_addr --graph-wait-estimate 2h|prepare takes no --graph-wait-estimate" \
  "--prod-address $cloudsql_prod_addr --graph-wait-measured 45m|prepare takes no --graph-wait-measured" \
  "--prod-address $cloudsql_prod_addr --graph-build-timeout 2x|--graph-build-timeout '2x' is not" \
  "--prod-address $cloudsql_prod_addr --graph-start-bound 2h|prepare takes no --graph-start-bound"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "prepare took '${bad%%|*}': $(cat "$tmp/out")"
done
for flag in --mark-sql --guard-sql --neighbour-prefix; do
  flags=()
  for ((i = 0; i < ${#prep_args[@]}; i++)); do
    if [ "${prep_args[i]}" = "$flag" ]; then i=$((i + 1)); else flags+=("${prep_args[i]}"); fi
  done
  run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qE -- "prepare: $flag [A-Z]+ is required" "$tmp/out"; } || fail "prepare took no $flag: $(cat "$tmp/out")"
done
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_core[@]}" --prod-address "$cloudsql_prod_addr" --neighbour-profile "$nprofile"
{ ((RC != 0)) && grep -qF -- '--neighbour-profile needs --neighbour-schema FILE' "$tmp/out"; } || fail "prepare took --neighbour-profile without --neighbour-schema: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_core[@]}" --prod-address "$cloudsql_prod_addr" --neighbour-schema "$nschema"
{ ((RC != 0)) && grep -qF -- '--neighbour-schema belongs to --neighbour-profile' "$tmp/out"; } || fail "prepare took --neighbour-schema without --neighbour-profile: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_core[@]}" --prod-address "$cloudsql_prod_addr" --neighbour-profile "$nprofile" --neighbour-schema "$tmp/no-schema.json"
{ ((RC != 0)) && grep -qF -- "--neighbour-schema '$tmp/no-schema.json' is not a file" "$tmp/out"; } || fail "prepare took a --neighbour-schema that is no file: $(cat "$tmp/out")"
write_lock lt-20261201t000000-beef "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC != 0)) && grep -qF 'holds the lock of run lt-20261201t000000-beef' "$tmp/out"; } || fail "prepare created an instance while another run held the namespace: $(cat "$tmp/out")"
rm -f -- "$fake/lock.json"
no_create || fail "a refused prepare created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused prepare ran the tool: $(cat "$fake/scratch-sql-calls")"
pass "prepare refuses no --prod-address, each flag it does not take, a malformed --graph-build-timeout, a --flag of a setting Cloud SQL keeps, no --mark-sql, --guard-sql or --neighbour-prefix, --neighbour-profile and --neighbour-schema without each other, a schema that is no file and another run's lock, each before the tool runs or anything is created"
}

part_prepare() {

local verbs clone_at m1_delete_at run_dir m1 m10 steps prep_json settle at i ct
prepare_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare
LOADTEST_JOB_DEADLINE_SECONDS=172800 FAKE_MIGRATE=carries FAKE_SEARCH_BUILD=runs run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare exited $RC: $(cat "$tmp/out")"
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "dispatch-migrate.yaml 4500
migrate-probe.yaml 3600
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 9900" ] ||
  fail "a prepare in a run-job Job did not give its runner, restore and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
verbs=$(scratch_verbs)
[ "$(sed -n 1p <<<"$verbs")" = "create $part $da --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000 --flag max_connections=1000" ] &&
  [[ $(sed -n 2p <<<"$verbs") =~ ^clone\ $inst\ $part-m1\ [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] &&
  [ "$(sed -n '3,$p' <<<"$verbs")" = "delete $m1inst" ] ||
  fail "prepare's tool calls are not the create from PART with its SHAPE flags, the 1x clone PART-m1 of the instance and that clone's delete alone: $verbs"
jq -e --arg h "$scratch_addr" --arg i "$inst" --arg p "$cloudsql_prod_addr" --arg x "$cloudsql_prefix" '.database == "cloudsql"
  and .cloudsql == {host: $h, port: "5432", instance: $i, login_secret: ($i + "-login"), prod_address: $p, instance_prefix: $x}' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the tool's instance, its address and its login Secret: $(jq -c .cloudsql "$run_dir/state.json")"
clone_at=$(awk '$2 == "clone" { print $1; exit }' "$fake/scratch-sql-calls")
ct=$(awk -v m="$(kline '-f /work/mark.sql')" 'NR < m && /-check-target/ { n = NR } END { print n }' "$fake/kubectl.log")
m1_delete_at=$(awk -v i="$m1inst" '$2 == "delete" && $3 == i { print $1; exit }' "$fake/scratch-sql-calls")
in_order "create=$(head -n1 "$fake/scratch-sql-calls" | cut -d' ' -f1)" "up=$(kline 'apply --server-side')" \
  "restore=$(kline 'exec restore-q8x4m -c restore')" "check-target=$ct" "guard-before=$(kline '-f /work/guard.sql')" "mark=$(kline '-f /work/mark.sql')" \
  "guard-after=$(kline '-f /work/guard.sql' last)" "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")" \
  "before-multiply-1=$(kline '/work/before-multiply-1.sql')" "before-multiply-2=$(kline '/work/before-multiply-2.sql')" \
  "before-multiply-3=$(kline '/work/before-multiply-3.sql')" "settings=$(kline 'from pg_settings')" \
  "fill-read=$(kline 'from public.meaning_vectors_fill where singleton')" \
  "fill-nats-off=$(kline 'set env deployment/dispatch-fill DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE-')" \
  "fill-up=$(kline 'scale deployment dispatch-fill --replicas 1')" \
  "fill-done=$(awk -v end="$(kline 'scale deployment dispatch-fill --replicas 0')" 'NR < end && index($0, "select case when done then") { last = NR } END { print last }' "$fake/kubectl.log")" \
  "search-build-read=$(kline 'pg_stat_progress_create_index' last)" "search-build-log=$(kline 'logs deployment/dispatch-fill -c envoy-dispatch' last)" \
  "fill-down=$(kline 'scale deployment dispatch-fill --replicas 0')" "fill-deleted=$(kline 'delete deployment/dispatch-fill')" \
  "drop=$(kline 'drop index public."meaning_vectors_p1_hnsw"')" "clone=$clone_at" \
  "rank-make=$(kline 'copy-rank-make')" "rank-drop=$(kline 'copy-rank-drop')" "multiply=$(kline 'copy-multiply')" \
  "dispatch-up=$(kline 'scale deployment dispatch --replicas 1')" "fills=$(kline 'copy-seed-finish')" "m10=$(kline '-out /work/copy/hnsw-m10.json')" \
  "largest-graph=$(kline 'cat /work/copy/hnsw-m10.json')" "graph-builds=$(kline 'logs dispatch-5d9c -c envoy-dispatch')" \
  "databases=$(kline 'select datname from pg_database order by 1')" "neighbour-seed=$(kline '/work/loadgen neighbour-seed')" \
  "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" "checkpoint=$(kline 'CHECKPOINT')" "frozen-at=$(kline "select to_char(now() at time zone 'UTC'")" \
  "mark-ready=$(kline '/work/loadgen copy -mark-ready ')" "job-files=$(kline 'sh -c cd /work/copy ')" \
  "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
! grep -qi 'maintenance_work_mem' "$fake/kubectl.log" "$fake/pod-calls" || fail "prepare set maintenance_work_mem: $(grep -i maintenance_work_mem "$fake/pod-calls")"
grep -A12 -- '^copy-multiply ' "$fake/runner-starts" | grep -qE -- ' -max-multiple 490( |$)' ||
  fail "the multiply does not take the largest multiple the instance's disk holds as -max-multiple: $(grep -A12 -- '^copy-multiply ' "$fake/runner-starts")"
[ "$(awk -v end="$(kline 'scale deployment dispatch-fill --replicas 0')" 'NR < end && index($0, "select case when done then") { n++ } END { print n }' "$fake/kubectl.log")" = 2 ] ||
  fail "prepare did not read the fill's row before dispatch-fill and again until it was done: $(grep meaning_vectors_fill "$fake/pod-calls")"
in_order "multiply=$(kline '# copy-multiply')" \
  "fill-read=$(kline "select case when done then 'done'" last)" "dispatch-up=$(kline 'scale deployment dispatch --replicas 1')"
[ "$(grep -c '^psql dispatch select (select count(\*) from pg_locks ' "$fake/pod-calls")" = 5 ] &&
  [ "$(grep -c -- ' logs deployment/dispatch-fill -c envoy-dispatch$' "$fake/kubectl.log")" = 5 ] ||
  fail "prepare did not read the search index build on dispatch and then dispatch-fill's log each poll until the log's end line, through a build the database held before the log named it and the gap between two builds that the log alone held: $(grep -c 'pg_stat_progress_create_index' "$fake/pod-calls") database reads, $(grep -c 'logs deployment/dispatch-fill' "$fake/kubectl.log") log reads"
in_order "clone=$clone_at" "m1-guard=$(kline "DSN_INSTANCE=$m1inst")" \
  "m1-nats-off=$(kline 'set env deployment/dispatch-m1 DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE-')" \
  "m1-up=$(kline 'scale deployment dispatch-m1 --replicas 1')" "m1-seed-finish=$(kline '-only meaning_vectors')" \
  "m1-down=$(kline 'scale deployment dispatch-m1 --replicas 0')" "m1-deleted=$(kline 'delete deployment/dispatch-m1')" \
  "m1=$(kline '-out /work/copy/hnsw-m1.json')" "m1-delete=$m1_delete_at" "m10=$(kline '-out /work/copy/hnsw-m10.json')"
in_order "m1=$(kline '-out /work/copy/hnsw-m1.json')" "copy-last-step=$(kline 'copy-rank-copy')" "m1-delete=$m1_delete_at"
# shellcheck disable=SC2016
grep -qF '/work/loadgen seed-finish -pg-file "$f" -only meaning_vectors -image-migrated -timeout 18h' "$fake/runner-starts" &&
  grep -A1 -- '^prepare-m1-seed-finish ' "$fake/runner-starts" | grep -qxF 'DSN_HOST=10.9.8.11' ||
  fail "the 1x clone's graph build is not loadgen seed-finish -only meaning_vectors -timeout --graph-build-timeout on the clone's address: $(grep -A3 -- '-seed-finish ' "$fake/runner-starts")"
# shellcheck disable=SC2016
grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts" | grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -image-migrated -timeout 18h( sh)?$' ||
  fail "the copy's seed-finish does not take --graph-build-timeout as its -timeout: $(grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts")"
grep -qF "DSN_HOST=10.9.8.11" "$fake/guard-runs" && grep -qF "DSN_INSTANCE=$m1inst" "$fake/guard-runs" ||
  fail "no target guard ran on the 1x clone before its server: $(cat "$fake/guard-runs")"
grep -qx '  name: dispatch-fill' "$fake/applied.yaml" && grep -qx '  name: dispatch-m1' "$fake/applied.yaml" &&
  grep -qF "name: $m1inst-login" "$fake/applied.yaml" && grep -qF '10.9.8.11' "$fake/applied.yaml" ||
  fail "dispatch-fill and dispatch-m1 were not applied, dispatch-m1 on the clone's address and login Secret: $(grep -n 'name: dispatch-\|10.9.8' "$fake/applied.yaml")"
m1=$(awk '/^sh -c # hnsw-count$/ { n++ } n == 1' "$fake/hnsw-runs")
m10=$(awk '/^sh -c # hnsw-count$/ { n++ } n == 2' "$fake/hnsw-runs")
# shellcheck disable=SC2016
{ [[ $m1 == *DSN_DBNAME=dispatch$'\n'DSN_HOST=10.9.8.11$'\n'DSN_INSTANCE=$m1inst$'\n'* && $m1 == *'/work/loadgen hnsw-count -pg-file "$f" -multiple 1 -out /work/copy/hnsw-m1.json'* ]] &&
  [[ $m10 == *DSN_DBNAME=dispatch$'\n'* && $m10 != *DSN_HOST=* && $m10 == *'/work/loadgen hnsw-count -pg-file "$f" -multiple 12 -out /work/copy/hnsw-m10.json -compare /work/copy/hnsw-m1.json'* ]]; } ||
  fail "the counts are not at multiple 1 on the clone and at copy.json's multiple with -compare on the instance: $(cat "$fake/hnsw-runs")"
grep -qxF 'psql dispatch drop index public."meaning_vectors_p0_hnsw"' "$fake/pod-calls" && grep -qxF 'psql dispatch drop index public."meaning_vectors_p1_hnsw"' "$fake/pod-calls" &&
  grep -qxF 'psql dispatch drop index public."meaning_vectors_p1_issue_hnsw"' "$fake/pod-calls" && grep -qxF 'psql dispatch drop index public."catalog_document_graph"' "$fake/pod-calls" ||
  fail "prepare did not drop each meaning graph on dispatch: $(cat "$fake/pod-calls")"
[ "$(grep -c 'VACUUM (FREEZE, ANALYZE)\|CHECKPOINT' "$fake/pod-calls")" = 2 ] && grep -q '^psql dispatch VACUUM (FREEZE, ANALYZE)$' "$fake/pod-calls" ||
  fail "prepare did not freeze and checkpoint database dispatch once each: $(cat "$fake/pod-calls")"
pq_options=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  # shellcheck disable=SC2034 # pq reads them
  DSN_HOST=h DSN_PORT=1 DSN_USER=u DSN_PASSWORD=p DSN_SSLMODE=disable
  # shellcheck disable=SC2317 # pq calls it
  psql() { printf '%s' "${PGOPTIONS:-}"; }
  eval "$RESTORE_PSQL"
  pq
)
[[ $pq_options == *statement_timeout=0* ]] ||
  fail "the SQL pod's psql leaves the server's role its 30 s statement_timeout, which ends the freeze: PGOPTIONS '$pq_options'"
! grep -q 'login=none' "$fake/psql-runs" || fail "a psql of prepare had its login from somewhere other than its environment"
grep -qE "^$(basename "$run_dir") instance.json copy.json hnsw-m1.json hnsw-m10.json prepare.json copy-fills.json neighbour-seed.json$" "$fake/job-files-runs" ||
  fail "prepare's job-files does not ship the instance, the copy, the two counts, prepare.json and neighbour-seed.json: $(cat "$fake/job-files-runs")"
# shellcheck disable=SC2016
grep -qxF 'DSN_DBNAME=dispatch' "$fake/neighbour-runs" &&
  grep -qF "/work/loadgen neighbour-seed -dsn-file \"\$f\" -profile /work/copy/neighbour-profile.json -schema /work/copy/neighbour-schema.json -instance $inst -prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix -out /work/copy/neighbour-seed.json" "$fake/neighbour-runs" ||
  fail "loadgen neighbour-seed did not run on the instance's DSN with the profile, the schemas, the instance, production's address and the prefix: $(cat "$fake/neighbour-runs" 2>/dev/null)"
cmp -s "$nprofile" "$fake/runner/work/copy/neighbour-profile.json" && cmp -s "$nschema" "$fake/runner/work/copy/neighbour-schema.json" ||
  fail "the neighbour profile and schemas were not staged in the runner"
cmp -s "$fake/runner/work/copy/instance.json" "$LOADTEST_CLUSTER_ROOT/instances/instance-$inst.json" ||
  fail "the runner's instance.json is not the tool's instance line: $(cat "$fake/runner/work/copy/instance.json" 2>/dev/null)"
prep_json=$fake/runner/work/copy/prepare.json
steps=$(jq -r '[.steps[].step] | join(" ")' "$prep_json" 2>/dev/null)
[ "$steps" = "create up restore mark migrate before-multiply-1 before-multiply-2 before-multiply-3 settings fill drop-meaning-graphs clone-m1 copy ranking multiply search-items-rebuild probe fills-after-multiply graph-build-sized word-counts graph-build-1x hnsw-m1 delete-m1 hnsw-m10 databases neighbour-seed vacuum checkpoint" ] ||
  fail "prepare.json's steps are not each step in order: '$steps'"
grep -q "^psql dispatch .*/work/before-multiply-1.sql$" "$fake/pod-calls" && grep -q "^psql dispatch .*/work/before-multiply-2.sql$" "$fake/pod-calls" ||
  fail "each SQL before the multiply did not run on dispatch: $(cat "$fake/pod-calls")"
{ cmp -s "$before" "$fake/restore/work/before-multiply-1.sql" && cmp -s "$fill" "$fake/restore/work/before-multiply-2.sql" && cmp -s "$index" "$fake/restore/work/before-multiply-3.sql"; } ||
  fail "the files before the multiply did not reach the SQL pod in the order given: $(head -n1 "$fake/restore/work/before-multiply-"*.sql 2>/dev/null)"
jq -e --arg i "$inst" --arg s "$restore_snapshot" '.instance.name == $i and .snapshot == $s and .database_size_bytes == 10737418240
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and ([.steps[] | {(.step): .}] | add) as $t | $t["fills-after-multiply"].started_at >= $t.copy.started_at and $t["fills-after-multiply"].ended_at <= $t.copy.ended_at
  and $t.ranking.started_at >= $t.copy.started_at and $t.ranking.ended_at <= $t.multiply.started_at and $t.multiply.ended_at <= $t.probe.started_at
  and $t.probe.ended_at <= $t["fills-after-multiply"].started_at
  and .meaning_graphs_dropped.indexes == ["meaning_vectors_p0_hnsw", "meaning_vectors_p1_hnsw", "meaning_vectors_p1_issue_hnsw", "catalog_document_graph"]
  and .meaning_graphs_dropped.sql == ["drop index public.\"meaning_vectors_p0_hnsw\"", "drop index public.\"meaning_vectors_p1_hnsw\"", "drop index public.\"meaning_vectors_p1_issue_hnsw\"", "drop index public.\"catalog_document_graph\""]
  and (.meaning_graphs_dropped.listed_by | test("pg_inherits") and test("meaning_vectors") and test("pg_am") and test("hnsw"))
  and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}
  and .build_started_at == "2026-12-19T10:00:00Z" and ((has("graph_wait_estimate") or has("graph_wait_measured") or has("first_wave_replay_start")) | not)
  and .frozen_at >= ([.steps[] | select(.step == "checkpoint")][0].ended_at) and (.frozen_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\\.[0-9]{3}Z$"))
  and .graph_build_timeout == "18h"' \
  "$prep_json" >/dev/null ||
  fail "prepare.json lacks the instance, the dump's snapshot, the size, a step's times, the fills and the copy's steps inside the copy, the dropped graphs, the --dispatch-env, the restore's start or frozen_at, or records a graph wait: $(cat "$prep_json")"
jq -e --slurpfile p "$prep_json" '.ready_at == $p[0].frozen_at' "$fake/runner/work/copy/copy.json" >/dev/null &&
  [ "$(grep -c -- '-mark-ready ' "$fake/mark-ready-runs")" = 1 ] ||
  fail "copy.json's ready_at is not prepare.json's frozen_at, written once: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null) frozen_at $(jq -r .frozen_at "$prep_json") $(cat "$fake/mark-ready-runs" 2>/dev/null)"
jq -e '.disk == {restored_bytes: 10737418240, data_disk_size_gb: 7000, holds_multiple: 490}
  and .before_multiply == [
    {step: "before-multiply-1", file: "before-multiply.sql", table: "embeddings", blocks_writes: true, lock_error: null},
    {step: "before-multiply-2", file: "fill.sql", table: null, blocks_writes: false, lock_error: null},
    {step: "before-multiply-3", file: "before-index.sql", table: "embeddings", blocks_writes: false, lock_error: null}]
  and .largest_graph == {index: "meaning_vectors_p1_hnsw", bytes: 144000000, build_took_s: 3723.5} and .largest_graph_note == null
  and .databases_before_neighbours == ["cloudsqladmin", "dispatch", "postgres", "template0", "template1"]
  and .settings == {show_all_sha256: "'"$(printf '%s\n' effective_cache_size=45GB max_connections=1000 shared_buffers=20480MB track_io_timing=on work_mem=4MB | sha256sum | cut -d' ' -f1)"'",
    show_all_settings: 5, track_io_timing: "on", flags: [{name: "track_io_timing", flag: "on", setting: "on"}], extensions: [{name: "pg_stat_statements", version: "1.11"}, {name: "vector", version: "0.8.1"}]}' "$prep_json" >/dev/null ||
  fail "prepare.json does not record the disk, whether each file before the multiply blocks writes, the largest meaning graph's build, the databases or the settings: $(jq -c '{disk, before_multiply, largest_graph, largest_graph_note, databases_before_neighbours, settings}' "$prep_json")"
in_order "databases=$(kline 'select datname from pg_database order by 1')" "search-index=$(kline "pg_get_indexdef(to_regclass('public.search_items_search'))")" \
  "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')"
jq -e '.search_items_search == "CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)"' "$prep_json" >/dev/null &&
  grep -qF "prepare: database dispatch's search_items_search before the freeze: CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)" "$tmp/out" ||
  fail "prepare.json and prepare's output do not give dispatch's search_items_search as pg_get_indexdef writes it before the freeze: $(jq -c .search_items_search "$prep_json")"
in_order "search-index=$(kline "pg_get_indexdef(to_regclass('public.search_items_search'))")" "search-left=$(kline "to_regclass('public.search_items_search_next') is not null")" \
  "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')"
local lock_timeout='error="build the search index search_items_project_kind_author: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)"'
jq -e --arg f1 "time=2026-12-22T09:01:41Z level=ERROR msg=\"dispatch: the background build of the search indexes failed; trying again later\" $lock_timeout built=\"[{search_items_search built}]\" retry=1m0s" \
  --arg f2 "time=2026-12-22T09:02:42Z level=ERROR msg=\"dispatch: the background build of the search indexes failed; trying again later\" $lock_timeout built=[] retry=1m0s" \
  '.search_items_search_next == false and .search_items_search_old == false
  and .search_index_build == {outcome: "built", line: "time=2026-12-22T09:03:48Z level=INFO msg=\"dispatch: built the search indexes in the background; a search of the present now reads them\" built=1 took=3m47s", failures: [$f1, $f2]}' "$prep_json" >/dev/null &&
  grep -qF "prepare: database dispatch before the freeze: search_items_search_next none, search_items_search_old none" "$tmp/out" &&
  grep -qF "prepare: dispatch-fill's search index build failed, failure 1 of 3 (line 5 of " "$tmp/out" && grep -qF "prepare: dispatch-fill's search index build failed, failure 2 of 3 (line 6 of " "$tmp/out" ||
  fail "prepare.json and prepare's output do not give, before the freeze, whether search_items_search_next and search_items_search_old are left, and the background build as ended by its end line after two failures, each failure posted: $(jq -c '{search_items_search_next, search_items_search_old, search_index_build}' "$prep_json") $(grep -F 'search index build failed' "$tmp/out")"
for settle in "graph-build-sized|waiting for Dispatch's meaning_vectors:" \
  "word-counts|waiting for Dispatch's term statistics refresh"; do
  at=$(awk -v l="${settle#*|}" 'found { print $1 " " $2; exit } index($0, l) { found = 1 }' "$run_dir/logs/copy-seed-finish.log" | sed -E 's#^([0-9]{4})/([0-9]{2})/([0-9]{2}) ([0-9:]{8}\.[0-9]{3}).*#\1-\2-\3T\4Z#')
  jq -e --arg s "${settle%%|*}" --arg at "$at" '([.steps[] | {(.step): .}] | add) as $t | $t[$s].ended_at == $at and $t[$s].started_at >= $t.multiply.ended_at
    and $t[$s].started_at <= $t.probe.started_at' "$prep_json" >/dev/null ||
    fail "prepare.json's step ${settle%%|*} does not run from the copy's Dispatch's start to seed-finish's settled read at $at: $(jq -c --arg s "${settle%%|*}" '.steps[] | select(.step == $s)' "$prep_json")"
done
jq -e '([.steps[] | {(.step): .}] | add) as $t
  | $t["search-items-rebuild"].started_at >= $t.multiply.ended_at
    and $t["search-items-rebuild"].ended_at <= $t.probe.started_at' "$prep_json" >/dev/null ||
  fail "prepare does not record the explicit search-items rebuild between multiply and probe"
grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" ||
  fail "prepare's restore did not load the dump: $(cat "$fake/restore-runs" 2>/dev/null)"
[ "$(jq -r '"\(.restore.build_started_at) \(.copy.build_start)"' "$run_dir/state.json")" = "2026-12-19T10:00:00Z null" ] &&
  ! grep -qF -- '-run-start' "$fake/kubectl.log" ||
  fail "the copy's build start is not the restore's own: $(jq -c '[.restore.build_started_at, .copy.build_start]' "$run_dir/state.json")"
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on')" "dispatch-serves=$(kline 'scale deployment dispatch --replicas 1')"
in_order "rank-env=$(kline 'set env deployment/dispatch-rank DISPATCH_MEANING_VECTOR_ARMS=on')" "rank-serves=$(kline 'scale deployment dispatch-rank --replicas 1')"
in_order "fill-env=$(kline 'set env deployment/dispatch-fill DISPATCH_MEANING_VECTOR_ARMS=on')" "fill-serves=$(kline 'scale deployment dispatch-fill --replicas 1')"
in_order "m1-env=$(kline 'set env deployment/dispatch-m1 DISPATCH_MEANING_VECTOR_ARMS=on')" "m1-serves=$(kline 'scale deployment dispatch-m1 --replicas 1')"
[ ! -f "$fake/lock.json" ] || fail "prepare did not run down"
grep -qF "prepare: the instance $inst holds the prepared copy" "$tmp/out" || fail "prepare did not name the instance it keeps: $(cat "$tmp/out")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/loadgen.log" "$fake/psql-runs" "$fake/hnsw-runs" "$fake/neighbour-runs" "$run_dir" ||
  fail "the instance's password is on a command line or in a recorded file"

cmp -s "$mark" "$fake/restore/work/mark.sql" && cmp -s "$guard" "$fake/restore/work/guard.sql" || fail "the mark's and the guard's files did not reach the SQL pod"
grep -F -- "-v copy_host=$scratch_addr -v prod_address=$cloudsql_prod_addr -v copy_instance=$inst -f $fake/restore/work/mark.sql login=env" "$fake/psql-runs" | grep -q -- '-X ' ||
  fail "the mark did not run with psql -X on the instance's address, production's and the instance's name as the restoring login: $(grep mark.sql "$fake/psql-runs")"
[ "$(grep -cF -- "-v copy_host=$scratch_addr -v prod_address=$cloudsql_prod_addr -v neighbour_prefix=loadtest_neighbour_ -v instance_prefix=$cloudsql_prefix -f $fake/restore/work/guard.sql login=env" "$fake/psql-runs")" = 2 ] ||
  fail "the guard did not run twice with both prefixes as the restoring login: $(grep guard.sql "$fake/psql-runs")"
jq -e --arg i "$inst" --arg ms "$(sha256sum <"$mark" | cut -d' ' -f1)" --arg gs "$(sha256sum <"$guard" | cut -d' ' -f1)" '([.steps[] | {(.step): .}] | add) as $t
  | .mark == {sha256: $ms, at: .mark.at, instance: $i} and .mark.at >= $t.mark.started_at and .mark.at <= $t.mark.ended_at
  and .guard_sha256 == $gs and .guard_before == "refused" and .guard_after == "passed"' "$prep_json" >/dev/null ||
  fail "prepare.json does not record the mark's sha256, time and instance, the guard's sha256, and the guard refused before the mark and passed after it: $(jq -c '{mark, guard_sha256, guard_before, guard_after}' "$prep_json")"
pass "prepare runs the tool's create from PART, up on the name and login Secret of its instance line (opening nothing there) with --dispatch-env set on every Dispatch it starts before it serves, the restore's guarded steps, the restored size held to the instance's disk (the largest multiple it holds the multiply's -max-multiple), the mark after the target guard and before anything else connects (the guard, given both prefixes, refused before it and passed after it; prepare.json's mark, guard_sha256, guard_before and guard_after), the head's migrate Job on dispatch, each --before-multiply-sql in the order given with whether it blocks writes, the database's settings and extensions, the meaning_vectors fill by dispatch-fill (a Dispatch with no NATS) until its row reads done and then until no search index build runs on dispatch (none in the database and the background build's end line in dispatch-fill's log after its start, through a gap between two builds and two failures, each posted; prepare.json's search_index_build built, with that line and the two failures), the drop of each meaning graph (in prepare.json), the 1x clone; then, at once, on the clone its guard, dispatch-m1 with no NATS and seed-finish -only meaning_vectors, the 1x HNSW count and the clone's delete, and on the instance copy with its ranking, multiply and probe and its seed-finish timed as fills-after-multiply and by its parts, joined before the 10x count with -compare; the largest meaning graph's build time from the pods' log, the instance's databases, dispatch's search_items_search and whether search_items_search_next and search_items_search_old are left (prepare.json's and the output's), loadgen neighbour-seed with the profile and the schemas, VACUUM (FREEZE, ANALYZE) and CHECKPOINT, then the copy server's now() as frozen_at, which copy.json's ready_at takes once (its ranking leaving it unwritten), job-files of instance.json, copy.json, the counts, prepare.json and neighbour-seed.json, then down, keeping the instance; the restore and copy take --run-start as their run start, and prepare refuses --maintenance-work-mem, --graph-wait-estimate, --graph-wait-measured, --graph-start-bound, either neighbour file without the other and a missing --mark-sql, --guard-sql or --neighbour-prefix"
}

prepare_stop_setup() {
  prepare_setup
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
}

part_prepare_graph_stops() {

prepare_stop_setup "$tmp/root-prepare-refused"
FAKE_HNSW=refuse run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_base[@]}" --prod-address "$cloudsql_prod_addr"
# shellcheck disable=SC2016
grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts" | grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -image-migrated -timeout 20h( sh)?$' &&
  grep -qF -- '-only meaning_vectors -image-migrated -timeout 20h' "$fake/runner-starts" ||
  fail "prepare's seed-finishes do not take --graph-build-timeout's default, 20h: $(grep -A8 -- '-seed-finish ' "$fake/runner-starts")"
((RC == 1)) || fail "prepare whose 10x count was refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'index meaning_vectors_p0_hnsw holds 81234567 bytes' "$tmp/out" || fail "prepare's stop does not name the refused index and its basis: $(cat "$tmp/out")"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" || fail "prepare froze a copy the count refused: $(cat "$fake/pod-calls")"
[ ! -f "$fake/lock.json" ] || fail "the refused prepare did not run down"
grep -qF -- "instance --namespace $ns --instance-prefix $cloudsql_prefix --tool-configmap $tool_configmap --tool-key $tool_key delete $inst" "$tmp/out" ||
  fail "the refused prepare does not name the instance's delete command: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create clone delete" ] && grep -qx "delete $m1inst" <(scratch_verbs) ||
  fail "the refused prepare deleted the instance a person reads, or not its 1x clone: $(scratch_verbs)"
pass "prepare's seed-finishes take --graph-build-timeout's default, 20h; a refused compare stops prepare before the freeze naming the index, and leaves the instance with its delete command"
}

part_prepare_fill_paused() {

prepare_stop_setup "$tmp/root-prepare-paused"
FAKE_FILL_STATE=paused FAKE_MIGRATE=carries run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare did not resume the migrated copy's paused fill: $(cat "$tmp/out")"
in_order "migrate=$(job_event poll migrate-dispatch 0 Complete)" \
  "resume=$(kline 'update public.meaning_vectors_fill set backup_ref = ')" \
  "fill=$(kline 'scale deployment dispatch-fill --replicas 1')"
grep -qF "paused = false" "$fake/pod-calls" || fail "prepare left the fill paused"

prepare_stop_setup "$tmp/root-prepare-resume-failed"
FAKE_FILL_STATE=paused FAKE_FILL_RESUME_FAIL=1 FAKE_MIGRATE=carries run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) && grep -qF "resuming public.meaning_vectors_fill" "$tmp/out" ||
  fail "prepare did not refuse a failed fill resume: $(cat "$tmp/out")"
! grep -qF 'scale deployment dispatch-fill --replicas 1' "$fake/kubectl.log" ||
  fail "prepare started the fill server after its resume failed"


pass "prepare resumes a migrated dump's paused fill and refuses a failed resume before any server"
}

part_prepare_search_build_timeout() {
prepare_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-search-build-never
printf '%s\n' "$EPOCHSECONDS" >"$fake/clock"
set +e
FAKE_SEARCH_BUILD=never bash "$tmp/cluster-fake-clock.sh" prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_base[@]}" --prod-address "$cloudsql_prod_addr" \
  --graph-build-timeout 2m >"$tmp/out" 2>&1
RC=$?
set -e
((RC == 1)) || fail "prepare whose search index build never ends exited $RC, not 1: $(cat "$tmp/out")"
grep -qF "prepare: dispatch-fill's search index build was not done within 120 s (--graph-build-timeout) of the fill's end" "$tmp/out" ||
  fail "prepare's stop does not name the search index build and its bound: $(cat "$tmp/out")"
[ "$(grep -c '^psql dispatch select (select count(\*) from pg_locks ' "$fake/pod-calls")" = 5 ] &&
  [ "$(grep -c -- ' logs deployment/dispatch-fill -c envoy-dispatch$' "$fake/kubectl.log")" = 5 ] ||
  fail "prepare did not read the search index build every 30 s from the fill's end to its bound, 120 s on: $(grep -c 'pg_stat_progress_create_index' "$fake/pod-calls") database reads, $(grep -c 'logs deployment/dispatch-fill' "$fake/kubectl.log") log reads"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = create ] && ! grep -qF 'drop index public."meaning_vectors_' "$fake/pod-calls" &&
  ! grep -qF 'copy-rank-make' "$fake/kubectl.log" && ! grep -qF 'scale deployment dispatch-fill --replicas 0' "$fake/kubectl.log" ||
  fail "prepare made something past the search index build's bound, or stopped dispatch-fill itself: $(scratch_verbs) $(grep -E 'scale deployment dispatch-fill|drop index|copy-rank-make' "$fake/kubectl.log")"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare whose search index build never ends does not name the instance's delete command: $(cat "$tmp/out")"
pass "prepare refuses a search index build at --graph-build-timeout from the fill's end"
}

part_prepare_multiplied_paused() {
prepare_stop_setup "$tmp/root-prepare-multiplied-paused"
FAKE_FILL_PAUSED_AFTER_MULTIPLY=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare did not resume the multiplied copy's paused fill: $(cat "$tmp/out")"
[ "$(grep -c '^psql dispatch update public.meaning_vectors_fill set backup_ref = ' "$fake/pod-calls")" = 1 ] ||
  fail "the multiplied copy's fill was not resumed exactly once: $(cat "$fake/pod-calls")"
in_order "multiply=$(kline '# copy-multiply')" "resume=$(kline 'update public.meaning_vectors_fill set backup_ref = ')" \
  "serves=$(kline 'scale deployment dispatch --replicas 1')"
jq -e --arg ref "gs://$restore_bucket/$restore_prefix" '.fill_resumes.multiplied.backup_ref == $ref' \
  "$fake/runner/work/copy/prepare.json" >/dev/null ||
  fail "prepare did not record the multiplied fill's backup reference"

prepare_stop_setup "$tmp/root-prepare-multiplied-resume-failed"
FAKE_FILL_PAUSED_AFTER_MULTIPLY=1 FAKE_FILL_RESUME_FAIL_AFTER_MULTIPLY=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) && grep -qF 'resuming public.meaning_vectors_fill' "$tmp/out" ||
  fail "prepare accepted a failed multiplied fill resume: $(cat "$tmp/out")"
! grep -qF 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" ||
  fail "prepare started the multiplied server after its fill resume failed"
}

part_prepare_m1_failed() {

prepare_stop_setup "$tmp/root-prepare-m1-failed"
FAKE_HNSW=fail-m1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose 1x reading failed exited $RC, not 1: $(cat "$tmp/out")"
grep -qF "the 1x reading on the clone $m1inst failed" "$tmp/out" && grep -qF 'canceling statement due to statement timeout' "$tmp/out" ||
  fail "prepare's stop does not name the failed 1x reading and its error: $(cat "$tmp/out")"
[ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] && ! grep -qx "delete $inst" <(scratch_verbs) ||
  fail "the failed 1x reading did not delete its clone once, alone: $(scratch_verbs)"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" && ! grep -qF -- '-out /work/copy/hnsw-m10.json' "$fake/kubectl.log" ||
  fail "prepare went on to the 10x count or the freeze after a failed 1x reading"
[ ! -f "$fake/lock.json" ] || fail "prepare whose 1x reading failed did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare whose 1x reading failed does not name the instance's delete command: $(cat "$tmp/out")"
pass "a failed 1x reading deletes the clone once, stops prepare before the 10x count and the freeze, and leaves the instance with its delete command"
}

part_prepare_copy_stops() {

prepare_stop_setup "$tmp/root-prepare-copy-failed"
FAKE_COPY_FULL_FAIL_ONCE=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose multiply failed exited $RC, not 1: $(cat "$tmp/out")"
[ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] || fail "the failed multiply did not delete the 1x clone once: $(scratch_verbs)"
! grep -qF -- '-out /work/copy/hnsw-m10.json' "$fake/kubectl.log" || fail "prepare counted at ten times after a failed multiply"
[ ! -f "$fake/lock.json" ] || fail "prepare whose multiply failed did not run down"
pass "a failed multiply deletes the 1x clone once, counts nothing at ten times and runs down"
}

part_prepare_visibility_stops() {

prepare_stop_setup "$tmp/root-prepare-private"
FAKE_PRIVATE_PROJECT=THIRD run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF '(private projects: THIRD)' "$tmp/out" && grep -qF 'prepare: loadgen copy -check-visibility public refused the copy' "$tmp/out" &&
  grep -qF "nothing was frozen. cluster.sh probe-visibility --namespace $ns public" "$tmp/out"; } ||
  fail "prepare of a copy that holds a private project exited $RC, not 1, or did not name it: $(cat "$tmp/out")"
[ -n "$(kline '-out /work/copy/hnsw-m10.json')" ] && ! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" && [ ! -s "$fake/mark-ready-runs" ] ||
  fail "prepare froze a copy that holds a private project, or marked it ready: $(cat "$fake/pod-calls" "$fake/mark-ready-runs" 2>/dev/null)"
[ ! -f "$fake/lock.json" ] && grep -qF -- "delete $inst" "$tmp/out" || fail "the refused prepare did not run down, or does not name the instance's delete command: $(cat "$tmp/out")"
pass "prepare freezes no copy that holds a private project: it names the project, writes no ready time, runs down and leaves the instance with its delete command"
}

part_prepare_mark_stops() {

prepare_stop_setup "$tmp/root-prepare-mark-refused"
FAKE_MARK_OTHER_DB=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'psql -f --mark-sql on database dispatch ended with 3, so the copy is not marked' "$tmp/out" && grep -qF 'refusing to mark' "$tmp/out"; } ||
  fail "prepare whose mark was refused exited $RC or does not name psql's error: $(cat "$tmp/out")"
! grep -q 'migrate-dispatch\|dispatch-fill\|before-multiply-1' "$fake/kubectl.log" || fail "prepare went on after its mark was refused"
grep -qF -- "delete $inst" "$tmp/out" || fail "the prepare whose mark was refused does not name the instance's delete command: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-guard-refused
FAKE_GUARD_REFUSE_MARKED=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'the guard (--guard-sql) ended with 3 on the marked copy' "$tmp/out"; } ||
  fail "prepare whose guard refused the marked copy exited $RC or does not say so: $(cat "$tmp/out")"
! grep -q 'migrate-dispatch\|dispatch-fill\|before-multiply-1' "$fake/kubectl.log" || fail "prepare went on after its guard refused the marked copy"
pass "a refused mark stops prepare naming psql's error and a guard that refuses the marked copy stops it, each before the migrate step; the refused mark leaves the instance with its delete command"
}

part_prepare_sql_stops() {

prepare_stop_setup "$tmp/root-prepare-sql-failed"
FAKE_SQL_FILE_FAIL=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose SQL before the multiply failed exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'embeddings_missing' "$tmp/out" || fail "prepare's stop does not say why the SQL failed: $(cat "$tmp/out")"
! grep -q 'copy-rank-make\|copy-multiply' "$fake/kubectl.log" || fail "prepare went on to copy after a failed SQL"
[ ! -f "$fake/lock.json" ] || fail "the failed prepare did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "the failed prepare does not name the instance's delete command: $(cat "$tmp/out")"
pass "a failed SQL before the multiply stops prepare before the copy, and leaves the instance with its delete command"
}

part_prepare_instance_checks() {

prepare_stop_setup "$tmp/root-prepare-disk"
FAKE_SCRATCH_DISK_GB=100 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare on a disk too small exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'needs 142.9 GiB, above the instance'"'"'s disk of 100 GiB (dataDiskSizeGb), which holds at most multiple 7' "$tmp/out" ||
  fail "prepare's stop on a disk too small does not name the size it needs and the disk's: $(cat "$tmp/out")"
! grep -qF 'before-multiply-1.sql' "$fake/kubectl.log" && ! grep -q ' migrate-dispatch ' "$fake/job-events.log" || fail "prepare wrote on an instance whose disk is too small"
grep -qF -- "delete $inst" "$tmp/out" && [ ! -f "$fake/lock.json" ] || fail "prepare on a disk too small did not run down and name the instance's delete command: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-flag-stuck
FAKE_SCRATCH_TRACK_IO=stuck run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) && grep -qF "the tool answers $inst's track_io_timing flag off after its set of --flag track_io_timing=on, not on" "$tmp/out" ||
  fail "prepare went on with a track_io_timing flag the tool's set left off: exit $RC: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create set" ] && [ ! -f "$fake/lock.json" ] ||
  fail "prepare with the flag left off did not stop after the set, before up: $(scratch_verbs)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-flag-apart
FAKE_MAX_WAL_SIZE=1504 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --flag max_wal_size=16384
((RC == 1)) && grep -qF "the database of $inst does not run with the flags that the tool answers for it: max_wal_size (the flag 16384, the database 1504)" "$tmp/out" ||
  fail "prepare went on with a database that does not run with the instance's flag: exit $RC: $(cat "$tmp/out")"
pass "a disk too small stops prepare naming it, leaving the instance with its delete command; a track_io_timing flag the tool's set leaves off stops it after the set, before up; a flag that the database does not run with stops it before the fill"
}

part_prepare_track_stops() {

prepare_stop_setup "$tmp/root-prepare-track"
FAKE_TRACK_IO_TIMING=off run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare on track_io_timing off exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'database dispatch runs with track_io_timing off, not on' "$tmp/out" || fail "prepare's stop does not name track_io_timing off: $(cat "$tmp/out")"
! grep -qF 'meaning_vectors_fill' "$fake/kubectl.log" || fail "prepare went on to the fill with track_io_timing off"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare on track_io_timing off does not name the instance's delete command: $(cat "$tmp/out")"
pass "track_io_timing off stops prepare naming it before the fill, and leaves the instance with its delete command"
}

part_prepare_no_build() {

prepare_setup
prepare_seed_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-no-build
seed_args+=(--before-multiply-sql "$before" --before-multiply-sql "$fill" --before-multiply-sql "$index"
  --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --graph-build-timeout 2m)
seed_prepare "$parts" FAKE_SCRATCH_TRACK_IO=off FAKE_GRAPH_BUILT_NONE=1 FAKE_BEFORE_LOCK_ERROR=1 FAKE_SEARCH_INDEX=none FAKE_SEARCH_LEFT=old FAKE_SEARCH_BUILD=fails
((RC == 0)) || fail "prepare whose pods logged no graph build and whose search index build failed exited $RC: $(tail -n 5 "$tmp/out")"
jq -e '.largest_graph == null and (.largest_graph_note | test("names index=meaning_vectors_p1_hnsw, the largest meaning graph at the multiple"))
  and [.before_multiply[] | [.blocks_writes, .lock_error]] == [[null, "ERROR:  permission denied for table embeddings"], [false, null], [null, "ERROR:  permission denied for table embeddings"]]
  and .track_io_flag == {read: "off", set: true, after: "on"} and .instance.databaseFlags.track_io_timing == "on"' \
  "$fake/runner/work/copy/prepare.json" >/dev/null ||
  fail "prepare.json does not record a null largest graph with its note, a failed lock as not known, or the track_io_timing flag read off and set on: $(jq -c '{largest_graph, largest_graph_note, before_multiply, track_io_flag}' "$fake/runner/work/copy/prepare.json" 2>/dev/null)"
[ "$(scratch_verbs | sed -n 2p)" = "set $inst --flag track_io_timing=on" ] && [ "$(scratch_verbs | cut -d' ' -f1 | sed -n 3p)" = clone ] ||
  fail "prepare did not set the instance's track_io_timing flag on through the tool after its create and before up: $(scratch_verbs)"
[ "$(grep -c '^psql dispatch select (select count(\*) from pg_locks ' "$fake/pod-calls")" = 1 ] &&
  [ "$(grep -c -- ' logs deployment/dispatch-fill -c envoy-dispatch$' "$fake/kubectl.log")" = 1 ] ||
  fail "prepare whose dispatch-fill logs its search index build's failure with no build on dispatch did not stop dispatch-fill at that reading, its first: $(grep -c 'pg_stat_progress_create_index' "$fake/pod-calls") database reads, $(grep -c 'logs deployment/dispatch-fill' "$fake/kubectl.log") log reads"
in_order "fill-done=$(kline 'from public.meaning_vectors_fill where singleton' last)" "search-build-read=$(kline 'pg_stat_progress_create_index')" \
  "search-build-log=$(kline 'logs deployment/dispatch-fill -c envoy-dispatch')" "fill-down=$(kline 'scale deployment dispatch-fill --replicas 0')"
local failed_tail=' error="build the search index search_items_search_next: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)" built=[] retry=1m0s'
local failed_msg='level=ERROR msg="dispatch: the background build of the search indexes failed; trying again later"'
jq -e --arg f1 "time=2026-12-22T09:01:40Z $failed_msg$failed_tail" --arg f2 "time=2026-12-22T09:03:20Z $failed_msg$failed_tail" --arg f3 "time=2026-12-22T09:05:00Z $failed_msg$failed_tail" \
  '.search_index_build == {outcome: "failed", line: $f3, failures: [$f1, $f2, $f3]}' "$fake/runner/work/copy/prepare.json" >/dev/null &&
  grep -qF "prepare: dispatch-fill's search index build failed, failure 1 of 3 (line 4 of " "$tmp/out" &&
  grep -qF "prepare: dispatch-fill's search index build failed for the third time (line 8 of " "$tmp/out" && ! grep -qF 'was not done within' "$tmp/out" ||
  fail "prepare.json and prepare's output do not record the search index build as failed at its third failure line, each failure posted, or prepare took the failure for its bound: $(jq -c .search_index_build "$fake/runner/work/copy/prepare.json" 2>/dev/null) $(grep -F 'search index build' "$tmp/out")"
jq -e 'has("search_items_search") and .search_items_search == null and .search_items_search_next == false and .search_items_search_old == true' "$fake/runner/work/copy/prepare.json" >/dev/null &&
  grep -qF "prepare: database dispatch holds no index search_items_search before the freeze" "$tmp/out" &&
  grep -qF "prepare: database dispatch before the freeze: search_items_search_next none, search_items_search_old left" "$tmp/out" ||
  fail "prepare.json and prepare's output do not say dispatch holds no search_items_search and search_items_search_old left: $(jq -c '{search_items_search, search_items_search_next, search_items_search_old}' "$fake/runner/work/copy/prepare.json" 2>/dev/null)"
pass "prepare sets the instance's track_io_timing flag the tool answers off on through the tool after its create and before up; a build line missing leaves largest_graph null with its note, and a lock the SQL before the multiply could not take is recorded as not known; dispatch-fill's log holding its search index build's third failure line after its last end line, with no build on dispatch, ends the wait at that reading, not at the bound, and prepare goes on, posting each failure, prepare.json's search_index_build failed with that line and the three failures; a dispatch with no search_items_search records it null, and one holding search_items_search_old records it left"

prepare_stop_setup "$tmp/root-prepare-dump-no-index"
FAKE_SEARCH_INDEX=none FAKE_SEARCH_BUILD=fails run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) && grep -qF "search index build failed for the third time" "$tmp/out" &&
  grep -qF "image-migrated dump is not ready" "$tmp/out" ||
  fail "an image-migrated dump accepted three failed search builds: $(cat "$tmp/out")"
! grep -qF 'VACUUM (FREEZE, ANALYZE)' "$fake/pod-calls" && ! grep -qF 'copy-multiply' "$fake/runner-starts" ||
  fail "the refused image-migrated dump continued to multiply or freeze"
pass "the seed may record three failed search builds; the image-migrated dump with the same absent index refuses before multiply or freeze"
}

seed_test_parts() {
  local dir=$1
  mkdir -p "$dir"
  printf 'the seed dump, its first part\n' >"$dir/linux-replay-seed-0114.dump.part00"
  printf 'and its second\n' >"$dir/linux-replay-seed-0114.dump.part01"
  seed_sha=$(cat "$dir/linux-replay-seed-0114.dump.part00" "$dir/linux-replay-seed-0114.dump.part01" | sha256sum | cut -d' ' -f1)
  seed_manifest=$tmp/replay-2026-10-26.json
  jq -n --arg sha "$seed_sha" --arg s0 "$(sha256sum <"$dir/linux-replay-seed-0114.dump.part00" | cut -d' ' -f1)" \
    --arg s1 "$(sha256sum <"$dir/linux-replay-seed-0114.dump.part01" | cut -d' ' -f1)" \
    --argjson b0 "$(wc -c <"$dir/linux-replay-seed-0114.dump.part00")" --argjson b1 "$(wc -c <"$dir/linux-replay-seed-0114.dump.part01")" \
    '{schema: 1, project: "LINUX", window: {from: "2026-10-26T22:55:00Z", to: "2026-10-26T23:34:00Z"},
      seed: {dump_sha256: $sha, bytes: 1165633327, migration: 114, check: {passed: true, version_size_mismatches: 0, anchors_outside_logged_block: 0},
        parts: [{file: "linux-replay-seed-0114.dump.part00", slug: "linux-replay-seed-0114-dump-part00", version: 1, bytes: $b0, sha256: $s0},
          {file: "linux-replay-seed-0114.dump.part01", slug: "linux-replay-seed-0114-dump-part01", version: 2, bytes: $b1, sha256: $s1}]},
      bundle: {tar_zst_sha256: "0fc9", parts: []}}' >"$seed_manifest"
}

prepare_seed_setup() {
  part=seed1 mark=$tmp/seed-mark-0a.sql guard=$tmp/seed-guard-g1.sql parts=$tmp/seed-parts changed=$tmp/seed-parts-changed
  nomanifest=$tmp/replay-noseed.json failed=$tmp/replay-failed-check.json
  inst=$(scratch_full "$part")
  seed_test_parts "$parts"
  manifest=$seed_manifest sha=$seed_sha
  cp -r "$parts" "$changed"
  printf 'another first part\n' >"$changed/linux-replay-seed-0114.dump.part00"
  jq '.seed = null' "$manifest" >"$nomanifest"
  jq '.seed.check.passed = false' "$manifest" >"$failed"
  printf -- '-- the mark: copy_scratch.marker for :copy_instance\n' >"$mark"
  printf -- '-- the guard: the marked copy alone\n' >"$guard"
  da=$(delete_after 24)
  seed_args=(--instance-part "$part" --delete-after "$da" --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000
    --seed-manifest "$manifest" --seed-issue EXAMPLE-639 --private-projects none "${tool_args[@]}" --prod-address "$cloudsql_prod_addr"
    --mark-sql "$mark" --guard-sql "$guard" --neighbour-prefix loadtest_neighbour_)
  export FAKE_FAST_SLEEP='70 30 10' FAKE_COPY_MULTIPLE=1
  scratch_env "$inst"
}

seed_prepare() {
  local from=$1 pid=""
  shift
  : >"$tmp/carry.out"
  if [ -n "$from" ]; then
    env "$@" FAKE_FAST_SLEEP= bash "$cluster" seed-carry --namespace "$ns" --job "$part" --manifest "$manifest" --dir "$from" --wait 300s >"$tmp/carry.out" 2>&1 &
    pid=$!
  fi
  set +e
  env "$@" FAKE_MIGRATE=carries bash "$cluster" prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]}" >"$tmp/out" 2>&1
  RC=$?
  [ -z "$pid" ] || wait "$pid"
  set -e
}

part_prepare_seed_refusals() {

local flags bad i image doc job cm mountdir
prepare_seed_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-seed
for bad in "--dump-bucket $restore_bucket|--dump-bucket and --dump-prefix are refused beside it" \
  "--dump-prefix $restore_prefix|--dump-bucket and --dump-prefix are refused beside it" \
  "--multiple 10|--multiple 10 with --seed-manifest" "--seed-wait 2x|--seed-wait '2x' is not a whole number" \
  "--seed-wait 25h|--seed-wait '25h' is not a whole number of s, m or h below the restore's own"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "prepare --seed-manifest took '${bad%%|*}': $(cat "$tmp/out")"
done
flags=()
for ((i = 0; i < ${#seed_args[@]}; i++)); do
  if [ "${seed_args[i]}" = --seed-issue ]; then i=$((i + 1)); else flags+=("${seed_args[i]}"); fi
done
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- '--seed-issue <key> is required with --seed-manifest' "$tmp/out"; } || fail "prepare --seed-manifest took no --seed-issue: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]/#$manifest/$nomanifest}"
{ ((RC != 0)) && grep -qF -- 'names no seed (seed is null)' "$tmp/out"; } || fail "prepare took a manifest with no seed: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]/#$manifest/$failed}"
{ ((RC != 0)) && grep -qF -- 'the seed check failed: check.passed is false' "$tmp/out"; } || fail "prepare took a seed whose check failed: $(cat "$tmp/out")"
no_create || fail "a refused prepare --seed-manifest created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused prepare --seed-manifest ran the tool: $(cat "$fake/scratch-sql-calls")"
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  prepare --seed-manifest "$manifest" --seed-issue EXAMPLE-639
((RC == 0)) || fail "run-job -- prepare --seed-manifest exited $RC: $(cat "$tmp/out")"
doc=$(PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$tmp/out") || fail "run-job did not print YAML: $(cat "$tmp/out")"
cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
[ "$(jq -r '.data["seed-manifest"]' <<<"$cm")" = "$(cat "$manifest")" ] &&
  jq -e --arg p "$mountdir/seed-manifest/replay-2026-10-26.json" '.spec.template.spec.containers[0].args | index("--seed-manifest") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  fail "run-job did not carry --seed-manifest under its own name: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
pass "prepare --seed-manifest refuses a dump's flags beside it, no --seed-issue, a multiple other than 1, a --seed-wait that is no duration or not inside the restore's deadline and a manifest with no seed or a failed check before the tool's create; and run-job carries the manifest under its own name"
}

part_prepare_seed() {

local run_dir prep_json doc
prepare_seed_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-seed
seed_prepare "$parts"
((RC == 0)) || fail "prepare --seed-manifest exited $RC: $(cat "$tmp/out") (its carrier: $(cat "$tmp/carry.out"))"
grep -qF "seed-carry: carried 2 of the seed's 2 parts into restore-q8x4m:/work/seed" "$tmp/carry.out" ||
  fail "the carrier beside prepare did not carry the seed's parts: $(cat "$tmp/carry.out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
doc=$(awk '/^# restore.yaml:/ { on = 1 } on { print } on && /^---$/ { exit }' "$fake/created.yaml")
for bad in gcsfuse 'bucketName:' 'mountPath: /dump'; do
  ! grep -qF -- "$bad" <<<"$doc" || fail "the seed's restore Job holds the dump's '$bad': $doc"
done
for want in 'serviceAccountName: dispatch-copy-restore' 'sizeLimit: 3Gi' 'ephemeral-storage: 4Gi'; do
  grep -qF -- "$want" <<<"$doc" || fail "the seed's restore Job lacks '$want': $doc"
done
cmp -s "$manifest" "$fake/restore/work/replay-2026-10-26.json" || fail "the manifest did not reach the restore's pod under its own name"
[ "$(sed -n 1,5p "$fake/pod-calls")" = "guard postgres restore-create
psql postgres create database dispatch
guard dispatch
restore seed replay-2026-10-26.json EXAMPLE-639 60m
psql dispatch create extension if not exists pg_stat_statements" ] ||
  fail "the seed's restore did not run behind the restore's guards: $(cat "$fake/pod-calls")"
grep -qF " sh /work/replay-2026-10-26.json EXAMPLE-639 4 60m" "$fake/restore-runs" ||
  fail "the seed's restore was not given the manifest in its pod, the issue, the jobs and the wait: $(cat "$fake/restore-runs")"
in_order "restore=$(kline 'exec restore-q8x4m -c restore')" "mark=$(kline '-f /work/mark.sql')" \
  "migration=$(kline 'select max(version) from schema_migrations')" "fixture=$(kline "-- replay fixture preparation $sha")" \
  "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")" \
  "multiply=$(kline 'copy-multiply')" "mark-ready=$(kline '/work/loadgen copy -mark-ready ')"
grep -A12 -- '^copy-multiply ' "$fake/runner-starts" | grep -qE -- '-multiple 1( |$)' && ! grep -q -- '-recovery-point' "$fake/runner-starts" ||
  fail "the seed was not copied at multiple 1 from its restored source: $(grep -A12 -- '^copy-multiply ' "$fake/runner-starts")"
jq -e --arg sha "$sha" '.restore | .kind == "seed" and .seed_manifest == "replay-2026-10-26.json" and .seed_dump_sha256 == $sha
  and .seed_issue == "EXAMPLE-639" and .snapshot == "2026-10-26T23:34:00Z" and .build_started_at == "2026-12-19T10:00:00Z" and .size_bytes == 10737418240
  and (has("seed_bucket") | not)' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the seed's restore: $(jq -c .restore "$run_dir/state.json")"
prep_json=$fake/runner/work/copy/prepare.json
jq -e --arg sha "$sha" '.snapshot == "2026-10-26T23:34:00Z" and .build_started_at == "2026-12-19T10:00:00Z"
  and .seed == {manifest: "replay-2026-10-26.json", dump_sha256: $sha, issue: "EXAMPLE-639",
    fixture_preparation: {ran: true, seed_dump_sha256: $sha, project: "LINUX", person: "person-seed", events_changed: 1}}
  and ([.steps[].step] | index("restore") < index("mark") and index("mark") < index("seed-fixture") and index("seed-fixture") < index("migrate")
    and index("migrate") < index("multiply"))' "$prep_json" >/dev/null ||
  fail "prepare.json does not name the seed with no dump snapshot, its fixture preparation, or its steps in order: $(jq -c '{snapshot, build_started_at, seed, steps: [.steps[].step]}' "$prep_json" 2>/dev/null)"
jq -e --slurpfile p "$prep_json" '.ready_at == $p[0].frozen_at' "$fake/runner/work/copy/copy.json" >/dev/null ||
  fail "the seed's copy.json is not ready at prepare.json's frozen_at: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null)"
[ ! -e "$fake/seed-ids-moved" ] || fail "prepare moved an id map the seed keeps under the names loadgen reads"
[ "$(grep -c '^psql dispatch select (select count(\*) from pg_locks ' "$fake/pod-calls")" = 1 ] &&
  jq -e '.search_index_build == {outcome: "none", line: null, failures: []}' "$prep_json" >/dev/null &&
  grep -qF "prepare: dispatch-fill logs no search index build and none runs on dispatch, so dispatch-fill stops" "$tmp/out" ||
  fail "prepare whose dispatch-fill logs no search index build, as main's or a head's that found its indexes built, did not end the wait at its first reading, say so, and record search_index_build none with a null line: $(grep -c 'pg_stat_progress_create_index' "$fake/pod-calls") database reads, $(jq -c .search_index_build "$prep_json" 2>/dev/null)"
pass "prepare --seed-manifest restores the seed in the restore's pod of the restore identity with no dump mount and its /work sized for the seed's parts and joined dump, behind the guard on postgres and on dispatch, its restore waiting for the parts its carrier brings into /work/seed, records it in state.json with its issue, marks it, reads its migration against the manifest's, runs loadgen replay-creator-sql's fixture preparation for its SHA-256, runs the head's migrate Job, copies it at multiple 1 from the restored source, and names the seed and its fixture preparation in prepare.json with no dump snapshot; its dispatch-fill, logging no search index build, stops at the wait's first reading, and prepare.json's search_index_build is none with a null line"
}

part_prepare_seed_old_ids() {

prepare_seed_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-seed-old-ids
seed_prepare "$parts" FAKE_SEED_OLD_IDS=1
((RC == 0)) && [ -e "$fake/seed-ids-moved" ] || fail "prepare on a seed with the older id map exited $RC or did not move it: $(cat "$tmp/out")"
in_order "fixture=$(kline "-- replay fixture preparation $sha")" "move=$(kline 'alter table loadtest.replay_ids set schema public')" \
  "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")"
started=$(grep -oE '^(stub-embed-seed|prepare-seed-vectors|prepare-m1-seed-finish|copy-multiply) ' "$fake/runner-starts" | tr -d '\n')
[[ $started == "stub-embed-seed prepare-seed-vectors "* ]] && grep -A8 -- '^prepare-seed-vectors ' "$fake/runner-starts" | grep -qF 'loadgen seed-finish -pg-file "$f" -only vectors -unindexed-documents 4 ' ||
  fail "prepare on a seed, which holds no vector, did not start the stand-in embedder and wait for each window's vector before the graphs are dropped and built: $started"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts" | grep -qF 'loadgen seed-finish -pg-file "$f" -unindexed-documents 4 -timeout ' ||
  fail "the seed's copy waits for the four documents that no server indexes: $(grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts")"
awk '/^---$/ { fill = 0 } /name: dispatch-fill$/ { fill = 1 } fill && /value: https:\/\/stub-embed\.[a-z0-9-]+\.svc$/ { found = 1 } END { exit !found }' "$fake/applied.yaml" ||
  fail "dispatch-fill, which fills the seed's vectors, was applied without the stand-in embedder"
in_order "quota=$(kline 'set env deployment/dispatch-fill DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000000')" "start=$(kline 'scale deployment dispatch-fill --replicas 1')"
pass "prepare --seed-manifest moves a seed's older id map under the names loadgen reads, after the fixture preparation and before the head's migrate Job"
}

prepare_seed_stops() {
  local first=$1 last=$2 flags i
  local -a rows
  prepare_seed_setup
  rows=("|FAKE_LOADGEN_FAIL=replay-creator-sql|is not the immutable fixture loadgen prepares|restore-none"
    "|FAKE_SEED_WAIT_S=1|no carrier finished the seed's parts: /work/seed/ready was not there within the restore's -seed-wait 60m|restore"
    "$changed|FAKE_SEED_WAIT_S=60|part linux-replay-seed-0114.dump.part00 has SHA-256 $(sha256sum <"$changed/linux-replay-seed-0114.dump.part00" | cut -d' ' -f1); the manifest says $(jq -r '.seed.parts[0].sha256' "$manifest")|restore"
    "$parts|FAKE_SEED_MIGRATION=113|the restored seed is at migration 113, the manifest says 114|fixture"
    "$parts|FAKE_FIXTURE=unverified|the fixture preparation returned no verified changed-event record|fixture")
  for ((i = first; i <= last; i++)); do
    IFS='|' read -r -a flags <<<"${rows[i - 1]}"
    reset_fake
    export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-seed-stop-$i
    seed_prepare "${flags[0]}" "${flags[1]}"
    { ((RC == 1)) && grep -qF -- "${flags[2]}" "$tmp/out"; } || fail "prepare --seed-manifest under ${flags[1]} exited $RC or does not say '${flags[2]}': $(cat "$tmp/out")"
    case ${flags[3]} in
      restore-none) [ ! -s "$fake/pod-calls" ] && [ ! -s "$fake/restore-job.log" ] || fail "prepare under ${flags[1]} ran the restore: $(cat "$fake/pod-calls" 2>/dev/null)" ;;
      restore)
        [ "$(tail -n1 "$fake/pod-calls")" = "restore seed replay-2026-10-26.json EXAMPLE-639 60m" ] && [ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] &&
          ! grep -qF -- '-f /work/mark.sql' "$fake/kubectl.log" || fail "prepare under ${flags[1]} went on after the seed's restore, or did not delete its Job: $(cat "$fake/pod-calls")"
        ;;
      fixture)
        ! grep -q ' migrate-dispatch ' "$fake/job-events.log" && ! grep -qF 'copy-multiply' "$fake/kubectl.log" ||
          fail "prepare under ${flags[1]} ran the migrate step or the copy after the fixture preparation stopped"
        ;;
    esac
    [ ! -f "$fake/lock.json" ] && grep -qF -- "delete $inst" "$tmp/out" || fail "prepare under ${flags[1]} did not run down and name the instance's delete command: $(cat "$tmp/out")"
  done
}

part_prepare_seed_stops() {

prepare_seed_stops 1 2
pass "a seed loadgen will not prepare and no carrier by the restore's wait stop prepare --seed-manifest before what follows, and it runs down and names the instance's delete command"
}

part_prepare_seed_part_stops() {

prepare_seed_stops 3 4
pass "a carried part that does not verify and another migration stop prepare --seed-manifest before what follows, and it runs down and names the instance's delete command"
}

part_prepare_seed_fixture_stops() {

prepare_seed_stops 5 5
pass "an unverified fixture stops prepare --seed-manifest before the migrate step and the copy, and it runs down and names the instance's delete command"
}

part_seed_fetch() {

local dir=$tmp/seed-fetch seed_sha seed_manifest wrong=$tmp/replay-wrong-sha.json
seed_test_parts "$tmp/seed-source"
mkdir -p "$fake/artifacts/EXAMPLE-639"
cp "$tmp/seed-source/linux-replay-seed-0114.dump.part00" "$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part00.v1"
cp "$tmp/seed-source/linux-replay-seed-0114.dump.part01" "$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part01.v2"
jq '.seed.dump_sha256 = ("e" * 64)' "$seed_manifest" >"$wrong"
unset DISPATCH_TOKEN_FILE
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
((RC == 0)) || fail "seed-fetch exited $RC: $(cat "$tmp/out")"
[ "$(cat "$fake/dispatch-api.log")" = "/api/v1/issues/EXAMPLE-639/artifacts/linux-replay-seed-0114-dump-part00/versions/1
/api/v1/issues/EXAMPLE-639/artifacts/linux-replay-seed-0114-dump-part01/versions/2" ] &&
  cmp -s "$dir/linux-replay-seed-0114.dump.part00" "$tmp/seed-source/linux-replay-seed-0114.dump.part00" &&
  cmp -s "$dir/linux-replay-seed-0114.dump.part01" "$tmp/seed-source/linux-replay-seed-0114.dump.part01" ||
  fail "seed-fetch did not fetch each part once, in order, through dispatch api: $(cat "$fake/dispatch-api.log" 2>/dev/null)"
: >"$fake/dispatch-api.log"
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
((RC == 0)) && [ ! -s "$fake/dispatch-api.log" ] || fail "seed-fetch again exited $RC or fetched again parts it held: $(cat "$fake/dispatch-api.log")"
printf 'changed\n' >"$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part01.v2"
rm -f -- "$dir/linux-replay-seed-0114.dump.part01"
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
{ ((RC != 0)) && grep -qF "part linux-replay-seed-0114.dump.part01: sha256 $(printf 'changed\n' | sha256sum | cut -d' ' -f1), the manifest says" "$tmp/out" &&
  [ ! -e "$dir/linux-replay-seed-0114.dump.part01" ]; } || fail "seed-fetch kept a changed part, or did not name it: $(cat "$tmp/out")"
cp "$tmp/seed-source/linux-replay-seed-0114.dump.part01" "$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part01.v2"
run_cluster seed-fetch --namespace "$ns" --manifest "$wrong" --issue EXAMPLE-639 --dir "$dir"
{ ((RC != 0)) && grep -qF "the joined seed parts' sha256 is $seed_sha, the manifest's dump_sha256 $(printf 'e%.0s' {1..64})" "$tmp/out"; } ||
  fail "seed-fetch took parts whose join is not the manifest's seed: $(cat "$tmp/out")"
rm -rf -- "$dir"
FAKE_DISPATCH_API_FAIL=1 run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
{ ((RC != 0)) && grep -qF "dispatch: GET /api/v1/issues/EXAMPLE-639/artifacts/linux-replay-seed-0114-dump-part00/versions/1: 403 Forbidden" "$tmp/out"; } ||
  fail "a refused download did not stop seed-fetch with the CLI's answer: $(cat "$tmp/out")"
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue 'dispatch://EXAMPLE-639' --dir "$dir"
{ ((RC != 0)) && grep -qF -- "--issue 'dispatch://EXAMPLE-639' is not an issue key" "$tmp/out"; } || fail "seed-fetch took an issue of no key: $(cat "$tmp/out")"
pass "seed-fetch fetches the seed's parts one at a time through dispatch api where the pod holds no token file, keeps a part whose SHA-256 matches, refuses and deletes a changed one, refuses parts whose join is not the manifest's seed, and stops on a refused download with the CLI's answer"
}

part_seed_carry() {

local parts=$tmp/seed-carry-parts seed_sha seed_manifest pod_dir=$fake/restore/work/seed lines
reset_fake
seed_test_parts "$parts"
export FAKE_FAST_SLEEP=10
local carry=(seed-carry --namespace "$ns" --job seed1 --manifest "$seed_manifest" --dir "$parts")
run_cluster "${carry[@]}" --wait 1s
{ ((RC != 0)) && grep -qF "no restore pod of the Job seed1 did not wait for the seed's parts (/work/seed/waiting) within --wait 1s" "$tmp/out"; } ||
  fail "seed-carry with no restore pod did not stop at its --wait: $(cat "$tmp/out")"
jq -n '{items: [{metadata: {name: "restore-q8x4m", labels: {"dispatch-loadtest/role": "restore"}}, status: {phase: "Running"}},
  {metadata: {name: "restore-x2b7q", labels: {"dispatch-loadtest/role": "restore"}}, status: {phase: "Running"}}]}' >"$fake/pods.role.restore.json"
run_cluster "${carry[@]}" --wait 1s
{ ((RC != 0)) && grep -qF "the Job seed1 runs several restore pods (restore-q8x4m restore-x2b7q)" "$tmp/out"; } || fail "seed-carry took one of several restore pods: $(cat "$tmp/out")"
jq -n '{items: [{metadata: {name: "restore-q8x4m", labels: {"dispatch-loadtest/role": "restore"}}, status: {phase: "Running"}}]}' >"$fake/pods.role.restore.json"
run_cluster "${carry[@]}" --wait 1s
{ ((RC != 0)) && grep -qF "restore-q8x4m did not wait for the seed's parts (/work/seed/waiting) within --wait 1s" "$tmp/out" && [ ! -e "$pod_dir/ready" ]; } ||
  fail "seed-carry carried into a pod whose restore does not wait: $(cat "$tmp/out")"
mkdir -p "$pod_dir" && : >"$pod_dir/waiting"
: >"$fake/kubectl.log"
run_cluster "${carry[@]}"
((RC == 0)) || fail "seed-carry exited $RC: $(cat "$tmp/out")"
grep -qF -- "get pods -l job-name=seed1-restore,dispatch-loadtest/role=restore -o json" "$fake/kubectl.log" ||
  fail "seed-carry did not look for the restore pod of the Job seed1's restore Job: $(grep -F 'get pods' "$fake/kubectl.log")"
lines=$(grep -E ' cp | mv | touch ' "$fake/kubectl.log" | sed -E 's/^.* (cp|mv|touch) /\1 /; s#'"$parts"'/##; s#restore-q8x4m:##')
[ "$lines" = "cp linux-replay-seed-0114.dump.part00 /work/seed/linux-replay-seed-0114.dump.part00.part -c restore
mv /work/seed/linux-replay-seed-0114.dump.part00.part /work/seed/linux-replay-seed-0114.dump.part00
cp linux-replay-seed-0114.dump.part01 /work/seed/linux-replay-seed-0114.dump.part01.part -c restore
mv /work/seed/linux-replay-seed-0114.dump.part01.part /work/seed/linux-replay-seed-0114.dump.part01
touch /work/seed/ready" ] || fail "seed-carry did not copy each part to .part, move it, then write ready last: $lines"
cmp -s "$parts/linux-replay-seed-0114.dump.part01" "$pod_dir/linux-replay-seed-0114.dump.part01" && [ -e "$pod_dir/ready" ] && ! ls "$pod_dir"/*.part >/dev/null 2>&1 ||
  fail "the restore's pod does not hold the parts and ready, with no half part: $(ls "$pod_dir")"
rm -f -- "$pod_dir/ready" "$pod_dir/linux-replay-seed-0114.dump.part01"
: >"$fake/kubectl.log"
run_cluster "${carry[@]}"
((RC == 0)) && [ "$(grep -c ' cp ' "$fake/kubectl.log")" = 1 ] && grep -qF 'dump.part01.part' "$fake/kubectl.log" ||
  fail "a second carrier copied again a part the pod held: $(grep ' cp ' "$fake/kubectl.log")"
rm -f -- "$pod_dir/ready" "$pod_dir/linux-replay-seed-0114.dump.part00"
FAKE_SEED_CP_FAIL=1 run_cluster "${carry[@]}"
{ ((RC != 0)) && grep -qF "seed-carry: kubectl -n $ns cp $parts/linux-replay-seed-0114.dump.part00 restore-q8x4m:/work/seed/linux-replay-seed-0114.dump.part00.part -c restore answered: error: unable to upgrade connection: Forbidden" "$tmp/out" &&
  [ ! -e "$pod_dir/ready" ]; } || fail "a refused cp did not stop seed-carry quoting kubectl's answer: $(cat "$tmp/out")"
FAKE_SEED_EXEC_FAIL=1 run_cluster "${carry[@]}"
{ ((RC != 0)) && grep -qF "(the read of /work/seed/waiting) answered: Error from server (Forbidden): pods \"restore-q8x4m\" is forbidden" "$tmp/out"; } ||
  fail "a refused exec did not stop seed-carry quoting kubectl's answer: $(cat "$tmp/out")"
pass "seed-carry refuses several restore pods of its Job, waits until --wait for the one whose restore waits for the parts, copies each part to .part and moves it to its name, then writes ready last; a second carrier copies only a part the pod lacks; a refused cp or exec stops it quoting kubectl's answer"
}

search_index_records() {
  local head='CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)'
  local main='CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)'
  local built='time=2026-12-22T09:02:46Z level=INFO msg="dispatch: built the search indexes in the background; a search of the present now reads them" built=4 took=2m45s'
  local failed='time=2026-12-22T09:01:40Z level=ERROR msg="dispatch: the background build of the search indexes failed; trying again later" retry=1m0s'
  local record kind def next old outcome line
  for record in "kept|$head|false|false|built" "failed|$main|false|false|failed" "foreign|$main|false|false|built" "next|$head|true|false|built" "old|$head|false|true|built"; do
    IFS='|' read -r kind def next old outcome <<<"$record"
    line=$built
    [ "$outcome" != failed ] || line=$failed
    jq -n --arg i "$1" --arg d "$def" --argjson n "$next" --argjson o "$old" --arg b "$outcome" --arg l "$line" \
      '{instance: {name: $i}, search_items_search: $d, search_items_search_next: $n, search_items_search_old: $o, search_index_build: {outcome: $b, line: $l}}' >"$tmp/prepare-$kind.json"
  done
}

shape_setup() {
  part=shape1 prep=${cloudsql_prefix}prep1-a1b2c3 reuse=$tmp/shape-copy.json reuse_nosnap=$tmp/shape-copy-nosnap.json
  inst=$(scratch_full "$part")
  hot=$tmp/hot-set.txt rels=$tmp/prewarm-relations.txt nprofile=$tmp/shape-neighbour-profile.json wrates=$tmp/shape-webhook-rates.json
  printf '{"schema": 1, "groups": [{"name": "broker"}, {"name": "daemons"}]}\n' >"$nprofile"
  da=$(delete_after 6)
  jq -n --arg s "$(date -u -d '-1 hour' +%Y-%m-%dT%H:%M:%SZ)" --arg b "$(date -u -d '-50 min' +%Y-%m-%dT%H:%M:%SZ)" --arg r "$(date -u -d '-10 min' +%Y-%m-%dT%H:%M:%S.250Z)" \
    '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z", source: {kind: "dump", snapshot_time: $s, build_started_at: $b}, ready_at: $r}' >"$reuse"
  deadline=$(date -u -d "@$(($(date -u -d "$(jq -r .source.snapshot_time "$reuse")" +%s) + 86400))" +%Y-%m-%dT%H:%M:%SZ)
  jq 'del(.source)' "$reuse" >"$reuse_nosnap"
  printf '# the search family'"'"'s relations\nembeddings\nissues\n' >"$hot"
  printf 'embeddings\nembeddings_embedding_hnsw_idx\n' >"$rels"
  printf '{"source": "a test", %s, "deliveries": [{"event": "push"}]}\n' "$mix_day" >"$wrates"
  graph_kinds=$tmp/graph-kinds.json
  printf '{"bounds":{"issue":{"key":"issue","column":"embedding_prefix","predicate":"kind = '"'"'issue'"'"'","bound":5100,"large_when":">="}}}\n' >"$graph_kinds"
  bounds=(--graph-bound 'ask_part>10000' --graph-bound 'comment_block>10000' --graph-bound 'document_block>10000'
    --graph-bound 'issue>=5100' --graph-bound 'message_block>10000')
  bound_flags="-bound 'ask_part>10000' -bound 'comment_block>10000' -bound 'document_block>10000' -bound 'issue>=5100' -bound 'message_block>10000'"
  shape_unbound=(--prepared "$prep" --instance-part "$part" --delete-after "$da" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --warmup 30m "${embed_args[@]}")
  shape_core=("${shape_unbound[@]}" "${bounds[@]}" --graph-kinds "$graph_kinds")
  shape_base=("${shape_core[@]}" --wave 1 --run-kind first)
  shape_args=("${shape_base[@]}" --tier db-custom-N4-48-393216 --edition ENTERPRISE --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200
    --hot-set-relations "$hot" --fault-delay 'GET /api/v1/search=2s' --headroom 1.2,1.5 --headroom-duration 1m
    --prewarm restart,restart:DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3,stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank --prewarm-duration 1m --prewarm-at 30s --neighbour-profile "$nprofile"
    --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --dispatch-env DISPATCH_ARMS_NOTE=a=b)
  export FAKE_FAST_SLEEP='70 30 10'
  scratch_env "$inst"
}

part_shape_refusals() {

local bad flags
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape
search_index_records "$prep"
for bad in "--prewarm restart,bogus --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,bogus' is not" \
  "--webhook-rates $wrates|--webhook-rates sends for the warm-up and the window as planned, while the measured warm-up ends at its file" \
  "--prewarm cold --prewarm-duration 1m --prewarm-at 30s|--prewarm 'cold' is not a list of restart, stop, restart:NAME=VALUE" \
  "--prewarm warm --prewarm-duration 1m --prewarm-at 30s|--prewarm 'warm' is not a list of restart, stop, restart:NAME=VALUE" \
  "--prewarm restart,restart --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,restart' is not a list" \
  "--prewarm stop:ARMS=on --prewarm-duration 1m --prewarm-at 30s|--prewarm 'stop:ARMS=on' is not a list" \
  "--prewarm restart:arms=on --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart:arms=on' is not a list" \
  "--prewarm restart:ARMS --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart:ARMS' is not a list" \
  "--prewarm restart:ARMS=on --prewarm-duration 1m --prewarm-at 30s|'ARMS=on' is no DISPATCH_NAME=VALUE" \
  "--prewarm restart:DISPATCH_A=1,bogus --prewarm-duration 1m --prewarm-at 30s|'bogus' is neither restart, stop, KIND:NAME=VALUE nor" \
  "--prewarm restart,DISPATCH_A=1 --prewarm-duration 1m --prewarm-at 30s|'DISPATCH_A=1' is neither restart, stop, KIND:NAME=VALUE nor" \
  "--prewarm stop:DISPATCH_A=1,DISPATCH_A=2 --prewarm-duration 1m --prewarm-at 30s|the step stop:DISPATCH_A=1,DISPATCH_A=2 names DISPATCH_A twice" \
  "--pause-after-measured|--pause-after-measured needs --pause-max D" "--pause-after-measured --pause-max soon|--pause-after-measured needs --pause-max D" \
  "--pause-max 30m|--pause-max belongs to --pause-after-measured" "--hub-claim-bytes 0|--hub-claim-bytes '0' is not a whole number of bytes above 0" \
  "--hub-claim-bytes 5GiB|--hub-claim-bytes '5GiB' is not a whole number of bytes above 0" \
  "--prewarm restart:DISPATCH_A=1,DISPATCH_A=2 --prewarm-duration 1m --prewarm-at 30s|the step restart:DISPATCH_A=1,DISPATCH_A=2 names DISPATCH_A twice" \
  "--prewarm restart:DISPATCH_A=1,DISPATCH_B=2,restart:DISPATCH_B=2,DISPATCH_A=1 --prewarm-duration 1m --prewarm-at 30s|the step restart:DISPATCH_B=2,DISPATCH_A=1 comes twice" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-relations $rels|shape takes no --prewarm-relations" \
  "--dispatch-env dispatch_arms=on|--dispatch-env 'dispatch_arms=on' is not NAME=VALUE" \
  "--dispatch-env 9ARMS=on|--dispatch-env '9ARMS=on' is not NAME=VALUE" "--dispatch-env ARMS|--dispatch-env 'ARMS' is not NAME=VALUE" \
  "--dispatch-env ARMS=on --dispatch-env ARMS=off|--dispatch-env names ARMS twice" \
  "--production-env dispatch_x=1|--production-env 'dispatch_x=1' is not NAME=VALUE" \
  "--production-env DISPATCH_A=1 --production-env DISPATCH_A=2|--production-env names DISPATCH_A twice" \
  "--dispatch-env DISPATCH_A=1 --production-env DISPATCH_A=2|--dispatch-env and --production-env both name DISPATCH_A" \
  "--database-gauge-project Example_Project|--database-gauge-project 'Example_Project' is not a Google project id" \
  "--database-gauge-project example-project --production-env DISPATCH_DATABASE_GAUGE=a:b:c|--database-gauge-project composes DISPATCH_DATABASE_GAUGE" \
  "--graph-bound issue=5100|--graph-bound 'issue=5100' is not KIND>N or KIND>=N" "--graph-bound Issue>5100|--graph-bound 'Issue>5100' is not KIND>N or KIND>=N" \
  "--graph-bound issue>-1|--graph-bound 'issue>-1' is not KIND>N or KIND>=N" "--graph-wait 1h|shape takes no --graph-wait" \
  "--prewarm-at 30s|--prewarm-at belongs to --prewarm" "--flag effective_cache_size=100GB|keeps Cloud SQL's default effective_cache_size" \
  "--tier db-custom-48-393216 --zone us-central1-a|--zone is create's alone" "--dump-bucket $restore_bucket|shape takes no --dump-bucket" \
  "--variant-sql $hot|shape takes no --variant-sql" "--headroom 1.2,0.9 --headroom-duration 1m|--headroom '1.2,0.9' is not" \
  "--headroom 1.2,1.2 --headroom-duration 1m|--headroom '1.2,1.2' is not" "--headroom 1.2|--headroom needs --headroom-duration" \
  "--headroom-duration 1m|--headroom-duration belongs to --headroom" \
  "--neighbour-profile $nprofile --drop-neighbours|--neighbour-profile (a shared run) and --drop-neighbours (an alone run) are refused together" \
  "--probe both|--neighbour-profile FILE (a shared run: loadgen neighbour-drive beside the measured replay) or --drop-neighbours" \
  "--drop-neighbours --neighbour-conns 32|--neighbour-conns belongs to --neighbour-profile" \
  "--neighbour-profile $nprofile --neighbour-conns 0|--neighbour-conns '0' is not a whole number above 0" \
  "--drop-neighbours --graph-start-bound 6h|shape takes no --graph-start-bound" \
  "--prewarm restart,stop --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart-2 --prewarm-past-60-size 3m --prewarm-scope-bytes 1|--prewarm-past-60 'restart-2' names no step of --prewarm" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-scope-bytes 1|--prewarm-past-60 needs --prewarm-past-60-size D" \
  "--prewarm restart --prewarm-duration 2m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 1m --prewarm-scope-bytes 1|--prewarm-past-60-size 1m is under --prewarm-duration 2m" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m|--prewarm-past-60 needs --prewarm-scope-bytes N" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60-size 3m|--prewarm-past-60-size belongs to --prewarm-past-60" \
  "--prewarm-past-60 restart|--prewarm-past-60 belongs to --prewarm" \
  "--prewarm restart,restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m --prewarm-scope-bytes 1|--prewarm 'restart,restart' is not a list" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m --prewarm-scope-bytes 1 --webhook-rates $wrates|give --prewarm-past-60 no --webhook-rates" \
  "--prepare-record $tmp/prepare-failed.json|the copy $prep's prepare.json ($tmp/prepare-failed.json) breaks the search index rule: the search index build failed: time=2026-12-22T09:01:40Z" \
  "--prepare-record $tmp/prepare-foreign.json|breaks the search index rule: search_items_search is CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off), which does not end with USING gin (project_key, kind, search) WITH (fastupdate=off)" \
  "--prepare-record $tmp/prepare-next.json|breaks the search index rule: search_items_search_next is left" \
  "--prepare-record $tmp/prepare-old.json|breaks the search index rule: search_items_search_old is left" \
  "--search-index-fix dispatch://example/comment/search-index-fix|--search-index-fix belongs to --prepare-record" \
  "--prepare-record $tmp/prepare-kept.json --prewarm restart,bogus --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,bogus' is not" \
  "--prepare-record $tmp/prepare-old.json --search-index-fix dispatch://example/comment/search-index-fix --prewarm restart,bogus --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,bogus' is not"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
local window_flags window_duration window_error
for bad in "--neighbour-profile $nprofile --neighbour-start-minute -1|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 60|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 1.5|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute later|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 59|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 39|22m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile|61m|--duration" \
  "--neighbour-profile $nprofile|90s|--duration" \
  "--drop-neighbours --neighbour-start-minute 0|2m|--neighbour-start-minute" \
  "--drop-neighbours --neighbour-start-minute 39|2m|--neighbour-start-minute" \
  "--neighbour-start-minute 39|2m|--neighbour-start-minute"; do
  IFS='|' read -r window_flags window_duration window_error <<<"$bad"
  read -r -a flags <<<"$window_flags"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#2m/$window_duration}" "${flags[@]}"
  ((RC != 0)) && grep -qF -- "$window_error" "$tmp/out" ||
    fail "shape took an invalid neighbour window '$bad': $(cat "$tmp/out")"
done
for bad in "--drop-neighbours|--wave N is required" "--drop-neighbours --wave 0 --run-kind first|--wave N is required" \
  "--drop-neighbours --wave 1|--run-kind '' is not" "--drop-neighbours --wave 1 --run-kind cold|--run-kind 'cold' is not" \
  "--drop-neighbours --wave 1 --run-kind control|--run-kind control is the base's control run"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#30m/29m}" --drop-neighbours
{ ((RC != 0)) && grep -qF -- "warm-up (--warmup 29m) must be at least 30 minutes and at most 2 hours" "$tmp/out"; } || fail "shape took a warm-up under 30 minutes: $(cat "$tmp/out")"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_unbound[@]}" --wave 1 --run-kind first --drop-neighbours
{ ((RC != 0)) && grep -qF -- "--graph-bound is required" "$tmp/out"; } || fail "shape took no --graph-bound: $(cat "$tmp/out")"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_unbound[@]}" "${bounds[@]}" --wave 1 --run-kind first --drop-neighbours
{ ((RC != 0)) && grep -qF -- "--graph-kinds FILE is required" "$tmp/out"; } || fail "shape took --graph-bound without --graph-kinds: $(cat "$tmp/out")"
for kind in second control-delay; do
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind "$kind" --drop-neighbours \
    --fault-delay 'GET /api/v1/search=2s' --headroom 1.2 --headroom-duration 1m
  { ((RC != 0)) && grep -qF -- "--run-kind $kind takes no --headroom" "$tmp/out"; } || fail "shape --run-kind $kind took --headroom: $(cat "$tmp/out")"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind "$kind" --drop-neighbours \
    --fault-delay 'GET /api/v1/search=2s' --prewarm restart --prewarm-duration 1m --prewarm-at 30s
  { ((RC != 0)) && grep -qF -- "--run-kind $kind takes no --prewarm" "$tmp/out"; } || fail "shape --run-kind $kind took --prewarm: $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind control-delay --drop-neighbours
{ ((RC != 0)) && grep -qF -- "--run-kind control-delay is the head's run with a delay on the search route, so it needs --fault-delay" "$tmp/out"; } ||
  fail "shape --run-kind control-delay took no --fault-delay: $(cat "$tmp/out")"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#$part/Bad_Part}"
{ ((RC != 0)) && grep -qF -- "PART 'Bad_Part' is not" "$tmp/out"; } || fail "shape took a PART that is no part of an instance's name: $(cat "$tmp/out")"
no_create || fail "a refused shape created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape ran the tool: $(cat "$fake/scratch-sql-calls")"
pass "shape refuses a warm-up under 30 minutes, no --graph-bound or one of another form, --headroom and --prewarm on a second or control-delay run, a control-delay run with no --fault-delay, --neighbour-conns of 0 or on an alone run, --prewarm cold, --prewarm-relations, a malformed or repeated --dispatch-env, --graph-start-bound, --variant-sql, a malformed --headroom, both or neither of --neighbour-profile and --drop-neighbours, and a --prewarm-past-60 that names no step, lacks its size or scope bytes, has a size under --prewarm-duration or comes with --webhook-rates, and its flags without it; the pause flags and a --hub-claim-bytes that is no whole number above 0 are refused too, and by name a copy whose --prepare-record breaks the search index rule (its build failed, its search_items_search not the head's definition, search_items_search_next or search_items_search_old left), and --search-index-fix with no --prepare-record, each before the tool runs or anything is created"
}

shape_prewarm_run() {
  local a skip=0 args=()
  shape_setup
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  for a in "${shape_args[@]/#2m/15m}"; do
    if ((skip)); then skip=0; continue; fi
    case $a in --headroom | --headroom-duration | --prewarm | --prewarm-duration | --prewarm-at) skip=1; continue ;; esac
    args+=("$a")
  done
  [ -z "$2" ] || args+=(--headroom "$2" --headroom-duration 1m)
  [ -z "$3" ] || args+=(--prewarm "$3" --prewarm-duration 1m --prewarm-at 30s)
  FAKE_GRAPH_COLD_PREWARM=stop run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${args[@]}" --neighbour-start-minute 39 "${@:4}"
  ((RC == 0)) || fail "shape exited $RC: $(cat "$tmp/out")"
  run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
}

shape_prewarm_own() {
  local plain=' (judge-input|meta|summary|graphs-warm|fleet|images|layout|stand-ins|hub-store|background-start|background-end|meaning-graphs|bus-stream|attribution-passes|ci-lane)\.json( |$)| prewarm-(log\.txt|rate\.json)( |$)'
  [ "$(scratch_verbs)" = "clone $prep $part $da
set $inst --tier db-custom-N4-48-393216 --edition ENTERPRISE --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200$1
delete $inst" ] || fail "shape's tool calls are not the clone, the set, each prewarm step's and the delete: $(scratch_verbs)"
  [ "$(paste -sd' ' "$fake/steps-current" 2>/dev/null)" = "$2" ] ||
    fail "the steps did not each write their name into the runner's /work/steps/current as they started: $(cat "$fake/steps-current" 2>/dev/null)"
  jq -e --argjson v "$3" 'length == ($v | length) and all(.[]; (.requested_at | test("^[0-9]{4}-")) and (.returned_at | test("^[0-9]{4}-")) and .exit == 0)
    and map(.verb) == $v' "$fake/runner/work/steps/shape/verbs.json" >/dev/null ||
    fail "verbs.json does not time each verb of the run: $(cat "$fake/runner/work/steps/shape/verbs.json" 2>/dev/null)"
  jq -e "$4" "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
    fail "shape.json does not name the run's prewarm list, prewarm steps, graph waits and prewarm-rate exits: $(jq -c '{prewarm, prewarm_skipped, prewarm_steps, steps, prewarm_rate_exit}' "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
  [ "$(grep -c '^pg-' "$fake/runner-starts")" = 3 ] &&
    ! grep '^pg-' "$fake/runner-starts" | grep -vqF -- ' -meaning-graphs -bound ask_part>10000 -bound comment_block>10000 -bound document_block>10000 -bound issue>=5100 -bound message_block>10000' ||
    fail "a pg-statements of the run ran without -meaning-graphs and each --graph-bound: $(grep '^pg-' "$fake/runner-starts")"
  [ "$(grep -c '^neighbour-' "$fake/runner-starts")" = 1 ] || fail "a headroom or prewarm step ran a neighbour load: $(grep '^neighbour-' "$fake/runner-starts")"
  ! p=$plain awk '$1 != "shape" && $0 ~ ENVIRON["p"]' "$fake/job-files-runs" | grep -q . ||
    fail "a step after the measured one ships a file of a step-1 name: $(p=$plain awk '$1 != "shape" && $0 ~ ENVIRON["p"]' "$fake/job-files-runs")"
}

shape_prewarm_logs() {
  local k log rate
  for k; do
    log=prewarm-log-${k#prewarm-}.txt rate=prewarm-rate-${k#prewarm-}.json
    [ "$k" != shape ] || log=prewarm-log.txt rate=prewarm-rate.json
    grep -qxF "/work/steps/$k/$log: dispatch-5d9c: time=2026-12-22T10:00:01Z level=INFO msg=\"dispatch: prewarming meaning vector partitions\"" "$fake/graph-stall-logs" ||
      fail "the step $k's graph wait did not read the pods' prewarm lines streaming into its stall log $log while it ran: $(cat "$fake/graph-stall-logs" 2>/dev/null)"
    grep -qxF "/work/loadgen prewarm-rate -log /work/steps/$k/$log -out /work/steps/$k/$rate" "$fake/prewarm-runs" &&
      grep -qF 'msg="dispatch: prewarming meaning vector partitions"' "$fake/runner/work/steps/$k/$log" ||
      fail "the step $k has no $log of the pods' prewarm lines and loadgen prewarm-rate of it into $rate: $(grep prewarm-rate "$fake/prewarm-runs")"
  done
}

shape_prewarm_later_files() {
  local k=$1 sfx f own='fleet images layout stand-ins hub-store background-start background-end meaning-graphs bus-stream attribution-passes ci-lane'
  sfx=${k#prewarm-} sfx=${sfx//./\\.}
  grep -qxE "$k [^ ]+ judge-input-$sfx\.json meta-$sfx\.json summary-$sfx\.json prewarm-log-$sfx\.txt prewarm-rate-$sfx\.json graphs-warm-$sfx\.json $(for f in $own; do printf '%s ' "$f-$sfx\\.json"; done | sed 's/ $//')" "$fake/job-files-runs" ||
    fail "the later step $k's job-files does not ship its judge, prewarm and graph wait files and its own files under its id: $(cat "$fake/job-files-runs")"
}

shape_prewarm_step() {
  local k=$1 x=$2 st=$3
  grep -qE "^replay-mix-prewarm-$k .* -duration 1m " "$fake/runner-starts" || fail "no prewarm step $k of -duration 1m: $(grep '^replay-mix-' "$fake/runner-starts")"
  grep -qE -- "-wait -stall-log /work/steps/prewarm-$k/prewarm-log-$k.txt -stall-after 30m -timeout [1-9][0-9]*s $bound_flags -out /work/steps/prewarm-$k/graphs-warm-$k.json" "$fake/graph-runs" ||
    fail "the prewarm step $k did not wait for the graphs for the rest of its window: $(cat "$fake/graph-runs" 2>/dev/null)"
  grep -qxE "/work/loadgen prewarm-report -step /work/steps/prewarm-$k -name $k -restart-at [0-9T:.-]+Z -accepting-at [0-9T:.-]+Z -ready-at [0-9T:.-]+Z -walkable /work/steps/prewarm-$k/graphs-warm-$k.json -out /work/steps/prewarm-$k/prewarm-$k.json" "$fake/prewarm-runs" ||
    fail "no prewarm-report of step $k with -accepting-at and -walkable: $(grep prewarm-report "$fake/prewarm-runs")"
  grep -qxE "prewarm-$k [^ ]+ prewarm-$k.json prewarm-arm-$k.json graphs-warm-$k.json prewarm-log-$k.txt prewarm-rate-$k.json" "$fake/job-files-runs" ||
    fail "job-files did not ship prewarm-$k.json, its arm's record and graphs-warm-$k.json: $(cat "$fake/job-files-runs")"
  jq -e --arg k "$k" --argjson x "$x" --arg st "$st" '.step == $k and .kind == ($k | sub("-[0-9]+$"; ""))
    and .settings == (if $st == "-" then {} else $st | split(",") | map(split("=") | {(.[0]): .[1]}) | add end)
    and .ready_source == "first accepted connection" and (.requested_at | test("^[0-9]{4}-")) and .restart_at == .requested_at
    and (.accepting_at | test("^[0-9]{4}-")) and .restart_to_accepting_s > 5 and .restart_to_accepting_s < 60
    and (.returned_at | test("^[0-9]{4}-")) and (.ready_at | test("^[0-9]{4}-")) and .graphs_walkable_wait_s > 0 and .graphs_walkable_exit == $x' \
    "$fake/runner/work/steps/prewarm-$k/prewarm-arm-$k.json" >/dev/null ||
    fail "prewarm-arm-$k.json does not record the step, its kind and settings, the request, the tool's return, the ready time and the graph wait: $(cat "$fake/runner/work/steps/prewarm-$k/prewarm-arm-$k.json" 2>/dev/null)"
}

readonly prewarm_settings='DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3'

part_shape_prewarm_headroom() {

local run_dir at f r s k batch own='fleet images layout stand-ins hub-store background-start background-end meaning-graphs bus-stream attribution-passes ci-lane'
shape_prewarm_run "$tmp/root-shape" 1.2,1.5 ""
[ "$(grep -cF -- '/work/loadgen copy -check-visibility public -target cloudsql ' "$fake/kubectl.log")" = 4 ] ||
  fail "shape did not hold its clone to no private project once before its servers and once before each of its three replays: $(grep -F -- '-check-visibility' "$fake/kubectl.log")"
shape_prewarm_own "" "shape headroom-1.2 headroom-1.5" '["clone", "set"]' \
  '([.prewarm_steps[]?] == []) and ([.steps[].step] == ["graphs-warm-shape", "graphs-warm-headroom-1.2", "graphs-warm-headroom-1.5"])
  and .prewarm_rate_exit == {shape: 0, "headroom-1.2": 0, "headroom-1.5": 0}'
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on DISPATCH_ARMS_NOTE=a=b')" \
  "serves=$(kline 'scale deployment dispatch --replicas 1')"
jq -e '.dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on", DISPATCH_ARMS_NOTE: "a=b"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the run's --dispatch-env: $(jq -c .dispatch_env "$run_dir/state.json")"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the clone by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
in_order "reuse=$(kline 'copy -check-complete')" "settings=$(kline 'from pg_settings')" "replay=$(kline 'run -source mix')"
! grep -q 'variant' "$fake/pod-calls" "$fake/job-files-runs" || fail "shape ran or shipped a variant"
jq -e '.tier == "db-custom-N4-48-393216"' "$fake/runner/work/steps/shape/instance.json" >/dev/null ||
  fail "the shape step's instance.json is not the set's answer: $(cat "$fake/runner/work/steps/shape/instance.json" 2>/dev/null)"
grep -qE '^replay-mix-shape .* -duration 15m -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done ' "$fake/runner-starts" ||
  fail "the measured replay has no bounded warm-up end file: $(grep '^replay-mix-' "$fake/runner-starts")"
grep -qF -- '-hot-set-relations /work/steps/shape/hot-set-relations.txt' "$fake/runner-starts" || fail "pg-statements was given no -hot-set-relations"
grep -qF -- 'set env deployment/dispatch DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_ROUTE_DELAY=GET /api/v1/search=2s' "$fake/kubectl.log" ||
  fail "shape did not hand --fault-delay to replay-mix: $(grep -F 'set env' "$fake/kubectl.log")"
grep -qF -- "/work/loadgen graph-walkable -pg-file \"\$f\" -wait -interval 5s -stall-log /work/steps/shape/prewarm-log.txt -stall-after 30m -deadline $deadline $bound_flags -out /work/steps/shape/graphs-warm.json" "$fake/graph-runs" ||
  fail "the measured step's graph wait is not loadgen graph-walkable -wait -interval 5s with the step's prewarm-log.txt as -stall-log, -stall-after 30m, the dump's snapshot plus 24 hours ($deadline) as -deadline and each --graph-bound, quoted: $(cat "$fake/graph-runs" 2>/dev/null)"
grep -qF -- '-graph-kinds /work/steps/shape/graph-kinds.json' "$fake/graph-runs" &&
  grep -qF -- '-graph-kinds /work/steps/shape/graph-kinds.json' "$fake/runner-starts" &&
  cmp "$graph_kinds" "$fake/runner/work/steps/shape/graph-kinds.json" ||
  fail "the graph wait or pg-statements lost the server's kind record"
grep -qxF DSN_DBNAME=dispatch "$fake/graph-runs" || fail "graph-walkable did not run on the clone's dispatch"
in_order "hooks=$(kline 'DISPATCH_TEST_ROUTE_DELAY')" "graphs-warm=$(kline '-out /work/steps/shape/graphs-warm.json')" \
  "neighbour-start=$(kline 'neighbour-drive -dsn-file')" "pg-statements=$(kline 'pg-statements -step /work/steps/shape ')" \
  "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
awk '/job-files -step/ && /graphs-warm.json/ { found = 1 } END { exit !found }' "$fake/kubectl.log" || fail "the step's job-files does not ship graphs-warm.json"
shape_prewarm_logs shape headroom-1.2 headroom-1.5
in_order "graphs-warm=$(kline '-out /work/steps/shape/graphs-warm.json')" "prewarm-rate=$(kline 'prewarm-rate -log /work/steps/shape/prewarm-log.txt')" \
  "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
grep -qxE "shape [^ ]+ judge-input\.json meta\.json summary\.json prewarm-log\.txt prewarm-rate\.json graphs-warm\.json $(for f in $own; do printf '%s ' "$f\\.json"; done | sed 's/ $//')" "$fake/job-files-runs" ||
  fail "the measured step's job-files does not ship judge-input.json, meta.json, summary.json, prewarm-log.txt, prewarm-rate.json, graphs-warm.json and its own files under their names: $(cat "$fake/job-files-runs")"
shape_prewarm_later_files headroom-1.2
cmp -s "$hot" "$fake/runner/work/steps/shape/hot-set-relations.txt" || fail "the hot set's relations were not staged in the runner"
grep -qE "^neighbour-shape /work/loadgen neighbour-drive -dsn-file /work/secrets/neighbour-shape\.[0-9a-f]+/pg-url -profile /work/steps/shape/neighbour-profile.json -start-minute 39 -minutes 15 -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done -full-minute -duration 8280s -conns 64 -out /work/steps/shape/neighbour.json$" "$fake/runner-starts" ||
  fail "shape did not select neighbour minutes 39 through 53 for the 15-minute window, with its warm-up, the full minute it opens on and 2 min after it: $(grep '^neighbour-' "$fake/runner-starts")"
grep -qE "^replay-mix-shape .* -warmup-from $(<"$fake/driving-from") " "$fake/runner-starts" ||
  fail "the replay's warm-up does not count from the neighbour load's $(<"$fake/driving-from"): $(grep '^replay-mix-shape' "$fake/runner-starts")"
cmp -s "$nprofile" "$fake/runner/work/steps/shape/neighbour-profile.json" || fail "the neighbour profile was not staged in the runner"
in_order "neighbour-start=$(kline 'neighbour-drive -dsn-file')" "driving=$(kline 'grep -qF neighbour-drive: driving')" \
  "pg-statements=$(kline 'pg-statements -step /work/steps/shape ')" "replay=$(kline 'run -source mix -allow-foreign -name shape ')" \
  "neighbour-stop=$(awk '/kill -TERM/ && /neighbour-shape/ { print NR; exit }' "$fake/kubectl.log")" \
  "job-files=$(awk '/job-files -step/ && /neighbour.json/ { print NR; exit }' "$fake/kubectl.log")"
at=$(grep -n '^replay-mix-shape ' "$fake/runner-starts" | cut -d: -f1)
for k in "1.2 12 1.2" "1.5 15 1.5"; do
  read -r f r s <<<"$k"
  grep -qE "^replay-mix-headroom-$f .* -rate-multiple $r -session-multiple $s -duration 1m " "$fake/runner-starts" ||
    fail "no headroom step $f at -rate-multiple $r and -session-multiple $s for -duration 1m: $(grep '^replay-mix-' "$fake/runner-starts")"
  in_order "before=$at" "headroom-$f=$(grep -n "^replay-mix-headroom-$f " "$fake/runner-starts" | cut -d: -f1)"
  at=$(grep -n "^replay-mix-headroom-$f " "$fake/runner-starts" | cut -d: -f1)
  grep -qF -- "/work/loadgen graph-walkable -pg-file \"\$f\" -wait -interval 5s -stall-log /work/steps/headroom-$f/prewarm-log-headroom-$f.txt -stall-after 30m $bound_flags -out /work/steps/headroom-$f/graphs-warm-headroom-$f.json" "$fake/graph-runs" ||
    fail "the headroom step $f did not wait for the graphs on its stall log with no -deadline: $(cat "$fake/graph-runs" 2>/dev/null)"
  in_order "graphs-warm=$(kline "-out /work/steps/headroom-$f/graphs-warm-headroom-$f.json")" "replay=$(kline "run -source mix -allow-foreign -name headroom-$f ")"
done
{ grep -qE "^shape [^ ]+ verbs.json shape.json run.json related-checks.json$" "$fake/job-files-runs" && grep -qE "^shape [^ ]+ server-speed.json round-trip-after.json network-limit.json$" "$fake/job-files-runs"; } ||
  fail "job-files did not ship verbs.json, shape.json, run.json and related-checks.json, and then server-speed.json, round-trip-after.json and network-limit.json: $(cat "$fake/job-files-runs")"
grep -qF 'the instance sent this pod at most 32 Gbit/s on 32 connections' "$tmp/out" || fail "shape does not say the most its instance sent: $(grep -i 'network' "$tmp/out")"
in_order "replay=$(kline 'run -source mix -allow-foreign -name headroom-1.5 ')" "records=$(awk '/job-files -step/ && /related-checks.json/ { print NR; exit }' "$fake/kubectl.log")" "network=$(kline 'loadgen server-network -dsn-file')" \
  "job-files=$(awk '/job-files -step/ && /network-limit.json/ { print NR; exit }' "$fake/kubectl.log")" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
jq -e '.columns == ["id", "created_at", "project_key", "outcome", "cross_project_ms", "cross_project_dropped", "cross_project_drop_reason"]
  and [.rows[][0]] == ["5f0c-in-1", "5f0c-in-2"] and .rows[0] == ["5f0c-in-1", "2026-10-28T10:00:00+00:00", "LGA", "none", null, true, "slot_wait"]' \
  "$fake/runner/work/steps/shape/related-checks.json" >/dev/null ||
  fail "related-checks.json does not hold every column of the related checks created in the measured window, and those alone: $(cat "$fake/runner/work/steps/shape/related-checks.json" 2>/dev/null)"
in_order "related-checks=$(kline 'from related_checks r where')" "job-files=$(awk '/job-files -step/ && /related-checks.json/ { print NR; exit }' "$fake/kubectl.log")" \
  "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
jq -e --arg snap "$(jq -r .source.snapshot_time "$reuse")" --arg c "$prep" '.dump_snapshot == $snap and .copy == $c and .wave == 1 and .kind == "first"
  and (.replay_start | test("^[0-9]{4}-"))' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "run.json does not record the dump's snapshot, the copy, the wave, the kind and the measured replay's start: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
jq -e --slurpfile c "$reuse" '.void_step == null
  and .hub_claim.basis == "every_byte_sent" and .hub_claim.claim_gi >= 20 and .hub_claim.write_bytes_per_second == 364140 and .hub_claim.rate_multiple == 10
  and .hub_claim.warmup_seconds == 1800 and .hub_claim.window_seconds > 120 and .hub_claim.past_60_size_seconds == null and .hub_claim.bytes > 0
  and .pause == null and .track_io_flag == {read: "on", set: false, after: "on"}
  and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on", DISPATCH_ARMS_NOTE: "a=b"}
  and .graph_bound == ["ask_part>10000", "comment_block>10000", "document_block>10000", "issue>=5100", "message_block>10000"] and (has("graph_start_bound") | not)
  and .neighbour_conns == 64 and .merges_per_day == null and .github_fake == null and .schedule == null and .settings.track_io_timing == "on" and (.settings.show_all_sha256 | test("^[0-9a-f]{64}$"))
  and .warmup.end_file == "/work/steps/shape/warmup-done" and .warmup.min_s == 1800 and .warmup.max_s == 7200
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and .late == false
  and .copy_build_started_at == $c[0].source.build_started_at and .copy_ready_at == $c[0].ready_at and .start_by == null and .run_started_at == .warmup.replay.start' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the --dispatch-env, each --graph-bound, the neighbour connections, the settings, the warm-up, each graph wait's times, no void or late step, the search p95, the copy's build start and ready time as its copy.json gives them and the run's start from the replay's warm-up: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
cmp -s "$reuse" "$fake/runner/work/copy/copy.json" ||
  fail "the run changed its copy's copy.json: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null), given $(cat "$reuse")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$fake/prewarm-runs" "$fake/graph-runs" "$fake/runner-starts" "$run_dir" ||
  fail "the clone's password is on a command line or in a recorded file"
batch=$(grep -n '^shape [^ ]* judge-input\.json ' "$fake/job-files-runs" | cut -d: -f1)
[ -n "$batch" ] && sed -n "$((batch + 1))p" "$fake/job-files-runs" | grep -qxE 'shape [^ ]+ run-measured\.json' &&
  cmp -s "$fake/runner/work/steps/shape/run-measured.json" "$fake/runner/work/steps/shape/run.json" ||
  fail "run.json did not go to the Job's log as run-measured.json right after the measured step's files: $(cat "$fake/job-files-runs")"
pass "shape sets each --dispatch-env on Dispatch before it serves, clones the prepared instance, sets its shape, brings the copy up on it, starts the prepared copy, reads the database's settings, waits before the measured and each headroom step's window until loadgen graph-walkable finds the meaning graphs walkable (the pods' prewarm lines streaming into the step's stall log, -stall-after 30m, for the measured step alone -deadline the dump's snapshot plus 24 hours, each --graph-bound quoted), replays at its warm-up with the hot set and pg-statements -meaning-graphs beside the neighbour load from minute 39, runs each headroom step after the measured one in order at its factor of both multiples, ships each step's files under its own names, run.json as run-measured.json right after the measured step's files, the related checks of the measured window, verbs.json and shape.json, and deletes the clone after down; without --hub-claim-bytes shape.json records every byte sent as the claims' basis"
}

part_shape_prewarm_order() {

local run_dir
shape_prewarm_run "$tmp/root-shape" 1.5 restart
shape_prewarm_own "
restart $inst" "shape headroom-1.5 prewarm-restart" '["clone", "set", "restart"]' \
  '.prewarm == ["restart"] and .search_request_line_p95_s == 0.8 and .prewarm_skipped == false and ([.prewarm_steps[] | {step, kind, settings}] == [{step: "prewarm-restart", kind: "restart", settings: {}}])
  and all(.prewarm_steps[]; (.restart_at | test("^[0-9]{4}-")) and (.accepting_at | test("^[0-9]{4}-")) and .restart_to_accepting_s > 5)
  and ([.steps[].step] == ["graphs-warm-shape", "graphs-warm-headroom-1.5"]) and .prewarm_rate_exit == {shape: 0, "headroom-1.5": 0, "prewarm-restart": 0}'
! grep -q '/work/steps/prewarm-[a-z]*/graphs-warm.json' "$fake/graph-runs" || fail "a prewarm step waited for the graphs before its replay"
shape_prewarm_logs headroom-1.5 prewarm-restart
shape_prewarm_step restart 0 -
in_order "headroom=$(grep -n '^replay-mix-headroom-1.5 ' "$fake/runner-starts" | cut -d: -f1)" "prewarm=$(grep -n '^replay-mix-prewarm-restart ' "$fake/runner-starts" | cut -d: -f1)"
pass "a headroom step runs before the prewarm steps; a prewarm restart step (no settings) replays for --prewarm-duration with the tool's restart at its offset, waits for the graphs for the rest of its window, reports from its restart's request, accepting and ready times, and ships its report, its arm's record and its graph wait's and prewarm files under its id"
}

part_shape_prewarm_restarts() {

local run_dir set_at
FAKE_SEARCH_P95=1.6 shape_prewarm_run "$tmp/root-shape" "" "restart,restart:$prewarm_settings" --prewarm-past-search-limit
shape_prewarm_own "
restart $inst
restart $inst" "shape prewarm-restart prewarm-restart-2" '["clone", "set", "restart", "restart"]' \
  '.prewarm == ["restart", "restart:DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3"] and .search_request_line_p95_s == 1.6 and .prewarm_skipped == false
  and ([.prewarm_steps[] | {step, kind, settings}] == [{step: "prewarm-restart", kind: "restart", settings: {}},
    {step: "prewarm-restart-2", kind: "restart", settings: {DISPATCH_MEANING_VECTOR_ARMS: "off", DISPATCH_MEANING_PREWARM_SESSIONS: "3"}}])
  and all(.prewarm_steps[]; (.restart_at | test("^[0-9]{4}-")) and (.accepting_at | test("^[0-9]{4}-")) and .restart_to_accepting_s > 5)
  and ([.steps[].step] == ["graphs-warm-shape"]) and .prewarm_rate_exit == {shape: 0, "prewarm-restart": 0, "prewarm-restart-2": 0}'
! grep -q '/work/steps/prewarm-[a-z]*/graphs-warm.json' "$fake/graph-runs" || fail "a prewarm step waited for the graphs before its replay"
shape_prewarm_logs prewarm-restart prewarm-restart-2
shape_prewarm_step restart 0 -
shape_prewarm_step restart-2 0 "$prewarm_settings"
shape_prewarm_later_files prewarm-restart-2
set_at=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=off DISPATCH_MEANING_PREWARM_SESSIONS=3' || true)
[ -n "$set_at" ] ||
  fail "prewarm-restart-2 did not set both its settings in one set env on Dispatch: $(grep -F 'set env deployment/dispatch' "$fake/kubectl.log")"
in_order "setting=$set_at" \
  "roll=$(awk -v a="$set_at" 'NR > a && index($0, "scale deployment dispatch --replicas 1") { print NR; exit }' "$fake/kubectl.log")" \
  "restart=$(awk -v i="$inst" '$2 == "restart" && $3 == i { if (++n == 2) print $1 }' "$fake/scratch-sql-calls")" \
  "ready=$(awk -v a="$set_at" 'NR > a && index($0, "# prewarm-ready") { print NR; exit }' "$fake/kubectl.log")" \
  "graphs-warm=$(kline '-out /work/steps/prewarm-restart-2/graphs-warm-restart-2.json')"
! awk -v a="$set_at" -v b="$(kline '-out /work/steps/prewarm-restart-2/graphs-warm-restart-2.json')" \
  'NR > a && NR < b && (index($0, "DISPATCH_MEANING_VECTOR_ARMS=on") || index($0, "DISPATCH_MEANING_PREWARM_SESSIONS-")) { found = 1 } END { exit !found }' "$fake/kubectl.log" ||
  fail "a roll of the prewarm-restart-2 step set the run's DISPATCH_MEANING_VECTOR_ARMS=on over the step's setting or unset its DISPATCH_MEANING_PREWARM_SESSIONS"
pass "a second restart step takes the id restart-2 and its settings (restart:NAME=VALUE), set in one set env on Dispatch before the roll that precedes its restart and kept over the run's --dispatch-env by every roll until its graph wait, with its own report, arm record and files under its id"

}

part_shape_image_restarts() {
  local line
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-image-restarts
jq '.image_migrated = true' "$reuse" >"$reuse.tmp" && mv "$reuse.tmp" "$reuse"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours \
  --prewarm restart --prewarm-duration 1m --prewarm-at 30s
((RC == 0)) || fail "an image-migrated shape failed: $(cat "$tmp/out")"
while IFS= read -r line; do
  [[ " $line " == *' -copy-meta /work/copy/copy.json '* ]] ||
    fail "an image-migrated shape's graph wait lost the reused copy record: $line"
done < <(grep -F '/work/loadgen graph-walkable ' "$fake/graph-runs")
grep -qF -- ' -image-migrated -timeout ' "$fake/runner-starts" ||
  fail "an image-migrated shape lost its schema-aware seed finish"
pass "the measured and restarted graph waits read image mode from the reused copy record"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-image-unmeasured
FAKE_GRAPH_UNMEASURED=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 0)) && grep -qF 'no replay ran and no graph is recorded warm' "$tmp/out" ||
  fail "an image copy without residency did not finish as unmeasured: $(cat "$tmp/out")"
! grep -qF 'run -source mix' "$fake/runner-starts" ||
  fail "an image copy without residency started a measured replay"
grep -qF '"gave_up": "unmeasured"' "$fake/runner/work/steps/shape/graphs-warm.json" ||
  fail "the unmeasured graph record was lost"
}

part_shape_prewarm_stop() {

local run_dir set_at
shape_prewarm_run "$tmp/root-shape" "" "restart:$prewarm_settings,stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank"
shape_prewarm_own "
restart $inst
stop $inst
start $inst" "shape prewarm-restart prewarm-stop" '["clone", "set", "restart", "stop", "start"]' \
  '.prewarm == ["restart:DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3", "stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank"] and .prewarm_skipped == false
  and ([.prewarm_steps[] | {step, kind, settings}] == [{step: "prewarm-restart", kind: "restart", settings: {DISPATCH_MEANING_VECTOR_ARMS: "off", DISPATCH_MEANING_PREWARM_SESSIONS: "3"}},
    {step: "prewarm-stop", kind: "stop", settings: {DISPATCH_MEANING_PREWARM_SCOPE: "rerank"}}])
  and all(.prewarm_steps[]; (.restart_at | test("^[0-9]{4}-")) and (.accepting_at | test("^[0-9]{4}-")) and .restart_to_accepting_s > 5)
  and ([.steps[].step] == ["graphs-warm-shape"]) and .prewarm_rate_exit == {shape: 0, "prewarm-restart": 0, "prewarm-stop": 0}'
! grep -q '/work/steps/prewarm-[a-z]*/graphs-warm.json' "$fake/graph-runs" || fail "a prewarm step waited for the graphs before its replay"
shape_prewarm_logs prewarm-restart prewarm-stop
shape_prewarm_step stop 1 DISPATCH_MEANING_PREWARM_SCOPE=rerank
in_order "stop=$(awk -v i="$inst" '$2 == "stop" && $3 == i { print $1 }' "$fake/scratch-sql-calls")" \
  "start=$(awk -v i="$inst" '$2 == "start" && $3 == i { print $1 }' "$fake/scratch-sql-calls")" \
  "ready=$(kline '# prewarm-ready' last)" "graphs-warm=$(kline '-out /work/steps/prewarm-stop/graphs-warm-stop.json')" \
  "report=$(kline 'prewarm-report -step /work/steps/prewarm-stop ')"
set_at=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=off DISPATCH_MEANING_PREWARM_SESSIONS=3' || true)
[ -n "$set_at" ] ||
  fail "the step with settings did not set both its settings in one set env on Dispatch: $(grep -F 'set env deployment/dispatch' "$fake/kubectl.log")"
in_order "setting=$set_at" \
  "roll=$(awk -v a="$set_at" 'NR > a && index($0, "scale deployment dispatch --replicas 1") { print NR; exit }' "$fake/kubectl.log")" \
  "restart=$(awk -v i="$inst" '$2 == "restart" && $3 == i { if (++n == 1) print $1 }' "$fake/scratch-sql-calls")" \
  "ready=$(awk -v a="$set_at" 'NR > a && index($0, "# prewarm-ready") { print NR; exit }' "$fake/kubectl.log")" \
  "graphs-warm=$(kline '-out /work/steps/prewarm-restart/graphs-warm-restart.json')" \
  "restore=$(awk '/set env deployment\/dispatch DISPATCH_MEANING_VECTOR_ARMS=on DISPATCH_MEANING_PREWARM_SESSIONS- DISPATCH_MEANING_PREWARM_SCOPE=rerank$/ { n = NR } END { print n }' "$fake/kubectl.log")" \
  "stop-replay=$(kline 'run -source mix -allow-foreign -name prewarm-stop ')"
pass "a stop step may carry server settings (stop:NAME=VALUE): after a step with settings it restores the run's --dispatch-env value of each, or unsets it (DISPATCH_MEANING_PREWARM_SESSIONS-), with its own setting in one set env before its replay; its tool stop and start come before its ready time, its graph wait (an exit 1 recorded) and its report, and it ships its files under its id"
}

readonly production_settings=(DISPATCH_MEANING_GRAPH_BUILD_MEMORY DISPATCH_MEANING_GRAPH_BUILD_CPUS DISPATCH_MEANING_GRAPH_BUILD_WORKERS
  DISPATCH_INDEX_UPKEEP_TABLES DISPATCH_DATABASE_GAUGE DISPATCH_MEANING_PREWARM_SCOPE DISPATCH_MEANING_PREWARM_SESSIONS)
readonly production_flags=(--production-env DISPATCH_MEANING_GRAPH_BUILD_MEMORY=96GB --production-env DISPATCH_MEANING_GRAPH_BUILD_CPUS=6
  --production-env DISPATCH_MEANING_GRAPH_BUILD_WORKERS=0 --production-env 'DISPATCH_INDEX_UPKEEP_TABLES=public.meaning_vectors_p_*'
  --production-env DISPATCH_MEANING_PREWARM_SCOPE=graphs --production-env DISPATCH_MEANING_PREWARM_SESSIONS=3 --database-gauge-project example-project)

part_shape_production_env() {

local run_dir first serves gauge pair want f
export FAKE_BUILD_SETTINGS="${production_settings[*]}"
shape_prewarm_run "$tmp/root-shape-production" "" restart:DISPATCH_MEANING_PREWARM_SESSIONS=3 "${production_flags[@]}"
gauge=example-project:us-west1:$inst
want=$(jq -cn --arg g "$gauge" '{DISPATCH_MEANING_GRAPH_BUILD_MEMORY: "96GB", DISPATCH_MEANING_GRAPH_BUILD_CPUS: "6", DISPATCH_MEANING_GRAPH_BUILD_WORKERS: "0",
  DISPATCH_INDEX_UPKEEP_TABLES: "public.meaning_vectors_p_*", DISPATCH_MEANING_PREWARM_SCOPE: "graphs", DISPATCH_MEANING_PREWARM_SESSIONS: "3", DISPATCH_DATABASE_GAUGE: $g}')
first=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on DISPATCH_ARMS_NOTE=a=b ')
serves=$(kline 'scale deployment dispatch --replicas 1')
in_order "first-start=$first" "serves=$serves"
while IFS= read -r pair; do
  sed -n "${first}p" "$fake/kubectl.log" | tr ' ' '\n' | grep -qxF -- "$pair" ||
    fail "the servers' first start does not carry $pair: $(sed -n "${first}p" "$fake/kubectl.log")"
done < <(jq -r 'to_entries[] | "\(.key)=\(.value)"' <<<"$want")
for f in "$run_dir/state.json" "$fake/runner/work/steps/shape/shape.json"; do
  jq -e --argjson w "$want" '(.production_env | map_values(.value)) == $w and all(.production_env[]; .set == true)
    and (.dispatch_env | del(.DISPATCH_MEANING_VECTOR_ARMS, .DISPATCH_ARMS_NOTE)) == $w' "$f" >/dev/null ||
    fail "$f does not record each of production's settings with its value as set, and among the run's settings: $(jq -c '{production_env, dispatch_env}' "$f" 2>/dev/null)"
done
[ -n "$(kline 'set env deployment/dispatch DISPATCH_MEANING_PREWARM_SESSIONS=3')" ] ||
  fail "the restart step did not carry DISPATCH_MEANING_PREWARM_SESSIONS=3: $(grep -F 'set env deployment/dispatch' "$fake/kubectl.log")"
grep -qF "$run_dir/steps/shape/final-metrics-" "$fake/upkeep-runs" 2>/dev/null ||
  fail "loadgen upkeep-lines did not read the Dispatch pods' logs of the run's steps: $(cat "$fake/upkeep-runs" 2>/dev/null)"
jq -e '.index_upkeep | .in_build == true and .tables_set == true and .gauge_set == true and .rebuilder_started == true and .logs > 0
  and (has("gauge_not_set") | not)' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not carry upkeep-lines' summary of the index upkeep, in the build, its tables and gauge set: $(jq -c .index_upkeep "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "shape sets each --production-env and the clone's DISPATCH_DATABASE_GAUGE (--database-gauge-project, the clone's region and name) on Dispatch before its first start, where the build's envoy-dispatch settings lists the setting, records each in state.json and shape.json (production_env) with its value and whether it was set, and keeps them for each restart; shape.json carries loadgen upkeep-lines' summary of the index upkeep from the pods' logs of every step, with whether its tables and gauge were set"
}

part_shape_production_env_unlisted() {

local run_dir name
export FAKE_BUILD_SETTINGS="DISPATCH_MEANING_GRAPH_BUILD_MEMORY DISPATCH_MEANING_GRAPH_BUILD_CPUS DISPATCH_MEANING_GRAPH_BUILD_WORKERS DISPATCH_INDEX_UPKEEP_TABLES DISPATCH_MEANING_PREWARM_SCOPE"
shape_prewarm_run "$tmp/root-shape-production-unlisted" "" restart:DISPATCH_MEANING_PREWARM_SESSIONS=3 "${production_flags[@]}"
unset FAKE_BUILD_SETTINGS
! grep -E 'DISPATCH_DATABASE_GAUGE|DISPATCH_MEANING_PREWARM_SESSIONS' "$fake/kubectl.log" | grep -q . ||
  fail "a build that lists neither DISPATCH_DATABASE_GAUGE nor DISPATCH_MEANING_PREWARM_SESSIONS was given one: $(grep -E 'DISPATCH_DATABASE_GAUGE|DISPATCH_MEANING_PREWARM_SESSIONS' "$fake/kubectl.log")"
[ -n "$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on DISPATCH_ARMS_NOTE=a=b DISPATCH_MEANING_GRAPH_BUILD_MEMORY=96GB')" ] ||
  fail "the servers' first start does not carry the settings the build lists: $(grep -F 'set env deployment/dispatch' "$fake/kubectl.log")"
for name in DISPATCH_DATABASE_GAUGE DISPATCH_MEANING_PREWARM_SESSIONS; do
  jq -e --arg n "$name" '.production_env[$n].set == false and (.production_env[$n].why | test("lists no " + $n + " among the [0-9]+ settings of its envoy-dispatch settings"))
    and (.dispatch_env | has($n) | not) and .production_env.DISPATCH_MEANING_PREWARM_SCOPE == {value: "graphs", set: true}
    and ([.prewarm_steps[].settings] == [{}])' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
    fail "shape.json does not record $name as not set and why, nor the restart without it: $(jq -c '{production_env, dispatch_env, prewarm_steps}' "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
  grep -qF "lists no $name among" "$tmp/out" || fail "the run's log does not say $name is not set and why: $(cat "$tmp/out")"
done
jq -e '.index_upkeep | .in_build == true and .gauge_set == false and (.gauge_not_set | test("lists no DISPATCH_DATABASE_GAUGE"))' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not say the run set no DISPATCH_DATABASE_GAUGE and why: $(jq -c .index_upkeep "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "at a build that does not list a --production-env setting, shape sets it on no start, a restart step's included, records it in shape.json as not set and why, and says why in its log; the index upkeep's summary says the run set no gauge"
}

part_shape_production_env_no_upkeep() {

local run_dir
export FAKE_BUILD_SETTINGS=""
shape_prewarm_run "$tmp/root-shape-production-no-upkeep" "" restart "${production_flags[@]}"
unset FAKE_BUILD_SETTINGS
[ ! -s "$fake/upkeep-runs" ] || fail "upkeep-lines ran on a build with no index upkeep: $(cat "$fake/upkeep-runs")"
jq -e '.index_upkeep == {in_build: false, why: "the build lists no DISPATCH_INDEX_UPKEEP_TABLES among its envoy-dispatch settings, so none of its processes keeps an index up"}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record that the build has no index upkeep: $(jq -c .index_upkeep "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "at a build with no index upkeep, shape.json records that the build has none, and loadgen upkeep-lines reads no log"
}

shape_neighbour_minutes() {
  local start=$1 duration=$2 minutes=$3 seconds=$4 flags=()
  shape_setup
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-neighbour-$start
  [ "$start" = 0 ] || flags=(--neighbour-start-minute "$start")
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#2m/$duration}" --neighbour-profile "$nprofile" \
    "${flags[@]}"
  ((RC == 0)) || fail "shape with neighbour start $start and duration $duration exited $RC: $(cat "$tmp/out")"
  grep -qE "^neighbour-shape .* -start-minute $start -minutes $minutes -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done -full-minute -duration ${seconds}s -conns 64 " "$fake/runner-starts" ||
    fail "shape did not select neighbour start $start and $minutes minutes: $(grep '^neighbour-' "$fake/runner-starts")"
  sql_proxy_direct "Dispatch of a run given no Auth Proxy" "$(sql_proxy_pod Deployment dispatch "$fake/applied.yaml")"
  sql_proxy_direct "the driving pod of a run given no Auth Proxy" "$(sql_proxy_pod Job runner "$fake/created.yaml")"
  ! grep -qF -- '-proxy-address' "$fake/guard-runs" && jq -e 'has("sql_proxy") and .sql_proxy == null' "$fake/runner/work/steps/shape/shape.json" "$fake/runner/work/steps/shape/run-measured.json" >/dev/null ||
    fail "a run given no Auth Proxy proves one, or shape.json or run-measured.json does not record that it had none: $(jq -c .sql_proxy "$fake/runner/work/steps/shape/shape.json")"
}

part_shape_neighbour_minutes() {

shape_neighbour_minutes 59 1m 1 7440
pass "shape replays beside the neighbour load (a shared run) from --neighbour-start-minute for the window's minutes after its warm-up: a 1-minute window from minute 59"
}

part_shape_neighbour_hour() {

shape_neighbour_minutes 0 1h 60 10980
pass "shape replays beside the neighbour load (a shared run) from minute 0 without --neighbour-start-minute for the window's minutes after its warm-up: a whole hour"
}

part_shape_schedule() {

local sched_path=/work/steps/shape/schedule/${replay_schedule_file##*/} measured headroom
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-schedule-refusals
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#2m/15m}" --neighbour-profile "$nprofile" \
  --schedule "$replay_schedule_file" --schedule-start-minute 39
((RC == 1)) && grep -qF -- "--neighbour-start-minute 0 differs from --schedule-start-minute 39" "$tmp/out" && [ -z "$(scratch_verbs)" ] ||
  fail "shape with a neighbour start minute other than the schedule's did not stop before its clone, naming both: exit $RC: $(cat "$tmp/out"), verbs $(scratch_verbs)"
reset_fake
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#2m/15m}" --drop-neighbours \
  --schedule "$replay_schedule_file" --schedule-start-minute 50
((RC == 1)) && grep -qF -- "--duration '15m' from --schedule-start-minute 50 crosses the end of --schedule" "$tmp/out" && [ -z "$(scratch_verbs)" ] ||
  fail "shape whose scheduled window crosses the hour did not stop before its clone, naming it: exit $RC: $(cat "$tmp/out"), verbs $(scratch_verbs)"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-schedule
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#2m/15m}" --neighbour-profile "$nprofile" --neighbour-start-minute 39 \
  --schedule "$replay_schedule_file" --schedule-start-minute 39 --headroom 1.2 --headroom-duration 1m
((RC == 0)) || fail "scheduled shape exited $RC: $(cat "$tmp/out")"
measured=$(grep '^replay-mix-shape ' "$fake/runner-starts") || fail "the scheduled shape's measured replay never started"
headroom=$(grep '^replay-mix-headroom-1.2 ' "$fake/runner-starts") || fail "the scheduled shape's headroom step never started"
[[ $measured == *" -schedule $sched_path -schedule-start-minute 39 "* ]] ||
  fail "the measured replay does not run the schedule from minute 39: $measured"
[[ $headroom != *" -schedule "* ]] || fail "the headroom step ran the schedule, not the hour's mean rate: $headroom"
grep -qE "^neighbour-shape .* -start-minute 39 -minutes 15 " "$fake/runner-starts" ||
  fail "the neighbour load did not start at minute 39 for 15 minutes: $(grep '^neighbour-' "$fake/runner-starts")"
jq -e --arg f "${replay_schedule_file##*/}" '.schedule == {file: $f, start_minute: 39, steps: ["shape"]}' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not name the schedule and its one scheduled step, the measured one: $(jq -c .schedule "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "shape refuses before its clone a neighbour start minute other than the schedule's and a scheduled window past the hour's end; a scheduled shape runs the schedule in its measured step alone, from its start minute, with the neighbour load from the same minute, its headroom step at the hour's mean rate, and shape.json names the schedule and that step"
}

part_shape_past_60_yield() {

local run_dir
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-past-60
local p60=(--prewarm restart,stop --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m
  --prewarm-scope-bytes 10000000000 --drop-neighbours) p60_start
FAKE_GRAPH_HOLD=prewarm-restart FAKE_YIELD_AT_CURRENT=prewarm-restart run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" "${p60[@]}"
((RC == 0)) || fail "shape with a step past 60 minutes exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(paste -sd' ' "$fake/steps-current")" = "shape prewarm-restart" ] ||
  fail "a step ran after the step past 60 minutes ended at its yield, or a step did not write /work/steps/current: $(cat "$fake/steps-current")"
grep -qF "each hub claim is" "$tmp/out" && grep -qF "its window of 1800 + 9360 s" "$tmp/out" ||
  fail "the hub's claims are not sized for the step past 60 minutes' --prewarm-past-60-size (90 min more of the longest warm-up, 2 min, 2 prewarm steps of 30 min and 1 min, 2 min more): $(grep -F 'each hub claim is' "$tmp/out")"
p60_start=$(grep '^replay-mix-prewarm-restart ' "$fake/runner-starts")
[[ $p60_start =~ \ -duration\ ([0-9]+)s\ -window-end-file\ /work/steps/prewarm-restart/window-end\ -warmup\ 30m\  ]] &&
  ((BASH_REMATCH[1] > 17000 && BASH_REMATCH[1] <= 18000)) ||
  fail "the step past 60 minutes' loadgen run does not run its window up to the instance's life (6 h less 30 min and the 30-min warm-up), ended at its window-end file: $p60_start"
! grep -q '^replay-mix-prewarm-stop ' "$fake/runner-starts" || fail "the stop step ran after the step past 60 minutes ended at its yield: $(grep '^replay-mix-prewarm-' "$fake/runner-starts")"
grep -qF -- "-wait -stall-log /work/steps/prewarm-restart/prewarm-log-restart.txt -stall-after 30m $bound_flags -out /work/steps/prewarm-restart/graphs-warm-restart.json" "$fake/runner-starts" &&
  grep -qx 'graphs-warm-prewarm-restart' "$fake/runner-stops" ||
  fail "the step past 60 minutes did not run its graph wait as a runner job bound by its stall alone, stopped at the step's end: $(grep -A3 '^graphs-warm-' "$fake/runner-starts")"
[ -e "$fake/runner/work/steps/prewarm-restart/window-end" ] && jq -e '.window.ended_by == "file"' "$run_dir/steps/prewarm-restart/summary.json" >/dev/null ||
  fail "the step past 60 minutes' window did not end at its window-end file: $(jq -c .window "$run_dir/steps/prewarm-restart/summary.json" 2>/dev/null)"
jq -e '.ended == "yield" and .bytes_read == 4000000000 and .bytes_left == 6000000000 and .projected_end == ((.at | fromdateiso8601) + 3000 | todateiso8601)' \
  "$fake/runner/work/steps/prewarm-restart/prewarm-end-restart.json" >/dev/null && jq -e '.graphs_walkable_exit == 1' "$fake/runner/work/steps/prewarm-restart/prewarm-arm-restart.json" >/dev/null ||
  fail "prewarm-end-restart.json does not record the yield, the bytes read and left of the scope and the projected end: $(cat "$fake/runner/work/steps/prewarm-restart/prewarm-end-restart.json" 2>/dev/null)"
grep -qxE '/work/loadgen prewarm-report -step /work/steps/prewarm-restart -name restart .* -walkable /work/steps/prewarm-restart/graphs-warm-restart.json -prewarm-rate /work/steps/prewarm-restart/prewarm-rate-restart.json -out /work/steps/prewarm-restart/prewarm-restart.json' "$fake/prewarm-runs" ||
  fail "prewarm-report of the step past 60 minutes was not given its prewarm-rate file: $(grep prewarm-report "$fake/prewarm-runs")"
grep -qxE 'prewarm-restart [^ ]+ prewarm-restart\.json prewarm-arm-restart\.json graphs-warm-restart\.json prewarm-log-restart\.txt prewarm-rate-restart\.json prewarm-end-restart\.json' "$fake/job-files-runs" ||
  fail "job-files did not ship prewarm-end-restart.json with the step's files: $(cat "$fake/job-files-runs")"
jq -e '[.prewarm_steps[].step] == ["prewarm-restart", "prewarm-stop"] and .prewarm_steps[0].past_60.ended == "yield" and (.prewarm_steps[0] | has("skipped") | not)
  and .prewarm_steps[1].skipped == true and (.prewarm_steps[1].skip_reason | test("ended at its yield file")) and (.prewarm_steps[1] | has("past_60") | not)' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not name how the step past 60 minutes ended and the stop step skipped with why: $(jq -c .prewarm_steps "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
[ ! -e "$run_dir/hub-store-cut-step.txt" ] && [ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone restart delete" ] ||
  fail "the run with a step past 60 minutes left the store watch cutting a step that had ended, or did not end with its restart and the clone's delete: $(scratch_verbs)"
pass "a step past 60 minutes (--prewarm-past-60, here the first restart) runs its window up to the instance's life with the hub's claims sized for --prewarm-past-60-size, ends at its yield file with its graph wait stopped and its window-end file touched, ships prewarm-end-<id>.json, its prewarm-report given its prewarm-rate file, and the stop step after it does not run, recorded skipped with why"
}

part_shape_prewarm_yield() {

local run_dir
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-yield
local fake_image
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
LOADTEST_JOB_DEADLINE_SECONDS=172800 FAKE_SCRATCH_TRACK_IO=off FAKE_YIELD_AT_CURRENT=prewarm-restart run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" \
  --prewarm restart,stop --prewarm-duration 1m --prewarm-at 30s --drop-neighbours --hub-claim-bytes 5000000000 --pause-after-measured --pause-max 30s \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day" --merges-per-day 1450
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "migrate-probe.yaml 3600
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 9900" ] ||
  fail "a shape run in a run-job Job did not give its runner and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
((RC == 0)) || fail "shape whose prewarm step yielded exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(paste -sd' ' "$fake/steps-current")" = "shape prewarm-restart" ] && ! grep -q '^replay-mix-prewarm-stop ' "$fake/runner-starts" ||
  fail "a step ran after the prewarm step restart ended at its yield: $(cat "$fake/steps-current")"
grep -qE '^replay-mix-prewarm-restart .* -duration 1m -window-end-file /work/steps/prewarm-restart/window-end -warmup 30m ' "$fake/runner-starts" &&
  [ -e "$fake/runner/work/steps/prewarm-restart/window-end" ] && jq -e '.window.ended_by == "file"' "$run_dir/steps/prewarm-restart/summary.json" >/dev/null ||
  fail "the yielded prewarm step's window did not end at its window-end file: $(grep '^replay-mix-prewarm-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] && [ "$(scratch_verbs | sed -n 2p)" = "set $inst --flag track_io_timing=on" ] &&
  ! grep -q 'prewarm-report' "$fake/prewarm-runs" ||
  fail "the run did not set the clone's track_io_timing flag on alone, or the prewarm step that yielded before its restart restarted the instance or ran prewarm-report: $(scratch_verbs)"
jq -e '[.prewarm_steps[].step] == ["prewarm-restart", "prewarm-stop"] and (.prewarm_steps[0].yield_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T"))
  and (.prewarm_steps[0] | has("restart_at") or has("skipped") | not)
  and .prewarm_steps[1].skipped == true and (.prewarm_steps[1].skip_reason | test("prewarm-restart ended at its yield file"))
  and .track_io_flag == {read: "off", set: true, after: "on"}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null && jq -e '.databaseFlags.track_io_timing == "on"' "$fake/runner/work/steps/shape/instance.json" >/dev/null ||
  fail "shape.json does not name the prewarm step's yield, the stop step skipped with why and the clone's flag set on: $(jq -c '{prewarm_steps, track_io_flag}' "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
jq -e '.hub_claim_gi == 5 and .hub_claim_bytes == 5000000000' "$run_dir/state.json" >/dev/null && grep -qF "each hub claim is 5Gi, --hub-claim-bytes 5000000000" "$tmp/out" &&
  [ "$(grep -c '^ *storage: 5Gi$' "$fake/applied.yaml")" = 1 ] &&
  jq -e '.hub_claim == {basis: "hub_claim_bytes", bytes: 5000000000, claim_gi: 5}' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "the hub's claims are not --hub-claim-bytes 5000000000 in whole GiB, 5Gi, in state.json, the hub's render and shape.json: $(jq -c '{hub_claim_gi, hub_claim_bytes}' "$run_dir/state.json"), $(grep -n 'storage:' "$fake/applied.yaml")"
jq -e '.pause.ended_by == "max" and .pause.max_s == 30 and (.pause.start | test("^[0-9]{4}-")) and (.pause.end | test("^[0-9]{4}-"))' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  [[ $(cat "$run_dir/paused" 2>/dev/null) =~ ^shape\ [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$ ]] && [ ! -e "$fake/runner/work/steps/paused" ] ||
  fail "the pause after the measured step did not write paused, wait its --pause-max and remove paused, or shape.json does not record it: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null), $(cat "$run_dir/paused" 2>/dev/null)"
in_order "measured=$(awk '/job-files -step/ && /run-measured.json/ { print NR; exit }' "$fake/kubectl.log")" "paused=$(kline ':/work/steps/paused')" \
  "resume=$(kline 'test -e /work/steps/resume')" "unpaused=$(kline 'rm -f -- /work/steps/paused')" "prewarm=$(kline 'run -source mix -allow-foreign -name prewarm-restart ')"
[ "$(grep -c 'test -e /work/steps/resume' "$fake/kubectl.log")" = 4 ] ||
  fail "the pause of 30 s did not look for /work/steps/resume every 10 s: $(grep -c 'test -e /work/steps/resume' "$fake/kubectl.log") looks"
jq -e --arg img "$fake_image" '.merges_per_day == 1450 and .github_fake == {latency: "sample", image: $img}' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not name the run's GitHub fake and merges rate: $(jq -c '{merges_per_day, github_fake}' "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "a prewarm step that is not past 60 minutes ends its window at its window-end file and ends at its yield file before its restart, firing none, and the steps after it are skipped with why; the clone's track_io_timing flag the tool answers off is set on through the tool before up, and shape.json records the flag; --hub-claim-bytes makes each hub claim its bytes in whole GiB in state.json, the hub's render and shape.json; --pause-after-measured writes paused once run-measured.json is shipped, waits for resume or --pause-max, removes paused and records the pause; shape.json names the GitHub fake (its latency and image) and the merges rate the run took; and a shape run in a run-job Job gives its runner and SQL pods that Job's deadline and its tool and migrate Jobs their own"
}

part_shape_void() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-cold
FAKE_GRAPH_COLD=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 0)) || fail "shape whose measured step's graphs stayed cold exited $RC, not 0: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a void step's replay, or a later step's, ran: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" && grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" ||
  fail "the void step did not ship graphs-warm.json, prewarm-log.txt and instance.json, then verbs.json, shape.json and run.json: $(cat "$fake/job-files-runs")"
jq -e '.replay_start == null and .kind == "first"' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a void run's run.json does not say it replayed nothing: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
[ "$(cat "$fake/runner/work/steps/shape/prewarm-log.txt" 2>/dev/null)" = 'dispatch-5d9c: time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"
dispatch-5d9c: time=2026-12-22T10:00:03Z level=INFO msg="dispatch: meaning vector prewarm session read 3 partitions"' ] ||
  fail "prewarm-log.txt does not hold the Dispatch pod's lines holding 'meaning vector', each build's, alone: $(cat "$fake/runner/work/steps/shape/prewarm-log.txt" 2>/dev/null)"
jq -e '.void_step == "shape" and [.steps[].step] == ["graphs-warm-shape"] and .walkable_at == null' \
  <(jq -s '.[0] + .[1]' "$fake/runner/work/steps/shape/shape.json" "$fake/runner/work/steps/shape/graphs-warm.json") >/dev/null ||
  fail "shape.json does not name the void step, or graphs-warm.json holds a walkable time: $(cat "$fake/runner/work/steps/shape/shape.json" "$fake/runner/work/steps/shape/graphs-warm.json" 2>/dev/null)"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the void run did not end with the clone's delete alone: $(scratch_verbs)"
! grep -qF 'from related_checks' "$fake/kubectl.log" || fail "the void run, which replayed no measured window, read related checks"
[ ! -f "$fake/lock.json" ] || fail "the void run did not run down"
grep -qF 'void for a cold graph' "$tmp/out" || fail "shape did not say its step is void for a cold graph: $(cat "$tmp/out")"
pass "a step whose graphs stay cold (exit 1) is void: its files and the pods' prewarm lines shipped, no later replay, no related checks read, exit 0; it runs down and deletes the clone"
}

part_shape_late() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-late
FAKE_PREWARM_RATE_NONE=1 FAKE_GRAPH_LATE=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}" --pause-after-measured --pause-max 1m
((RC == 0)) || fail "a late shape exited $RC, not 0: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a late step's replay, or a later step's, ran: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" ||
  fail "the late step did not ship graphs-warm.json, prewarm-log.txt, prewarm-rate.json and instance.json: $(cat "$fake/job-files-runs")"
jq -e --arg snap "$(jq -r .source.snapshot_time "$reuse")" --arg d "$deadline" '.late == true and .late_step == "shape" and .void_step == null
  and .late_note == "the shape'"'"'s own prewarm wait would have started the run after the dump turned 24 hours old: the run is late, and the campaign'"'"'s late-run rule decides whether its shape stops or the run moves to the next dump"
  and .late_times == {dump_snapshot: $snap, replay_start_deadline: $d}
  and .prewarm_rate_exit == {shape: 1}' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the late step, the snapshot and deadline, its sentence and prewarm-rate's exit 1: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF 'LATE: the step shape' "$tmp/out" && grep -qF 'Tell the architect' "$tmp/out" || fail "a late shape did not say to tell the architect: $(cat "$tmp/out")"
! grep -qF 'void for a cold graph' "$tmp/out" || fail "a late shape called its step void: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the late run did not end with the clone's delete alone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "the late run did not run down"
grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" &&
  jq -e --arg c "$prep" '.replay_start == null and .copy == $c and .wave == 1' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a late run did not ship run.json saying it replayed nothing: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
jq -e '.pause.skipped == true and .pause.max_s == 60 and (.pause | has("start") or has("ended_by") | not)' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  ! grep -qF ':/work/steps/paused' "$fake/kubectl.log" && ! grep -qF 'test -e /work/steps/resume' "$fake/kubectl.log" ||
  fail "a late run, which has no measured step, paused after it (/work/steps/paused written or resume looked for), or shape.json's pause does not say it skipped: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "a measured step whose wait reached the deadline (exit 3) is late, not void: shape.json's late record and sentence, a line for the architect, no later replay and no pause after it, exit 0; it runs down and deletes the clone"
}

part_shape_graph_stops() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-stall-log
FAKE_GRAPH_STALL_BAD=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 1)) || fail "a shape whose stall log graph-walkable refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'loadgen graph-walkable refused its wait (exit 4)' "$tmp/out" && grep -qF 'stall log /work/steps/shape/prewarm-log.txt' "$tmp/out" &&
  grep -qF 'a pass end line without its partitions' "$tmp/out" ||
  fail "a refused stall log did not stop the run naming the file and graph-walkable's error: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a replay ran after a refused stall log: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the run stopped by its stall log did not delete its clone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "the run stopped by its stall log did not run down"
pass "graph-walkable's refusal of its stall log (exit 4) stops the run, naming it, before any replay, and the run runs down and deletes the clone"
}

part_shape_unbound_kind() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-unbound-kind
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_unbound[@]}" "${bounds[@]:0:8}" --graph-kinds "$graph_kinds" --wave 1 --run-kind first --drop-neighbours
((RC == 1)) || fail "a shape whose bounds miss a kind exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'loadgen graph-walkable refused its wait (exit 4)' "$tmp/out" && grep -qF 'with no -bound: message_block' "$tmp/out" ||
  fail "a kind no --graph-bound gives did not stop the run naming graph-walkable's refusal: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg)-' "$fake/runner-starts" || fail "a replay ran after graph-walkable refused a kind: $(grep -E '^(replay-mix|pg)-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "the run stopped by an unbound kind did not run down and delete its clone: $(scratch_verbs)"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#$reuse/$reuse_nosnap}" --drop-neighbours
{ ((RC != 0)) && grep -qF 'names no source.snapshot_time' "$tmp/out"; } || fail "shape took a --reuse-copy that names no snapshot: $(cat "$tmp/out")"
pass "graph-walkable's refusal of a kind no --graph-bound gives (exit 4) stops the run, naming it, before any replay, and the run runs down and deletes the clone; a --reuse-copy that names no snapshot is refused"
}

part_shape_replay_stopped() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-failed
FAKE_JUDGE_INPUT_FAIL=1 FAKE_NEIGHBOUR_DBS='loadtest_neighbour_broker loadtest_neighbour_daemons' \
  FAKE_DROP_HELD='permission denied to terminate process' \
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 1)) || fail "shape whose replay stopped exited $RC, not 1: $(cat "$tmp/out")"
in_order "reuse=$(kline 'copy -check-complete')" "drop-broker=$(kline 'drop database "loadtest_neighbour_broker" with (force)')" \
  "drop-daemons=$(kline 'drop database "loadtest_neighbour_daemons" with (force)')" "replay=$(kline 'run -source mix')"
[ "$(grep -cxF 'psql dispatch drop database "loadtest_neighbour_broker" with (force)' "$fake/pod-calls")" = 2 ] || fail "the alone run did not try the drop of a neighbour database that Cloud SQL's agent held a second time: $(cat "$fake/pod-calls")"
! grep -q '^neighbour-' "$fake/runner-starts" || fail "an alone run started a neighbour load: $(grep '^neighbour-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] || fail "shape whose replay stopped did not delete its clone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "shape whose replay stopped did not run down"
in_order "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
pass "an alone run (--drop-neighbours) drops the clone's neighbour databases after the reuse's guard and before the replay, each again while Cloud SQL's agent holds it, and runs no neighbour load; shape runs down and deletes the clone also after a replay that stopped the run"
}

part_shape_kept_instance() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-kept
FAKE_JUDGE_INPUT_FAIL=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind control-delay \
  --fault-delay 'GET /api/v1/search=2s' --drop-neighbours --keep-instance
((RC == 1)) || fail "shape --keep-instance whose replay stopped exited $RC, not 1: $(cat "$tmp/out")"
in_order "delay=$(kline 'DISPATCH_TEST_ROUTE_DELAY=GET /api/v1/search=2s')" "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = clone ] || fail "shape --keep-instance deleted its clone: $(scratch_verbs)"
grep -qF -- "delete $inst" "$tmp/out" || fail "shape --keep-instance does not name the kept clone's delete command: $(cat "$tmp/out")"
pass "unless --keep-instance (a control-delay run with its search delay here), shape deletes the clone after a replay that stopped the run; with it, it keeps the clone and names its delete command"
}

part_shape_instance_checks() {

local k
shape_setup
for k in track flag cache; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-$k
  if [ "$k" = track ]; then
    FAKE_TRACK_IO_TIMING=off run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
    want='database dispatch runs with track_io_timing off, not on'
  elif [ "$k" = flag ]; then
    FAKE_SCRATCH_TRACK_IO=stuck run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
    want="the tool answers $inst's track_io_timing flag off after its set of --flag track_io_timing=on, not on"
  else
    FAKE_SCRATCH_DATA_CACHE=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
    want="has its data cache on (instance.json's dataCacheEnabled), which no --data-cache of the shape turned on"
  fi
  ((RC == 1)) && grep -qF -- "$want" "$tmp/out" || fail "shape on $k did not stop naming it: exit $RC: $(cat "$tmp/out")"
  ! grep -qE '^(replay-mix|pg)-' "$fake/runner-starts" || fail "shape on $k ran a replay: $(grep -E '^(replay-mix|pg)-' "$fake/runner-starts")"
  [ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone $([ "$k" != flag ] || echo 'set ')delete" ] && [ ! -f "$fake/lock.json" ] ||
    fail "shape on $k did not run down and delete its clone: $(scratch_verbs)"
done
pass "track_io_timing off, a track_io_timing flag the tool's set leaves off and a data cache no --data-cache turned on each stop the run, naming it, before any replay, and the run runs down and deletes the clone"
}

part_shape_data_cache() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-skip
mkdir -p "$fake/runner/work/steps/shape" && : >"$fake/runner/work/steps/shape/warmup-done" && : >"$fake/runner/work/steps/resume"
FAKE_SEARCH_P95=1.6 FAKE_GRAPH_COLD=headroom-1.5 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}" --data-cache --neighbour-conns 96 \
  --pause-after-measured --pause-max 1h
((RC == 0)) || fail "shape whose search p95 misses its limit exited $RC: $(cat "$tmp/out")"
grep -q '^replay-mix-headroom-1.2 ' "$fake/runner-starts" || fail "the headroom steps did not run after a missed search p95: $(grep '^replay-mix-' "$fake/runner-starts")"
! grep -q '^replay-mix-prewarm-' "$fake/runner-starts" || fail "the prewarm steps ran after a missed search p95: $(grep '^replay-mix-' "$fake/runner-starts")"
! grep -q '^replay-mix-headroom-1.5 ' "$fake/runner-starts" || fail "the void headroom step's replay ran: $(grep '^replay-mix-' "$fake/runner-starts")"
grep -qxE "headroom-1.5 [^ ]+ graphs-warm-headroom-1.5.json prewarm-log-headroom-1.5.txt prewarm-rate-headroom-1.5.json" "$fake/job-files-runs" ||
  fail "the void headroom step did not ship its graph wait's file and its prewarm files under its id: $(cat "$fake/job-files-runs")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "shape restarted the instance with its prewarm steps skipped: $(scratch_verbs)"
grep -qE '^replay-mix-shape .* -duration 2m -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done ' "$fake/runner-starts" &&
  grep -qE '^neighbour-shape .* -start-minute 0 -minutes 2 -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done -full-minute -duration 7500s -conns 96 ' "$fake/runner-starts" ||
  fail "the measured replay and the neighbour load do not warm up for at least --warmup and at most 2 hours, ending at the runner's warmup-done: $(grep -E '^(replay-mix|neighbour)-shape ' "$fake/runner-starts")"
grep -qE '^replay-mix-headroom-1.2 .* -warmup 30m ' "$fake/runner-starts" && [ "$(grep -c -- '-warmup-end-file' "$fake/runner-starts")" = 2 ] ||
  fail "a headroom step reused the measured warm-up's file: $(grep -- '-warmup' "$fake/runner-starts")"
grep -qF "The campaign touches it when the last 10 minutes' mean disk reads are under 5% of the highest minute since load began and their mean CPU is within 5 points of the preceding 10 minutes" "$tmp/out" ||
  fail "shape did not state its disk-read and CPU warm-up rule: $(cat "$tmp/out")"
jq -e '.prewarm == ["restart", "restart:DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3", "stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank"] and .search_request_line_p95_s == 1.6 and .prewarm_skipped == true and .void_step == "headroom-1.5"
  and .neighbour_conns == 96
  and .warmup == {data_cache: true, end_file: "/work/steps/shape/warmup-done", min_s: 1800, max_s: 7200,
    replay: {start: "2026-12-22T10:00:00Z", end: "2026-12-22T10:41:00Z", ended_by: "file", min_s: 1800, max_s: 7200}}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the p95, the skip, the void headroom step, the neighbour connections and the cache's warm-up: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF 'are skipped' "$tmp/out" || fail "shape did not say its prewarm steps are skipped: $(cat "$tmp/out")"
jq -e '.pause.ended_by == "resume" and .pause.max_s == 3600' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  [ "$(grep -c 'test -e /work/steps/resume' "$fake/kubectl.log")" = 1 ] ||
  fail "the pause did not end at the resume file at its first look: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "on a shape with the data cache the measured replay and its neighbour load warm up until the runner's warmup-done, once --warmup has passed, or for 2 hours, a line naming the runner pod and the file, and shape.json copies the replay's record of it; a measured search p95 above 1 s skips the prewarm steps and records it, the headroom steps still running and one whose graphs stay cold void; and the pause after the measured step ends at the resume file at its first look"
}

part_shape_base_build() {

local part=base1 inst prep=${cloudsql_prefix}prep1-a1b2c3 reuse=$tmp/base-copy.json da bad flags
inst=$(scratch_full "$part")
da=$(delete_after 6)
jq -n '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z"}' >"$reuse"
local base_args=(--prepared "$prep" --instance-part "$part" --delete-after "$da" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --warmup 30m "${embed_args[@]}" --drop-neighbours
  --base-build --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --wave 2 --run-kind control)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-base FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
for bad in "--graph-bound issue>=5100|--graph-bound belongs to the graph waits, and --base-build runs none" \
  "--graph-kinds $tmp/base-copy.json|--graph-kinds belongs to the graph waits, and --base-build runs none" \
  "--prewarm-log-pattern meaning|--prewarm-log-pattern belongs to the graph waits, and --base-build runs none" \
  "--graph-start-bound 6h|shape takes no --graph-start-bound" "--headroom 1.2 --headroom-duration 1m|--run-kind control takes no --headroom" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s|--run-kind control takes no --prewarm"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape --base-build took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]/#control/first}"
{ ((RC != 0)) && grep -qF -- "--base-build runs the control, so its --run-kind is control, not 'first'" "$tmp/out"; } ||
  fail "shape --base-build took --run-kind first: $(cat "$tmp/out")"
no_create || fail "a refused shape --base-build created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape --base-build ran the tool: $(cat "$fake/scratch-sql-calls")"

run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}"
((RC == 0)) || fail "shape --base-build exited $RC: $(cat "$tmp/out")"
[ "$(grep -c '^replay-mix-' "$fake/runner-starts")" = 1 ] && grep -qE '^replay-mix-shape .* -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done ' "$fake/runner-starts" ||
  fail "shape --base-build did not run the measured replay alone at its warm-up: $(grep '^replay-mix-' "$fake/runner-starts")"
[ ! -s "$fake/graph-runs" ] || fail "shape --base-build ran loadgen graph-walkable: $(cat "$fake/graph-runs")"
[ "$(grep -c '^pg-' "$fake/runner-starts")" = 1 ] && ! grep '^pg-' "$fake/runner-starts" | grep -qE -- ' -(meaning-graphs|bound) ' ||
  fail "shape --base-build ran pg-statements with -meaning-graphs: $(grep '^pg-' "$fake/runner-starts")"
[ "$(grep -c -- ' -base-build' "$fake/judge-input-runs")" = 1 ] || fail "judge-input did not take -base-build: $(cat "$fake/judge-input-runs")"
jq -e '.base_build == true and .base_build_note == "the base'"'"'s build has no meaning-vector reach, prewarm or degraded mark"
  and .steps == [] and .void_step == null and .graph_bound == null and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}
  and .warmup.data_cache == false and .warmup.min_s == 1800' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the base's build and its sentence: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
jq -e --arg c "$prep" '.kind == "control" and .wave == 2 and .copy == $c and .dump_snapshot == null and (.replay_start | test("^[0-9]{4}-"))' \
  "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "the control run's run.json does not record its kind, wave, copy and replay start: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on')" "serves=$(kline 'scale deployment dispatch --replicas 1')"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] || fail "shape --base-build's tool calls are not the clone and the delete: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "shape --base-build did not run down"
pass "shape --base-build, the base's control run: its measured replay runs with no loadgen graph-walkable before or in it, pg-statements without -meaning-graphs and judge-input -base-build; shape.json records base_build true with its sentence; --dispatch-env is still set before Dispatch serves; --graph-bound and --prewarm-log-pattern are refused with it, --headroom and --prewarm with its control run, and --graph-start-bound by every shape"
}

# after_hour_ready_pods: the Dispatch pod runs and is Ready, as a restarted one is once it serves.
after_hour_ready_pods() {
  local f
  for f in pods.json pods.role.dispatch.json; do
    jq '.items |= map(if .metadata.labels["dispatch-loadtest/role"] == "dispatch" then
      .status.containerStatuses[0].state = {running: {startedAt: "2026-12-22T10:00:00Z"}}
      | .status.conditions = [{type: "Ready", status: "True", lastTransitionTime: "2026-12-22T10:00:30Z"}] else . end)' \
      "$fake/$f" >"$fake/$f.new" && mv -- "$fake/$f.new" "$fake/$f"
  done
}

# kline_after N TEXT: the first kubectl.log line after line N that holds TEXT.
kline_after() { awk -v n="$1" -v t="$2" 'NR > n && index($0, t) { print NR; exit }' "$fake/kubectl.log"; }

part_shape_after_hour() {

local run_dir judged started up stopped
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-after-hour
after_hour_ready_pods
mkdir -p "$fake/runner/work/steps/shape" && : >"$fake/runner/work/steps/resume"
printf '{"bound_s": 1200}\n' >"$fake/runner/work/steps/shape/after-hour.json"
printf '{"table": "search_items_queue", "seconds": []}\n' >"$fake/runner/work/steps/shape/queue-count.json"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours \
  --pause-after-measured --pause-max 1h --after-hour-bound 20m
((RC == 0)) || fail "shape with item 2 exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
judged=$(kline '/work/loadgen judge-input ')
started=$(kline '/work/loadgen after-hour ')
up=$(kline_after "$started" 'scale deployment dispatch --replicas 1')
stopped=$(kline_after "$up" 'scale deployment dispatch --replicas 0')
in_order "final-metrics=$(kline '/work/steps/shape/final-metrics-dispatch-5d9c.log')" "judged=$judged" "judge-files=$(kline_after "$judged" 'judge-input.json')" \
  "broker=$(kline_after "$judged" '/work/loadgen stub-broker ')" "embedder=$(kline_after "$judged" '/work/loadgen stub-embed ')" \
  "legion=$(kline_after "$judged" '/work/loadgen stub-legion ')" "after-hour=$started" "up=$up" "follow=$(kline_after "$up" 'logs dispatch-5d9c -c envoy-dispatch -f')" \
  "stopped=$stopped" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
grep '^stub-legion-after-shape ' "$fake/runner-starts" | grep -q -- ' -hold' ||
  fail "item 2's Legion daemons' stand-in did not start holding its publishing: $(grep '^stub-legion-' "$fake/runner-starts")"
grep '^after-hour-shape ' "$fake/runner-starts" | grep -qF -- ' -ready /work/steps/shape/after-ready.json -bound 1200s ' &&
  [ "$(grep -c '^after-hour-' "$fake/runner-starts")" = 1 ] ||
  fail "item 2 did not run once, after the measured step alone, with its bound: $(grep '^after-hour-' "$fake/runner-starts")"
jq -e '.first_pod == "dispatch-5d9c" and .first_started_at == "2026-12-22T10:00:00Z" and .first_ready_at == "2026-12-22T10:00:30Z" and (has("lost") | not)
  and ([.scale_up_at, .step_stopping_at, .step_stopped_at, .collected_at] | all(test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T")))' \
  "$fake/runner/work/steps/shape/after-ready.json" >/dev/null ||
  fail "after-ready.json does not name the first ready pod with its start and readiness and the step's stop, collection and scale-up: $(cat "$fake/runner/work/steps/shape/after-ready.json" 2>/dev/null)"
grep -qxF 'time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"' "$run_dir/steps/shape/after-dispatch-5d9c.log" &&
  grep -qxF 'time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"' "$fake/runner/work/steps/shape/after-dispatch-5d9c.log" &&
  ! grep -qE ' cp .*/after-[^ /]*\.log' "$fake/kubectl.log" ||
  fail "the restarted pod's log is not in after-dispatch-5d9c.log here and in the runner, apart from the final-metrics logs the collection copies: $(grep -E ' cp .*\.log' "$fake/kubectl.log")"
grep '^pg-shape ' "$fake/runner-starts" | grep -qF -- ' -queue-count-out /work/steps/shape/queue-count.json' && [ "$(grep -cx 'pg-shape' "$fake/runner-stops")" = 2 ] ||
  fail "the measured step's count of the queue did not go on past its window to a second stop after item 2: $(grep '^pg-' "$fake/runner-starts"); stops: $(grep '^pg-' "$fake/runner-stops")"
in_order "after-hour-ended=$(kline 'cat /work/logs/after-hour-shape.rc')" "count-ended=$(kline_after "$(kline 'cat /work/logs/after-hour-shape.rc')" 'pg-shape')" "stopped=$stopped"
in_order "measured=$(awk '/job-files -step/ && /run-measured.json/ { print NR; exit }' "$fake/kubectl.log")" "paused=$(kline ':/work/steps/paused')" \
  "after-hour=$started" "resume=$(kline 'test -e /work/steps/resume')" "unpaused=$(kline 'rm -f -- /work/steps/paused')"
grep -qxE 'shape [^ ]+ after-hour.json queue-count.json' "$fake/job-files-runs" && grep -qxE 'shape [^ ]+ kept-lines.json kept-lines.jsonl.gz' "$fake/job-files-runs" ||
  fail "item 2's record and the queue's count, and item 4's kept lines, were not shipped: $(cat "$fake/job-files-runs")"
jq -e '[.[].name] == ["hour", "drain", "after_hour"] and .[0].from == "2026-10-28T10:00:00Z" and .[0].to == "2026-10-28T10:01:00Z" and .[0].logs == "final-metrics-"
  and .[1].from == "2026-10-28T10:01:00Z" and .[1].ends == "planned_stop" and .[1].logs == "final-metrics-"
  and .[2].starts == "planned_restart" and .[2].logs == "after-" and [.[2].pods[].pod] == ["dispatch-5d9c"]' "$fake/kept-periods.json" >/dev/null ||
  fail "item 4's periods are not the counted hour, the drain to the planned stop and item 2's restart from its planned start: $(cat "$fake/kept-periods.json" 2>/dev/null)"
in_order "kept=$(kline 'kept-lines.jsonl.gz')" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
pass "item 2 starts the head's servers again after the measured step's final metrics lines, collection, judging and the broker's restart, with the stub embedder and a holding Legion stand-in, and stops them again; the restarted pod's log goes to after-<pod>.log here and in the runner, which the collection copies none of; the measured step's queue count goes on to a second stop after item 2; the pause starts before item 2, beside it; item 2's record, the count and item 4's kept lines of the hour, the drain and the restart ship before down"
}

part_shape_after_hour_lost() {

local started up snap
shape_start_by_setup
snap=$(date -u -d "@$((clock_start - 7200))" +%Y-%m-%dT%H:%M:%SZ)
jq -n --arg s "$snap" --arg r "$fready" '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z",
  source: {kind: "dump", snapshot_time: $s, build_started_at: $s}, ready_at: $r}' >"$reuse"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-after-hour-lost
FAKE_NETWORK_FAIL=1 run_cluster_fake_clock shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$fda" --headroom 1.2 --headroom-duration 1m \
  --after-hour-bound 20m
((RC == 0)) || fail "shape whose restarted pods were never ready and whose network could not be measured exited $RC, not 0: $(cat "$tmp/out")"
grep -qF 'the run ships no network-limit.json: loadgen server-network: take the instance rows: connection refused' "$tmp/out" &&
  grep -qE '^shape [^ ]+ server-speed.json round-trip-after.json$' "$fake/job-files-runs" && ! grep -q network-limit.json "$fake/job-files-runs" ||
  fail "a network that could not be measured was not said with its cause, its file was shipped, or the other readings were not: $(cat "$fake/job-files-runs")"
jq -e '.lost | startswith("no restarted Dispatch pod was ready within the start'"'"'s own bound, 900 s from the scale-up at ")' \
  "$fake/runner/work/steps/shape/after-ready.json" >/dev/null &&
  jq -e '.bound_s == 1200 and (.lost | startswith("no restarted Dispatch pod was ready within the start'"'"'s own bound"))' "$fake/runner/work/steps/shape/after-hour.json" >/dev/null &&
  grep -qF 'shape: item 2 is lost: no restarted Dispatch pod was ready' "$tmp/out" ||
  fail "item 2 with no ready pod was not posted as lost with its cause: $(cat "$fake/runner/work/steps/shape/after-hour.json" 2>/dev/null)"
started=$(kline '/work/loadgen after-hour ')
up=$(kline_after "$started" 'scale deployment dispatch --replicas 1')
stopped=$(kline_after "$up" 'scale deployment dispatch --replicas 0')
in_order "judged=$(kline '/work/loadgen judge-input ')" "after-hour=$started" "up=$up" "stopped=$stopped" \
  "step-3-start=$(kline_after "$stopped" 'scale deployment dispatch --replicas 1')" "step-3=$(kline 'run -source mix -allow-foreign -name headroom-1.2 ')"
[ "$(grep -c '^after-hour-' "$fake/runner-starts")" = 1 ] && ! grep '^pg-headroom-1.2 ' "$fake/runner-starts" | grep -qF -- '-queue-count-out' ||
  fail "item 2 or the queue's count past the window ran after step 3: $(grep -E '^(after-hour|pg)-' "$fake/runner-starts")"
grep -qxE 'shape [^ ]+ after-hour.json' "$fake/job-files-runs" && jq -e '[.[].name] == ["hour", "drain"]' "$fake/kept-periods.json" >/dev/null ||
  fail "the lost item 2's record was not shipped, or item 4 kept a restart that never served: $(cat "$fake/job-files-runs"); $(cat "$fake/kept-periods.json" 2>/dev/null)"
pass "a restart whose pods are never ready within the start's own bound loses item 2 with that cause, stops the servers it started and goes on to step 3, which starts them itself and runs no item 2 and no count past its window, the run ending well; item 4 keeps the hour and the drain"
}

part_shape_connection_memory() {

local counted recorded stopping file=connection-memory-states.json split=/work/steps/memory/connection-memory-states-memory.json
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-connection-memory
mkdir -p "$fake/runner/work/steps/memory" && printf '{"states": []}\n' >"$fake/runner$split"
FAKE_SESSIONS=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --neighbour-profile "$nprofile" \
  --headroom 1.2 --headroom-duration 1m --connection-memory-split
((RC == 0)) || fail "shape with the split of the sessions' memory exited $RC: $(cat "$tmp/out")"

counted=$(kline '# connection-memory-states')
stopping=$(kline_after "$counted" 'scale deployment dispatch --replicas 0')
recorded=$(kline ":/work/steps/shape/$file")
in_order "neighbour-stop=$(awk '/kill -TERM/ && /neighbour-shape/ { print NR; exit }' "$fake/kubectl.log")" "counted=$counted" \
  "sampler-stop=$(awk '/kill -TERM/ && /scrape-shape/ { print NR; exit }' "$fake/kubectl.log")" "stopping=$stopping" "recorded=$recorded" \
  "judged=$(kline '/work/loadgen judge-input ')" "shipped=$(awk -v f="$file" '/job-files -step/ && index($0, " shape ") && index($0, f) { print NR; exit }' "$fake/kubectl.log")" \
  "measured=$(awk '/job-files -step/ && /run-measured.json/ { print NR; exit }' "$fake/kubectl.log")"
[ "$(grep -c '# connection-memory-states' "$fake/kubectl.log")" = 1 ] || fail "a step but the measured one counted its sessions at its drain"
jq -e '[.states[].name] == ["drain", "stopped"] and (.states[0].counts[0].pools | keys) == ["dispatch-leases", "shared"]
  and .states[0].from < .states[0].to and .states[0].to <= .states[1].from and .states[1].from < .states[1].to and .states[1].counts == []
  and .huge_pages == {status: "off"}' \
  "$fake/runner/work/steps/shape/$file" >/dev/null ||
  fail "the measured step's $file does not hold the drain to the servers' stop, with its one count, the time from their stop to the next read of the instance, and the instance's huge pages: $(cat "$fake/runner/work/steps/shape/$file" 2>/dev/null)"

[ "$(grep -oE '^replay-mix-[a-z0-9.-]+' "$fake/runner-starts" | paste -sd' ')" = "replay-mix-shape replay-mix-headroom-1.2 replay-mix-memory" ] ||
  fail "the split's step is not after the headroom step: $(grep '^replay-mix-' "$fake/runner-starts")"
jq -e '.void_step == null and ([.steps[].step] | index("graphs-warm-headroom-1.2") != null and index("graphs-warm-memory") == null)
  and .hub_claim.window_seconds == 5400 + 120 + 2232 + 1860 + 900' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "the split changed the headroom step's graph wait, or its replay and three held states are missing from the hub's claim: $(cat "$fake/runner/work/steps/shape/shape.json")"
pass "the measured step counts Dispatch's sessions once, at the start of its drain, and records the drain, the servers' stop and the next read of the instance; the split follows the headroom step without a graph wait, with both steps' bytes in the hub's claim"
}

part_shape_connection_memory_split() {

local states split=/work/steps/memory/connection-memory-states-memory.json
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-connection-memory-split
mkdir -p "$fake/runner/work/steps/memory" && printf '{"states": []}\n' >"$fake/runner$split"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours \
  --headroom-duration 1m --prewarm restart --prewarm-duration 1m --prewarm-at 30s --connection-memory-split
((RC == 0)) || fail "shape with the split of the sessions' memory before prewarm exited $RC: $(cat "$tmp/out")"
states=$(grep '^connection-memory-' "$fake/runner-starts" | sed -E 's/^(connection-memory-[a-z_]+) .* -state ([a-z_]+) -states ([^ ]+).*$/\1 \2 \3/')
[ "$states" = "connection-memory-step_end step_end $split
connection-memory-shared_ended shared_ended $split
connection-memory-stopped stopped $split" ] || fail "the split's three states did not each run once, in order, on the step memory's own file alone: $states"
grep -qE '^replay-mix-memory .* -rate-multiple 10 -session-multiple 1 -duration 1m ' "$fake/runner-starts" ||
  fail "the split's step does not replay at the measured rate for --headroom-duration: $(grep '^replay-mix-' "$fake/runner-starts")"
[ "$(grep -oE '^replay-mix-[a-z0-9.-]+' "$fake/runner-starts" | paste -sd' ')" = "replay-mix-shape replay-mix-memory replay-mix-prewarm-restart" ] ||
  fail "the split's step is not before the prewarm step: $(grep '^replay-mix-' "$fake/runner-starts")"
in_order "replay=$(kline 'run -source mix -allow-foreign -name memory ')" "step_end=$(kline '-state step_end')" "step_end-over=$(kline 'cat /work/logs/connection-memory-step_end.rc')" \
  "shared_ended=$(kline '-state shared_ended')" "shared_ended-over=$(kline 'cat /work/logs/connection-memory-shared_ended.rc')" \
  "stop=$(kline_after "$(kline '-state shared_ended')" 'scale deployment dispatch --replicas 0')" "stopped=$(kline '-state stopped')" \
  "stopped-over=$(kline 'cat /work/logs/connection-memory-stopped.rc')" "shipped=$(kline 'connection-memory-states-memory.json' last)"
[ "$(grep '^memory ' "$fake/job-files-runs" | sed -E 's/^memory [^ ]+ //')" = connection-memory-states-memory.json ] ||
  fail "the split's step ships other than its states, under its own name: $(grep '^memory ' "$fake/job-files-runs")"
! grep -qF 'judge-input -step /work/steps/memory ' "$fake/kubectl.log" ||
  fail "the split's step was judged, so a judge's input that fails would end the run"
jq -e '.void_step == null and ([.steps[].step] | index("graphs-warm-memory") == null)' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "the split's step waited for the meaning graphs, so a cold one would void it and take the prewarm steps and the index swap with it: $(jq -c '[.void_step, [.steps[].step]]' "$fake/runner/work/steps/shape/shape.json")"
jq -e '.hub_claim.window_seconds == 5400 + 120 + 1860 + 1860 + 900' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "the hub's claims hold other than the measured warm-up's 5,400 s past --warmup, the 2-minute window, a prewarm step and the split's warm-up, minute and three states: $(jq -c .hub_claim "$fake/runner/work/steps/shape/shape.json")"
pass "the split replays at the measured rate before the prewarm step, with no graph wait and no judge, holds the step's end, ends the shared pool's sessions and holds, stops the servers and holds, and ships the three states alone, with their bytes in the hub's claim"
}

part_shape_connection_memory_lost() {

local bad flags
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-connection-memory-lost
for bad in "--connection-memory-split|--connection-memory-split needs --headroom-duration D" \
  "--connection-memory-split --headroom-duration soon|--headroom-duration 'soon' is not a whole number" \
  "--headroom-duration 1m|--headroom-duration belongs to --headroom"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind second --drop-neighbours --connection-memory-split --headroom-duration 1m
{ ((RC != 0)) && grep -qF -- "--run-kind second takes no --connection-memory-split" "$tmp/out"; } || fail "a second run took --connection-memory-split: $(cat "$tmp/out")"
no_create || fail "a refused --connection-memory-split created something"
FAKE_RC_FAIL_JOB=connection-memory-step_end run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours --connection-memory-split --headroom-duration 1m
((RC == 0)) || fail "a run whose sessions could not be counted exited $RC, not 0: $(cat "$tmp/out")"
grep -qF 'so the run ships no connection-memory-states.json' "$tmp/out" && ! grep -q 'connection-memory-states' "$fake/job-files-runs" ||
  fail "a count that failed was not said, or its file was shipped: $(cat "$fake/job-files-runs")"
! grep -qE '^connection-memory-(shared_ended|stopped) ' "$fake/runner-starts" ||
  fail "the split went on past a state that failed: $(grep '^connection-memory-' "$fake/runner-starts")"
pass "--connection-memory-split needs the step's length and is refused on a second run; a count or a state that fails is said, ships no file, ends no session and holds no run"
}

part_shape_after_hour_base() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-after-hour-base
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --after-hour-bound 0s
{ ((RC != 0)) && grep -qF -- "--after-hour-bound '0s' is not a whole number of s, m or h above 0" "$tmp/out"; } || fail "shape took --after-hour-bound 0s: $(cat "$tmp/out")"
local bpart=base2 binst breuse=$tmp/base-copy.json
binst=$(scratch_full "$bpart")
jq -n '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z"}' >"$breuse"
local base_args=(--prepared "$prep" --instance-part "$bpart" --delete-after "$da" --reuse-copy "$breuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --warmup 30m "${embed_args[@]}" --drop-neighbours
  --base-build --wave 2 --run-kind control)
scratch_env "$binst"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}" --after-hour-bound 20m
{ ((RC != 0)) && grep -qF -- "--after-hour-bound is the bound of item 2's counts after the measured step of a run at the head's build, and --base-build runs the base's control, which has none" "$tmp/out"; } ||
  fail "shape --base-build took --after-hour-bound: $(cat "$tmp/out")"
no_create || fail "a refused --after-hour-bound created something"
after_hour_ready_pods
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}"
((RC == 0)) || fail "shape --base-build exited $RC: $(cat "$tmp/out")"
! grep -qE '^(after-hour|stub-legion-after|stub-embed-after)-' "$fake/runner-starts" && ! grep -q '^kept-lines ' "$fake/loadgen.log" ||
  fail "the base's control ran item 2 or item 4: $(grep -E '^(after-hour|stub-[a-z]+-after)-' "$fake/runner-starts"); $(grep '^kept-lines ' "$fake/loadgen.log")"
! grep '^pg-shape ' "$fake/runner-starts" | grep -qF -- '-queue-count-out' && [ "$(grep -cx 'pg-shape' "$fake/runner-stops")" = 1 ] ||
  fail "the base's control's count of the queue did not end with its step's load: $(grep '^pg-' "$fake/runner-starts"); stops: $(grep -cx 'pg-shape' "$fake/runner-stops")"
[ -z "$(kline_after "$(kline '/work/loadgen judge-input ')" 'scale deployment dispatch --replicas 1')" ] ||
  fail "the base's control started Dispatch again after its measured step: $(grep -n 'scale deployment dispatch' "$fake/kubectl.log")"
pass "--after-hour-bound is refused with --base-build and at 0; the base's control starts no server after its measured step, keeps no line and its count of the queue ends with its step's load"
}

readonly swap_start_line='time=2026-12-22T10:20:00Z level=INFO msg="dispatch: building a search index" index=search_items_search_next leftover=false'
readonly swap_failed_line='time=2026-12-22T10:30:00Z level=ERROR msg="dispatch: the background build of the search indexes failed; trying again later" error="build the search index search_items_search_next: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)" built=[] retry=1m0s'
readonly swap_retry_line='time=2026-12-22T10:31:00Z level=INFO msg="dispatch: building a search index" index=search_items_search_next leftover=true'
readonly swap_built_line='time=2026-12-22T10:40:00Z level=INFO msg="dispatch: built the search indexes in the background; a search of the present now reads them" built=1 took=20m0s'
readonly swap_main_read='CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)|t'

# swap_setup: a first run at the head's build on the fake clock, its Dispatch pod ready when it
# starts again, and the campaign's answer to its ask for the swap already in the runner.
swap_setup() {
  local snap
  shape_start_by_setup
  snap=$(date -u -d "@$((clock_start - 7200))" +%Y-%m-%dT%H:%M:%SZ)
  jq -n --arg s "$snap" --arg r "$fready" '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z",
    source: {kind: "dump", snapshot_time: $s, build_started_at: $s}, ready_at: $r}' >"$reuse"
  reset_fake
  after_hour_ready_pods
  mkdir -p "$fake/runner/work/steps/swap-index" && printf '%s\n' "${1:-go}" >"$fake/runner/work/steps/swap-index/answer"
}

part_shape_swap_index() {

local rec back replay kill stop reads
swap_setup
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-swap-index
printf '%s\n' "$swap_start_line" "$swap_failed_line" "$swap_retry_line" "$swap_built_line" >"$fake/followlog.dispatch-5d9c-r2"
FAKE_KILL_REPLACES=dispatch-5d9c-r2 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$da" \
  --swap-index swap --swap-index-bytes 1073741824 --hub-claim-bytes 64424509440
((RC == 0)) || fail "shape with the swap exited $RC: $(cat "$tmp/out")"
rec=$fake/runner/work/steps/shape/swap-index.json
jq -e --arg s "$swap_start_line" --arg f "$swap_failed_line" --arg r "$swap_main_read" '.mode == "swap" and .ended == "build_failed" and .cut and .build_end == null
  and .build_start.line == $s and .build_failure.line == $f and .index_back.ok and .index_back.read == $r and (.index_back.psql_times | length) == 3
  and (.search_items_search | endswith("USING gin (search) WITH (fastupdate=off)")) and .search_items_search_next == false and .search_items_search_old == false
  and (.scale_up_at | fromdateiso8601) <= (.index_back.started_at | fromdateiso8601)
  and (.bound_end | fromdateiso8601) == (.index_back.started_at | fromdateiso8601) + 7200
  and .build_lower_bound_s == ((.replay_stopped_at | fromdateiso8601) - (.build_start.at | fromdateiso8601))' "$rec" >/dev/null ||
  fail "the swap's record does not end at the build's first failure line, cut with its lower bound, its 2 hours counted from putting main's index back after the servers' start, with main's read and the reads after: $(cat "$rec" 2>/dev/null)"
grep '^replay-mix-swap-index ' "$fake/runner-starts" | grep -qF -- ' -duration 100m -window-end-file /work/steps/swap-index/window-end -warmup 30s ' &&
  ! grep '^replay-mix-swap-index ' "$fake/runner-starts" | grep -qF -- '-schedule' && [ "$(grep -c '^replay-mix-swap-index ' "$fake/runner-starts")" = 1 ] ||
  fail "the swap's replay did not run once for 100 minutes, with no schedule and its window ended by its file: $(grep '^replay-mix-' "$fake/runner-starts")"
back=$(kline '/work/swap-index.sql')
replay=$(kline '/work/loadgen run -source mix -allow-foreign -name swap-index ')
kill=$(kline_after "$replay" 'delete pod dispatch-5d9c --grace-period=0')
stop=$(kline 'touch /work/steps/swap-index/window-end')
reads=$(kline_after "$stop" "pg_get_indexdef(to_regclass('public.search_items_search'))")
in_order "servers-up=$(kline_after "$(kline '/work/loadgen judge-input ')" 'scale deployment dispatch --replicas 1')" "index-back=$back" "replay=$replay" "kill=$kill" \
  "stop=$stop" "stopped=$(kline_after "$stop" 'scale deployment dispatch --replicas 0')" "reads=$reads" "posted=$(kline_after "$reads" 'swap-index.json')" \
  "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
grep -qxF "$swap_failed_line" "$fake/runner/work/steps/shape/swap-dispatch-5d9c-r2.log" ||
  fail "the replacement pod's log is not in swap-dispatch-5d9c-r2.log in the runner: $(ls "$fake/runner/work/steps/shape")"
jq -e '[.[].name] == ["hour", "drain", "swap_index"] and .[2].logs == "swap-" and .[2].ends == "planned_stop"
  and ([.[2].pods[] | select(.pod == "dispatch-5d9c") | .stopped_at | strings] | length) == 1 and any(.[2].pods[]; .pod == "dispatch-5d9c-r2")' "$fake/kept-periods.json" >/dev/null ||
  fail "item 4's periods do not end with the swap's, its killed pod's stop planned: $(cat "$fake/kept-periods.json" 2>/dev/null)"
pass "the swap starts the head's servers again, puts main's index back from its SQL file, its 2 hours counted from there, replays with no schedule for 100 minutes and kills a Dispatch pod at 5 minutes; it ends at the replacement's first failure line, stopping the replay before the reads and the post, cut with the build's lower bound, and item 4 keeps its period with the killed pod's planned stop"
}

part_shape_swap_index_first() {

local up rec
swap_setup
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-swap-index-first
run_cluster_fake_clock shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$fda" --swap-index first-commands
((RC == 0)) || fail "shape with the swap's first commands exited $RC: $(cat "$tmp/out")"
rec=$fake/runner/work/steps/shape/swap-index.json
jq -e --arg r "$swap_main_read" '.mode == "first-commands" and .ended == "first_commands" and (.cut | not) and .index_back.read == $r and .index_back.ok
  and (.search_items_search | endswith("USING gin (search) WITH (fastupdate=off)")) and .replay_stopped_at == null' "$rec" >/dev/null ||
  fail "the swap's first commands did not post the servers' start, main's index back and pg_get_indexdef with no replay: $(cat "$rec" 2>/dev/null)"
! grep -q '^replay-mix-swap-index ' "$fake/runner-starts" || fail "the swap's first commands ran a replay: $(grep '^replay-mix-' "$fake/runner-starts")"
up=$(kline_after "$(kline '/work/loadgen judge-input ')" 'scale deployment dispatch --replicas 1')
in_order "up=$up" "index-back=$(kline '/work/swap-index.sql')" "stopped=$(kline_after "$up" 'scale deployment dispatch --replicas 0')" \
  "reads=$(kline "pg_get_indexdef(to_regclass('public.search_items_search'))")" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
jq -e '[.[].name] == ["hour", "drain", "swap_index"]' "$fake/kept-periods.json" >/dev/null || fail "item 4 kept no period of the swap's first commands: $(cat "$fake/kept-periods.json" 2>/dev/null)"
pass "the dry run's host runs the swap's first commands with no replay: the head's servers up, main's index put back, then pg_get_indexdef, and posts what they read"
}

# swap_unit KIND BODY: BODY run in a shell that sources cluster.sh as the shape run at its swap, on
# the fake's clock, the fake's runner and kubectl; its last line printed.
swap_unit() {
  local kind=$1 body=$2 run_dir=$tmp/root-swap-unit-$1
  rm -rf -- "$run_dir" && mkdir -p "$run_dir/steps/shape" "$run_dir/logs" "$run_dir/tmp" "$fake/runner/work/steps/shape" "$fake/runner/work/steps/swap-index"
  (
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-swap RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
    printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
    copy_is_ours() { :; }
    dispatch_replicas() { echo 'dispatch 1'; }
    printf '%s\n' "$clock_start" >"$fake/clock"
    now() { printf %s "$(<"$fake/clock")"; }
    swap_kind=$kind
    eval "$body"
  ) 2>&1 | tail -n1 || :
}

part_shape_swap_index_servers() {

local kind got want bad flags
for kind in not-ready built ready; do
  reset_fake
  [ "$kind" = not-ready ] || after_hour_ready_pods
  [ "$kind" != built ] ||
    printf '%s\n' 'time=2026-12-22T10:00:01Z level=INFO msg="dispatch: the search indexes are missing; this process builds them in the background now that it is ready"' >"$fake/followlog.dispatch-5d9c"
  # shellcheck disable=SC2016 # the body's variables are the sourcing shell's
  got=$(swap_unit "$kind" '
    sleep() {
      [ "$1" = "$SWAP_POLL_SECONDS" ] || { command sleep "$1"; return; }
      printf "%s\n" "$(($(<"$FAKE_DIR/clock") + $1))" >"$FAKE_DIR/clock"
      [ "$swap_kind" = built ] || return 0
      local try
      for ((try = 0; try < 300; try++)); do
        ! grep -qs "builds them" "$RUN_DIR"/steps/shape/swap-*.log || break
        command sleep 0.1
      done
    }
    SWAP_SCALE_UP_S=$(now)
    swap_servers_ready
    after_hour_streams_stop
    printf "%s|%s|%s\n" "${SWAP_ENDED:-none}" "$(($(now) - SWAP_SCALE_UP_S))" "$SWAP_WHY"')
  case $kind in
    not-ready) want='server_not_ready|9[0-5][0-9]|*was ready within the start'"'"'s own bound, 900 s from the scale-up*' ;;
    built) want='server_built|*|*the search indexes are missing; this process builds them*' ;;
    ready) want='none|30|' ;;
  esac
  # shellcheck disable=SC2053 # want is a pattern
  [[ $got == $want ]] || fail "the swap's servers' start ($kind) ended '$got', want '$want'"
done
reset_fake
mkdir -p "$fake/runner/work/steps/swap-index" && printf 'skip: a run waits for a place (1 of them), which this run frees by ending\n' >"$fake/runner/work/steps/swap-index/answer"
# shellcheck disable=SC2016
got=$(swap_unit skip 'sleep() { printf "%s\n" "$(($(<"$FAKE_DIR/clock") + $1))" >"$FAKE_DIR/clock"; }; swap_ask; printf "%s|%s\n" "$?" "$SWAP_NOT_RUN"')
[[ $got == '1|the campaign answered: a run waits for a place (1 of them), which this run frees by ending' ]] && [ -s "$fake/runner/work/steps/swap-index/asked" ] &&
  [ "$(cat "$fake/runner/work/steps/current")" = swap-index ] || fail "the swap's ask answered skip gave '$got', its ask or its current step unwritten"
rm -f -- "$fake/runner/work/steps/swap-index/answer"
# shellcheck disable=SC2016
got=$(swap_unit unanswered 'sleep() { printf "%s\n" "$(($(<"$FAKE_DIR/clock") + $1))" >"$FAKE_DIR/clock"; }; swap_ask; printf "%s|%s\n" "$?" "$SWAP_NOT_RUN"')
[[ $got == '1|the campaign gave no answer within 3600 s of its ask' ]] || fail "the swap's unanswered ask gave '$got'"
for kind in main other; do
  reset_fake
  # shellcheck disable=SC2016 # the body's variables are the sourcing shell's
  got=$(swap_unit "$kind" '
    copy_guard() { :; }
    sql_pod_up() { RESTORE_POD=restore-x; }
    restore_delete() { :; }
    kube() { :; }
    sql_pod_psql() {
      printf "%s\n" "$(($(<"$FAKE_DIR/clock") + 1180))" >"$FAKE_DIR/clock"
      printf "%s\n" "Timing is on." "Time: 1180123.456 ms (19:40.123)"
      if [ "$swap_kind" = main ]; then echo "$SWAP_MAIN_READ"; else echo "CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)|t"; fi
    }
    SWAP_SCALE_UP_S=$(($(now) - 900))
    swap_index_back
    printf "%s|%s|%s|%s\n" "$((SWAP_BOUND_END_S - SWAP_SCALE_UP_S))" "$((SWAP_BACK_END_S - SWAP_BACK_START_S))" "${SWAP_ENDED:-none}" "$SWAP_PSQL_TIMES"')
  want='8100|1180|none|["Time: 1180123.456 ms (19:40.123)"]'
  [ "$kind" = main ] || want='8100|1180|index_back_failed|["Time: 1180123.456 ms (19:40.123)"]'
  [ "$got" = "$want" ] || fail "putting main's index back ($kind) after a 900 s servers' start gave '$got', want '$want': its bound counted from its own start, psql's times and its read checked"
done
shape_start_by_setup
reuse_at "$built" "$ready"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-swap-index-refusals
for bad in "--swap-index all|--swap-index 'all' is neither swap nor first-commands" "--swap-index swap|--swap-index swap needs --swap-index-bytes" \
  "--swap-index swap --swap-index-bytes 0|--swap-index-bytes '0' is not a whole number of bytes above 0" \
  "--swap-index first-commands --swap-index-bytes 5|--swap-index-bytes belongs to --swap-index swap" "--swap-index-bytes 5|--swap-index-bytes belongs to --swap-index swap" \
  "--swap-index swap --swap-index-bytes 5|--swap-index swap needs --hub-claim-bytes"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$da" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(tail -n 3 "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]/#first/control-delay}" --delete-after "$da" --fault-delay 'GET /api/v1/search=2s' --swap-index first-commands
{ ((RC != 0)) && grep -qF -- "--swap-index runs on a first or second run, never a control (--run-kind control-delay)" "$tmp/out"; } ||
  fail "shape took --swap-index on the head's 2 s-delay control: $(tail -n 3 "$tmp/out")"
no_create || fail "a refused --swap-index created something"
pass "the swap goes on only once each server is ready and has logged no build; a server not ready within the start's own bound, or one that logs a build, ends the swap with that cause before its bound; a skip or no answer within its bound runs no swap and says why; main's index goes back with its read checked and the 2 hours counted from its own start, not the servers'; --swap-index is refused but as swap with its bytes and claims or first-commands with none, on a first or second run"
}

part_shape_swap_index_ends() {

local kind got want lo
for kind in failed built bound store yield replay-end; do
  reset_fake
  rm -f -- "$fake/runner/work/steps/swap-index/window-end"
  # shellcheck disable=SC2016 # the body's variables are the sourcing shell's
  got=$(swap_unit "$kind" '
    start=$(now)
    sleep() {
      local t=$(($(<"$FAKE_DIR/clock") + $1))
      printf "%s\n" "$t" >"$FAKE_DIR/clock"
      ((t >= start + 1800)) || return 0
      case $swap_kind in
        failed) printf "%s\n" "$swap_start_line" "$swap_failed_line" "$swap_retry_line" "$swap_built_line" >"$RUN_DIR/steps/shape/swap-dispatch-5d9c-r2.log" ;;
        built) printf "%s\n" "$swap_start_line" "$swap_built_line" >"$RUN_DIR/steps/shape/swap-dispatch-5d9c-r2.log" ;;
        store) hub_store_stop nats-0 107374182400 96636764160 ;;
        yield) : >"$FAKE_DIR/runner/work/steps/swap-index/yield" ;;
      esac
    }
    after_hour_pods() { echo "[]"; }
    SWAP_POLL_SECONDS=120
    printf "%s\n" swap-index >"$RUN_DIR/$HUB_STORE_CUT_STEP"
    SWAP_BOUND_END_S=$((start + 7200)) REPLAY_WINDOW_END_S=$((start + 9000))
    [ "$swap_kind" != replay-end ] || REPLAY_WINDOW_END_S=$((start + 3600))
    swap_watch swap-index || :
    printf "%s %s %s|%s|%s\n" "$SWAP_ENDED" "$((SWAP_STOPPED_S - start))" "$([ -e "$RUN_DIR/$HUB_STORE_STOP" ] && echo stopped || echo running)" "$SWAP_START_LINE" "$SWAP_FAIL_LINE$SWAP_END_LINE"')
  case $kind in
    failed) want=build_failed lo=1800 ;;
    built) want=built lo=1800 ;;
    bound) want=bound lo=7200 ;;
    store) want=hub_store lo=1800 ;;
    yield) want=yield lo=1800 ;;
    replay-end) want=replay_end lo=3600 ;;
  esac
  read -r -a rec <<<"${got%%|*}"
  [ "${rec[0]:-}" = "$want" ] && ((${rec[1]:-0} >= lo && ${rec[1]:-0} < lo + 120)) && [ "${rec[2]:-}" = running ] ||
    fail "the swap's watch ($kind) ended '$got', want $want within two looks of $lo s, the run not stopped"
  case $kind in
    failed) [ "${got#*|}" = "$swap_start_line|$swap_failed_line" ] || fail "the swap ended at a failure line other than the first, or kept no start line: $got" ;;
    built) [ "${got#*|}" = "$swap_start_line|$swap_built_line" ] || fail "the swap that ended at the build's end line kept '$got'" ;;
  esac
  [ -e "$fake/runner/work/steps/swap-index/window-end" ] && [ "$(grep -c 'touch /work/steps/swap-index/window-end' "$fake/kubectl.log")" = 1 ] ||
    fail "the swap's watch ($kind) did not stop its replay by its window-end file, once"
done
pass "the swap's replay stops by its window-end file at the build's end line, at its first failure line though the retry then built, at its 2 hours' bound, at the store watch's cut, which stops nothing else of the run, at its yield file and at its replay's end"
}

reuse_at() {
  jq -n --arg s "$(date -u -d '-8 hour' +%Y-%m-%dT%H:%M:%SZ)" --arg b "$1" --arg r "$2" '{schema: 1, copy_id: "copy-20261219T030000Z",
    finished_at: "2026-12-20T05:00:00Z", source: {kind: "dump", snapshot_time: $s, build_started_at: $b}, ready_at: $r}' >"$reuse"
}

shape_start_by_setup() {
  part=start1 prep=${cloudsql_prefix}prep1-a1b2c3 reuse=$tmp/start-by-copy.json unready=$tmp/start-by-copy-unready.json
  inst=$(scratch_full "$part")
  local start_kinds=$tmp/start-graph-kinds.json
  printf '{"bounds":{"issue":{"key":"issue","column":"embedding_prefix","predicate":"kind = '"'"'issue'"'"'","bound":5100,"large_when":">="}}}\n' >"$start_kinds"
  start_args=(--prepared "$prep" --instance-part "$part" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --warmup 30m "${embed_args[@]}"
    --graph-bound 'ask_part>10000' --graph-bound 'comment_block>10000' --graph-bound 'document_block>10000' --graph-bound 'issue>=5100'
    --graph-bound 'message_block>10000' --graph-kinds "$start_kinds" --wave 1 --run-kind first --drop-neighbours)
  built=$(date -u -d '-6 hour' +%Y-%m-%dT%H:%M:%SZ) ready=$(date -u -d '-4 hour' +%Y-%m-%dT%H:%M:%S.250Z) by=$(date -u -d '+20 hour' +%Y-%m-%dT%H:%M:%SZ)
  da=$(delete_after 6)
  fda=$(date -u -d "@$((clock_start + 6 * 3600))" +%Y-%m-%dT%H:%M:%SZ)
  fbuilt=$(date -u -d "@$((clock_start - 7200))" +%Y-%m-%dT%H:%M:%SZ) fready=$(date -u -d "@$((clock_start - 3600))" +%Y-%m-%dT%H:%M:%S.250Z)
  fby=$(date -u -d "@$((clock_start - 1))" +%Y-%m-%dT%H:%M:%SZ)
  export FAKE_FAST_SLEEP='70 30 10'
  scratch_env "$inst"
}

shape_start_by_late_copy() {
  reuse_at "$fbuilt" "$fready"
  jq '.source.kind = "seed"' "$reuse" >"$reuse.seed" && mv -- "$reuse.seed" "$reuse"
}

part_shape_start_by() {

local bad flags
shape_start_by_setup
reuse_at "$built" "$ready"
jq 'del(.ready_at)' "$reuse" >"$unready"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-start-by
for bad in "--start-by 2026-12-22T10:00:00+01:00|--start-by '2026-12-22T10:00:00+01:00' is not" \
  "--start-by $built|--start-by $built is before the copy's ready time $ready" \
  "--start-by $by --copy-ready-at $by|shape takes no --copy-ready-at" "--start-by $by --copy-build-start $built|shape takes no --copy-build-start"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$da" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]/#$reuse/$unready}" --delete-after "$da" --start-by "$by"
{ ((RC != 0)) && grep -qF -- "--reuse-copy '$unready' names no ready_at" "$tmp/out"; } || fail "shape took --start-by on a copy.json that names no ready time: $(cat "$tmp/out")"
no_create || fail "a refused shape created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape ran the tool: $(cat "$fake/scratch-sql-calls")"

run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$da" --data-cache --start-by "$by"
((RC == 0)) || fail "shape on time for its --start-by exited $RC: $(cat "$tmp/out")"
jq -e --arg b "$built" --arg r "$ready" --arg s "$by" '.copy_build_started_at == $b and .copy_ready_at == $r and .copy_source_kind == "dump" and .start_by == $s
  and .run_started_at == "2026-12-22T10:00:00Z" and .late == false' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the copy's build start, ready time and source's kind as its copy.json gives them, --start-by and the replay's warm-up start: $(jq -c '{copy_build_started_at, copy_ready_at, copy_source_kind, start_by, run_started_at, late}' "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF -- " -deadline $by " "$fake/graph-runs" && grep -q '^replay-mix-shape ' "$fake/runner-starts" ||
  fail "the measured graph wait is not bound at --start-by $by, or the replay did not run: $(cat "$fake/graph-runs" 2>/dev/null)"
! grep -qF -- '-unindexed-documents' "$fake/runner-starts" ||
  fail "a run on a dump's copy leaves documents without their block index: $(grep -F -- '-unindexed-documents' "$fake/runner-starts")"
pass "shape takes the copy's build start and ready time from its --reuse-copy copy.json alone (no --copy-build-start or --copy-ready-at): it refuses a malformed --start-by by name, one before the copy's ready time, and one on a copy.json that names no ready time; records both times as the copy.json gives them, --start-by and the measured replay's warm-up start in shape.json; and bounds the measured graph wait at --start-by"
}

part_shape_start_by_passed() {

shape_start_by_setup
shape_start_by_late_copy
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-start-by-passed
run_cluster_fake_clock shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$fda" \
  --start-by "$fby" --pause-after-measured --pause-max 1m
((RC == 75)) || fail "shape past its --start-by exited $RC, not 75: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" && [ ! -s "$fake/graph-runs" ] && ! grep -qF 'run -source mix' "$fake/kubectl.log" ||
  fail "a run past its --start-by waited for the graphs or started its replay: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
grep -A8 -- '^reuse-seed-finish ' "$fake/runner-starts" | grep -qF -- ' -unindexed-documents 4 -timeout ' ||
  fail "a run on a seed's copy waits for the four documents that no server indexes: $(grep -A8 -- '^reuse-seed-finish ' "$fake/runner-starts")"
jq -e --arg b "$fbuilt" --arg r "$fready" --arg s "$fby" --argjson lo "$clock_start" --argjson hi "$(<"$fake/clock")" \
  '.late.cause == "own_steps" and .late.start_by == $s and (.late.at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))
  and (.late.at | fromdateiso8601) >= $lo and (.late.at | fromdateiso8601) <= $hi
  and .copy_build_started_at == $b and .copy_ready_at == $r and .copy_source_kind == "seed" and .start_by == $s and .run_started_at == null and .void_step == null' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json of a run past its --start-by does not record it late from its own steps, when ($clock_start to $(<"$fake/clock") on the clock) and --start-by: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qxE "shape [^ ]+ instance.json" "$fake/job-files-runs" && grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" &&
  jq -e '.replay_start == null' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a run past its --start-by did not ship instance.json, then verbs.json, shape.json and run.json with no replay start: $(cat "$fake/job-files-runs")"
jq -e '.pause.skipped == true and .pause.max_s == 60 and (.pause | has("start") or has("ended_by") | not)' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  ! grep -qF ':/work/steps/paused' "$fake/kubectl.log" && ! grep -qF 'test -e /work/steps/resume' "$fake/kubectl.log" ||
  fail "a run past its --start-by, which has no measured step, paused after it (/work/steps/paused written or resume looked for), or shape.json's pause does not say it skipped: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "a run past its --start-by did not run down and delete its clone: $(scratch_verbs)"
pass "a run past --start-by before its replay starts no graph wait and no replay, records late {cause: own_steps, at, start_by} and no pause, ships its records, runs down, deletes its clone and exits 75"
}

shape_start_by_graph() {
  local end_case=$1 gby graph_late
  shape_start_by_setup
  shape_start_by_late_copy
  gby=$(date -u -d "@$((clock_start + 3600))" +%Y-%m-%dT%H:%M:%SZ)
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-start-by-$end_case
  graph_late=""
  [ "$end_case" != deadline ] || graph_late=shape
  FAKE_GRAPH_LATE=$graph_late FAKE_GRAPH_TAKES=7200 run_cluster_fake_clock shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" \
    --delete-after "$fda" --start-by "$gby"
  ((RC == 75)) || fail "shape whose graph wait ended past its --start-by ($end_case) exited $RC, not 75: $(cat "$tmp/out")"
  grep -qF -- " -deadline $gby " "$fake/graph-runs" ||
    fail "the measured graph wait ($end_case) is not bound at --start-by $gby: $(cat "$fake/graph-runs" 2>/dev/null)"
  ! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" && ! grep -qF 'run -source mix' "$fake/kubectl.log" ||
    fail "a run whose graph wait ended past its --start-by ($end_case) started its replay: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
  jq -e --arg s "$gby" --argjson lo $((clock_start + 7200)) --argjson hi "$(<"$fake/clock")" \
    '.late.cause == "own_steps" and .late.start_by == $s and (.late.at | fromdateiso8601) >= $lo and (.late.at | fromdateiso8601) <= $hi
    and (has("late_step") | not) and .void_step == null and .run_started_at == null' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
    fail "shape.json of a run whose graph wait ended past its --start-by ($end_case) does not record it late from its own steps at the wait's end ($((clock_start + 7200)) to $(<"$fake/clock") on the clock): $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
  grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" &&
    grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" ||
    fail "a run whose graph wait ended past its --start-by ($end_case) did not ship the wait's files, then verbs.json, shape.json and run.json: $(cat "$fake/job-files-runs")"
  [ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] && [ ! -f "$fake/lock.json" ] ||
    fail "a run whose graph wait ended past its --start-by ($end_case) did not run down and delete its clone: $(scratch_verbs)"
}

part_shape_start_by_walkable() {

shape_start_by_graph walkable
pass "a run whose graph wait ends walkable past --start-by starts no replay, records late {cause: own_steps, at, start_by} at the wait's end, ships its records, runs down, deletes its clone and exits 75"
}

part_shape_start_by_deadline() {

shape_start_by_graph deadline
pass "a run whose graph wait reaches its deadline at --start-by starts no replay, records late {cause: own_steps, at, start_by} at the wait's end, ships its records, runs down, deletes its clone and exits 75"
}

part_derive() {

local part=hyper1 inst prep=${cloudsql_prefix}prep1-a1b2c3 run_dir bad flags da
inst=$(scratch_full "$part")
da=$(delete_after 30)
local derive_core=(--prepared "$prep" --instance-part "$part" --delete-after "$da" "${tool_args[@]}")
local derive_base=("${derive_core[@]}" --shapes n4-48,n4-48-pd)
local derive_args=("${derive_base[@]}" --prod-address "$cloudsql_prod_addr" --tier db-custom-N4-48-393216 --storage-type HYPERDISK_BALANCED
  --iops 60000 --throughput 1200)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive FAKE_FAST_SLEEP='300 70 30 10'
scratch_env "$inst"
for bad in "|--prod-address <ip> is required" "--prod-address $cloudsql_prod_addr --db-host 10.1.1.1|derive takes no --db-host" \
  "--prod-address $cloudsql_prod_addr --variant-sql $replay_mix_file|derive takes no --variant-sql" \
  "--prod-address $cloudsql_prod_addr --flag shared_buffers=50GB|keeps Cloud SQL's default shared_buffers" \
  "--prod-address $cloudsql_prod_addr --zone us-central1-a|--zone is create's alone" \
  "--prod-address $cloudsql_prod_addr --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on|derive takes no --dispatch-env" \
  "--prod-address $cloudsql_prod_addr --mix $replay_mix_file|derive takes no --mix"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "derive took '${bad%%|*}': $(cat "$tmp/out")"
done
for bad in "--shapes|--shapes needs a value" "--shapes N4|--shapes NAME[,NAME...] is required" \
  "--shapes n4,|--shapes NAME[,NAME...] is required" "--shapes n4,n4|--shapes 'n4,n4' names a shape twice"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_core[@]}" --prod-address "$cloudsql_prod_addr" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "derive took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]/#$part/Bad_Part}"
{ ((RC != 0)) && grep -qF -- "PART 'Bad_Part' is not" "$tmp/out"; } || fail "derive took a PART that is no part of an instance's name: $(cat "$tmp/out")"
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" --prepared "$prep" --instance-part "$part" "${tool_args[@]}" --prod-address "$cloudsql_prod_addr"
{ ((RC != 0)) && grep -qF -- '--delete-after <time> is required' "$tmp/out"; } || fail "derive took no --delete-after: $(cat "$tmp/out")"
search_index_records "$prep"
for bad in "$tmp/prepare-failed.json|the copy $prep's prepare.json ($tmp/prepare-failed.json) breaks the search index rule: the search index build failed: time=2026-12-22T09:01:40Z" \
  "$tmp/prepare-foreign.json|the copy $prep's prepare.json ($tmp/prepare-foreign.json) breaks the search index rule: search_items_search is CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off), which does not end with USING gin (project_key, kind, search) WITH (fastupdate=off)" \
  "$tmp/prepare-next.json|breaks the search index rule: search_items_search_next is left" \
  "$tmp/prepare-old.json|breaks the search index rule: search_items_search_old is left" \
  "$tmp/no-prepare.json|--prepare-record '$tmp/no-prepare.json' is not a file"; do
  run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}" --prepare-record "${bad%%|*}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "derive cloned the copy of the prepare record ${bad%%|*}: $(cat "$tmp/out")"
done
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}" --search-index-fix dispatch://example/comment/search-index-fix
{ ((RC != 0)) && grep -qF -- '--search-index-fix belongs to --prepare-record' "$tmp/out"; } || fail "derive took --search-index-fix with no --prepare-record: $(cat "$tmp/out")"
no_create || fail "a refused derive created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused derive ran the tool: $(cat "$fake/scratch-sql-calls")"

LOADTEST_JOB_DEADLINE_SECONDS=172800 run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}" --prepare-record "$tmp/prepare-kept.json"
((RC == 0)) || fail "derive exited $RC: $(cat "$tmp/out")"
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "migrate-probe.yaml 3600
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 9900" ] ||
  fail "a derive in a run-job Job did not give its runner and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(scratch_verbs)" = "clone $prep $part $da
set $inst --tier db-custom-N4-48-393216 --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200" ] ||
  fail "derive's tool calls are not the clone and the set alone, keeping the clone: $(scratch_verbs)"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the clone by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
in_order "clone=$(awk '$2 == "clone" { print $1 }' "$fake/scratch-sql-calls")" "set=$(awk '$2 == "set" { print $1 }' "$fake/scratch-sql-calls")" \
  "up=$(kline 'apply --server-side')" "guard=$(kline "-c runner -- sh -c DSN_DBNAME=")" \
  "snapshot=$(kline "select record->>'snapshot_time' from loadtest_restore.source")" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" \
  "checkpoint=$(kline 'CHECKPOINT')" "frozen-at=$(kline "select to_char(now() at time zone 'UTC'")" \
  "job-files=$(kline 'shift 2; exec /work/loadgen job-files')" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
[ "$(grep -c 'VACUUM (FREEZE, ANALYZE)\|CHECKPOINT' "$fake/pod-calls")" = 2 ] || fail "derive did not freeze and checkpoint dispatch once each: $(cat "$fake/pod-calls")"
grep -qE "^derive [^ ]+ instance.json derive.json$" "$fake/job-files-runs" || fail "derive's job-files does not ship instance.json and derive.json: $(cat "$fake/job-files-runs")"
[ ! -e "$fake/mark-ready-runs" ] && [ ! -e "$fake/runner/work/copy/copy.json" ] ||
  fail "derive wrote a copy's ready time: $(cat "$fake/mark-ready-runs" "$fake/runner/work/copy/copy.json" 2>/dev/null)"
jq -e --arg p "$prep" --arg i "$inst" '.prepared == $p and .instance.name == $i and .instance.tier == "db-custom-N4-48-393216"
  and .database_size_bytes == 10737418240 and [.steps[].step] == ["clone", "set", "up", "vacuum", "checkpoint"]
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and .dump_snapshot == "2026-12-19T03:00:00.123456Z" and .finished_at == ([.steps[] | select(.step == "checkpoint")][0].ended_at)
  and .disk_type == "HYPERDISK_BALANCED" and .shapes == ["n4-48", "n4-48-pd"]
  and .frozen_at >= ([.steps[] | select(.step == "checkpoint")][0].ended_at) and (.frozen_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\\.[0-9]{3}Z$"))' \
  "$fake/runner/work/steps/derive/derive.json" >/dev/null ||
  fail "derive.json lacks the source, the clone, the size, a step's times, the dump's snapshot, finished_at, the disk type, --shapes, or frozen_at, the copy server's now() once the checkpoint ended: $(cat "$fake/runner/work/steps/derive/derive.json" 2>/dev/null)"
grep -qF "derive: the instance $inst holds the copy derived from $prep until $da" "$tmp/out" && grep -qF "derive: the copy $prep's prepare.json ($tmp/prepare-kept.json) keeps the search index rule" "$tmp/out" ||
  fail "derive did not name the clone it keeps, or the prepare record whose rule it held: $(cat "$tmp/out")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$run_dir" ||
  fail "the clone's password is on a command line or in a recorded file"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive-failed
FAKE_SCRATCH_CLONES_LOST=2 FAKE_GUARD=broker run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}" --prepare-record "$tmp/prepare-failed.json" \
  --search-index-fix dispatch://example/comment/search-index-fix
((RC == 1)) || fail "derive whose guard refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'the copy target guard refused' "$tmp/out" || fail "derive's stop does not say the guard refused: $(cat "$tmp/out")"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" || fail "derive froze a copy its guard refused: $(cat "$fake/pod-calls")"
[ ! -f "$fake/lock.json" ] || fail "the failed derive did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "the failed derive does not name the clone's delete command: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1,2 | paste -sd';')" = "clone $prep;delete $inst;clone $prep;delete $inst;clone $prep;set $inst" ] ||
  fail "derive did not delete each clone Cloud SQL lost and ask again, or the failed derive deleted the clone a person reads: $(scratch_verbs)"
grep -qF "'code': 'INTERNAL'" "$tmp/out" || fail "derive does not say what Cloud SQL answered to a lost clone: $(cat "$tmp/out")"
grep -qF "derive: the copy $prep's prepare.json ($tmp/prepare-failed.json) breaks the search index rule: the search index build failed" "$tmp/out" &&
  grep -qF "it is cloned for INFRA-7302's fix dispatch://example/comment/search-index-fix" "$tmp/out" ||
  fail "derive given INFRA-7302's fix did not clone the copy whose prepare record breaks the rule, naming both: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive-lost
FAKE_SCRATCH_CLONES_LOST=3 run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}" --prepare-record "$tmp/prepare-kept.json"
((RC == 1)) || fail "derive whose three clones Cloud SQL lost exited $RC, not 1: $(cat "$tmp/out")"
[ "$(scratch_verbs | grep -c '^clone ')" = 3 ] && ! grep -q 'apply --server-side' "$fake/kubectl.log" || fail "derive with no clone went on: $(scratch_verbs)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive-lost-stays
FAKE_SCRATCH_CLONES_LOST=1 FAKE_SCRATCH_SQL_FAIL=delete run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}" --prepare-record "$tmp/prepare-kept.json"
((RC == 1)) || fail "derive whose lost clone could not be deleted exited $RC, not 1: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1,2 | paste -sd';')" = "clone $prep;delete $inst" ] ||
  fail "derive asked for another clone beside one that it could not delete: $(scratch_verbs)"
grep -qF "the instance $inst stands until $da" "$tmp/out" && grep -qF -- "delete $inst" "$tmp/out" ||
  fail "derive's stop does not name the instance that is left, its last time and the command that deletes it: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive-lost-unread
FAKE_SCRATCH_CLONES_LOST=1 FAKE_SCRATCH_LOG_LOST=1 run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}" --prepare-record "$tmp/prepare-kept.json"
((RC == 1)) && [ "$(scratch_verbs | cut -d' ' -f1,2 | paste -sd';')" = "clone $prep" ] ||
  fail "derive exited $RC and asked for another clone though it could not read whether the failed one left an instance: $(scratch_verbs)"

pass "derive clones the prepared instance, sets its shape, brings the copy up on it behind its guard, reads the dump's snapshot the clone holds, freezes and checkpoints, reads the copy server's now() as frozen_at, ships instance.json and derive.json (with dump_snapshot, finished_at, frozen_at, disk_type and --shapes) and no copy.json, writes no ready time, runs down and keeps the clone until its delete-after; it refuses a missing, malformed or repeated --shapes; a refused guard stops it before the freeze and leaves the clone with its delete command; it takes no --variant-sql; it clones a copy whose --prepare-record keeps the search index rule, refuses by name one whose build failed, whose search_items_search is not the head's definition or that left search_items_search_next or search_items_search_old, before the tool runs, and clones it given INFRA-7302's fix (--search-index-fix)"
}

calibrate_setup() {
  part=cal32 nprofile=$tmp/calibrate-profile.json nschema=$tmp/calibrate-schema.json another=$tmp/calibrate-another.json
  stranger=$tmp/calibrate-stranger.json unsized=$tmp/calibrate-unsized.json stopped=$tmp/calibrate-stopped.json bare=$tmp/calibrate-bare.json windowless=$tmp/calibrate-windowless.json
  another_windowless=$tmp/calibrate-another-windowless.json gzipped=$tmp/calibrate-profile.json.gz
  inst=$(scratch_full "$part")
  da=$(delete_after 30)
  printf '%s\n' '{"schema": 1, "hour": "2026-11-30T22:00:00Z", "multiple": 10, "groups": [{"name": "broker"}, {"name": "daemons"}],
  "databases": [{"name": "broker", "relations": [{"name": "secrets", "kind": "table", "bytes": 21474836480}]},
    {"name": "legion_infra", "relations": [{"name": "events", "kind": "table", "bytes": 32212254720}]}],
  "trial_window": {"start_minute": 17, "minutes": 20}}' >"$nprofile"
  printf '{"schema": 1, "databases": [{"name": "broker", "tables": []}]}\n' >"$nschema"
  gzip -nc "$nprofile" >"$gzipped"
  jq '.databases[].relations = []' "$nprofile" >"$unsized"
  jq 'del(.trial_window)' "$nprofile" >"$windowless"
  nprofile_sha=$(sha256sum <"$nprofile" | cut -d' ' -f1)
  jq --arg s "$nprofile_sha" '. + {setting: {trials: [{file: "trial-cpu.json", sha256: "abcd", profile_sha256: $s}], databases: [
    {name: "broker", reads_cost: 0.9, reads_calls: 2, cpu_of_target: 0.99949},
    {name: "legion_infra", reads_cost: 1.26671, reads_calls: 1.10049, cpu_of_target: 1.02451}]}}
    | .trial_window = {start_minute: 40, minutes: 10}' "$nprofile" >"$another"
  jq '.setting.trials += [{file: "other-cpu.json", sha256: "ef01", profile_sha256: "0000"}]' "$another" >"$stranger"
  # A setting holds each statement of each trial. One argument holds 128 KiB on Linux and under 1 MB on
  # gVisor, so this one is past both.
  jq '{stop: "legion_infra: its reads cost 1.267 of production'"'"'s", setting}
    | .setting.trials[0].databases = {legion_infra: [range(30000) | {hash: tostring, calls: ., mean_ms: 1.5}]}' "$another" >"$stopped"
  jq '{setting}' "$another" >"$bare"
  jq 'del(.trial_window)' "$another" >"$another_windowless"
  cal_core=(--instance-part "$part" --delete-after "$da" "${tool_args[@]}" --neighbour-profile "$nprofile" --neighbour-schema "$nschema"
    --prod-address "$cloudsql_prod_addr")
  cal_args=("${cal_core[@]}" --tier db-custom-32-212992 --profile-wait 30m)
  export FAKE_FAST_SLEEP='70 30 10'
  scratch_env "$inst"
}

part_calibrate() {

local run_dir bad flags cal_json i
calibrate_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate
for bad in "--db-host 10.1.1.1|calibrate takes no --db-host" "--edition ENTERPRISE_PLUS|calibrate takes no --edition" \
  "--storage-gb 500|calibrate takes no --storage-gb" "--flag track_io_timing=off|calibrate sets track_io_timing on by itself" "--profile-wait 30m --flag max_wal_size|is not NAME=VALUE" "--profile-wait 30m --flag shared_buffers=1|give no --flag shared_buffers" \
  "--mix $replay_mix_file|calibrate takes no --mix" "--dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on|calibrate takes no --dispatch-env" \
  "--neighbour-start-minute 39|calibrate takes no --neighbour-start-minute" \
  "--profile-wait 2x|--profile-wait '2x' is not a whole number of s, m or h" "--profile-wait 30m --warmup 1x|--warmup '1x' is not a whole number of s, m or h" \
  "--profile-wait 30m --neighbour-conns 0|--neighbour-conns '0' is not a whole number above 0"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-32-212992 "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "calibrate took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-16-106496 --profile-wait 30m
{ ((RC != 0)) && grep -qF -- "--tier 'db-custom-16-106496' is not one of production's series" "$tmp/out"; } ||
  fail "calibrate took a tier outside production's series: $(cat "$tmp/out")"
for bad in "--tier|--tier TIER is required" "--profile-wait|--profile-wait D is required" "--neighbour-profile|--neighbour-profile FILE is required" \
  "--neighbour-schema|--neighbour-profile needs --neighbour-schema FILE" "--instance-part|--instance-part PART is required" \
  "--delete-after|--delete-after <time> is required" "--prod-address|--prod-address <ip> is required"; do
  flags=()
  for ((i = 0; i < ${#cal_args[@]}; i++)); do
    if [ "${cal_args[i]}" = "${bad%%|*}" ]; then i=$((i + 1)); else flags+=("${cal_args[i]}"); fi
  done
  run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "calibrate took no ${bad%%|*}: $(cat "$tmp/out")"
done
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]/#$nprofile/$unsized}"
{ ((RC != 0)) && grep -qF -- "holds no relation's size" "$tmp/out"; } || fail "calibrate sized a disk from a profile that holds no size: $(cat "$tmp/out")"
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]/#$nprofile/$windowless}"
{ ((RC != 0)) && grep -qF -- "names no trial_window" "$tmp/out"; } || fail "calibrate took a profile that names no minutes for the trial: $(cat "$tmp/out")"
write_lock lt-20261201t000000-beef "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC != 0)) && grep -qF 'holds the lock of run lt-20261201t000000-beef' "$tmp/out"; } || fail "calibrate created an instance while another run held the namespace: $(cat "$tmp/out")"
rm -f -- "$fake/lock.json"
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster calibrate --namespace "$ns" --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" "${cal_args[@]}"
{ ((RC != 0)) && grep -qF 'up: --storage-class is required' "$tmp/out" && grep -qF 'so no scratch instance was made' "$tmp/out"; } ||
  fail "calibrate in a Job did not refuse flags up does not take before it made its instance (exit $RC): $(cat "$tmp/out")"
no_create || fail "a refused calibrate created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused calibrate ran the tool: $(cat "$fake/scratch-sql-calls")"

LOADTEST_JOB_DEADLINE_SECONDS=172800 FAKE_CALIBRATE_PROFILE=$nprofile run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}" --flag max_wal_size=16384
((RC == 0)) || fail "calibrate exited $RC: $(cat "$tmp/out")"
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "migrate-probe.yaml 3600
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 9900" ] ||
  fail "a calibrate in a run-job Job did not give its runner and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(scratch_verbs)" = "create $part $da --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 72 --flag track_io_timing=on --flag max_wal_size=16384
delete $inst" ] || fail "calibrate's tool calls are not the create at the tier, Enterprise, zonal, PD-SSD of 72 GB with track_io_timing on, and the instance's delete: $(scratch_verbs)"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the instance by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
in_order "create=$(head -n1 "$fake/scratch-sql-calls" | cut -d' ' -f1)" "up=$(kline 'apply --server-side')" "guard=$(kline '-check-target -restore-create')" \
  "statements=$(kline 'create extension if not exists pg_stat_statements')" "schema=$(kline 'calibrate/neighbour-schema.json')" \
  "seed=$(kline '/work/loadgen neighbour-seed')" "trial=$(kline ' -start-minute 17 -minutes 20 ')" \
  "trial-shipped=$(awk '/job-files/ && /neighbour-trial\.json/ { print NR; exit }' "$fake/kubectl.log")" "paused=$(kline '/work/steps/calibrate/paused')" \
  "profile-wait=$(kline 'test -e /work/steps/calibrate/profile.json')" \
  "whole=$(awk '/neighbour-drive/ && /-profile \/work\/steps\/calibrate\/neighbour-profile-2\.json/ { print NR; exit }' "$fake/kubectl.log")" \
  "shipped=$(awk '/job-files/ && /calibrate\.json/ { print NR; exit }' "$fake/kubectl.log")" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" \
  "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
grep -A6 -- '^sh -c DSN_DBNAME=postgres$' "$fake/guard-runs" | grep -qF -- '/work/loadgen copy -check-target -restore-create -target cloudsql' ||
  fail "the target guard did not run on the instance's postgres with -restore-create: $(cat "$fake/guard-runs" 2>/dev/null)"
grep -qxF 'psql postgres create extension if not exists pg_stat_statements' "$fake/pod-calls" ||
  fail "pg_stat_statements was not made on postgres: $(cat "$fake/pod-calls")"
cmp -s "$nprofile" "$fake/runner/work/steps/calibrate/neighbour-profile.json" && cmp -s "$nschema" "$fake/runner/work/steps/calibrate/neighbour-schema.json" ||
  fail "the neighbour profile and schemas were not staged in the runner"
# shellcheck disable=SC2016
grep -qxF 'DSN_DBNAME=postgres' "$fake/neighbour-runs" &&
  grep -qF "/work/loadgen neighbour-seed -dsn-file \"\$f\" -profile /work/steps/calibrate/neighbour-profile.json -schema /work/steps/calibrate/neighbour-schema.json -instance $inst -prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix -out /work/steps/calibrate/neighbour-seed.json" "$fake/neighbour-runs" ||
  fail "loadgen neighbour-seed did not run on the instance's postgres with the profile, the schemas, the instance, production's address and the prefix: $(cat "$fake/neighbour-runs" 2>/dev/null)"
# shellcheck disable=SC2016
grep -A8 -- '^calibrate-trial ' "$fake/runner-starts" | grep -qxF 'DSN_DBNAME=postgres' &&
  grep -A8 -- '^calibrate-trial ' "$fake/runner-starts" | grep -qE '^/work/loadgen neighbour-drive -dsn-file "\$f" -profile /work/steps/calibrate/neighbour-profile\.json -start-minute 17 -minutes 20 -full-minute -warmup 1800s -duration 3180s -conns 64 -out /work/steps/calibrate/neighbour-trial\.json( sh)?$' ||
  fail "the trial did not run the whole load on the instance's postgres with the profile as given for the warm-up, a full minute to open on, the minutes of its trial_window and 2 min on 64 connections: $(grep -A8 -- '^calibrate-' "$fake/runner-starts")"
# shellcheck disable=SC2016
grep -A8 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qxF 'DSN_DBNAME=postgres' &&
  grep -A8 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qE '^/work/loadgen neighbour-drive -dsn-file "\$f" -profile /work/steps/calibrate/neighbour-profile-2\.json -full-minute -warmup 1800s -duration 5580s -conns 64 -out /work/steps/calibrate/neighbour\.json( sh)?$' &&
  cmp -s "$nprofile" "$fake/runner/work/steps/calibrate/neighbour-profile-2.json" ||
  fail "the hour did not run on the trial's own profile, handed in again: $(grep -A8 -- '^calibrate-' "$fake/runner-starts")"
grep -qE "^calibrate [^ ]+ instance\.json neighbour-seed\.json neighbour-trial\.json$" "$fake/job-files-runs" &&
  grep -qE "^calibrate [^ ]+ neighbour\.json calibrate\.json$" "$fake/job-files-runs" ||
  fail "calibrate's job-files does not ship the instance, the seed and the trial's records at the pause, then the hour's and calibrate.json: $(cat "$fake/job-files-runs")"
[ ! -e "$fake/runner/work/steps/calibrate/paused" ] || fail "calibrate left its pause file in the runner"
cal_json=$fake/runner/work/steps/calibrate/calibrate.json
jq -e --arg i "$inst" --arg ps "$nprofile_sha" '.instance == $i
  and .tier == "db-custom-32-212992" and .relations_bytes == 53687091200 and .storage_gb == 72
  and [.steps[].step] == ["create", "up", "guard", "pg-stat-statements", "neighbour-seed", "drive-trial", "profile-wait", "drive-whole"]
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")) and .started_at <= .ended_at)
  and .warmup_s == 1800 and .trial_start_minute == 17 and .trial_minutes == 20 and .trial_duration_s == 3180 and .duration_s == 5580 and .conns == 64 and .profile_wait_s == 1800
  and .trial_profiles_sha256 == [$ps] and .whole_profile_sha256 == $ps and .stop == null and .track_io_flag.after == "on"
  and .flags == [{name: "track_io_timing", flag: "on", setting: "on"}, {name: "max_wal_size", flag: "16384", setting: "16384"}]' "$cal_json" >/dev/null ||
  fail "calibrate.json lacks the instance, its tier, the disk sized from the profile, a step's times in order, the drives' settings, --profile-wait, each profile's sha256 or the instance's flags beside the database's settings: $(cat "$cal_json" 2>/dev/null)"
[ ! -f "$fake/lock.json" ] || fail "calibrate did not run down"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$fake/neighbour-runs" "$run_dir" ||
  fail "the instance's password is on a command line or in a recorded file"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-keep
FAKE_CALIBRATE_PROFILE="$another $another" run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]/#$nprofile/$gzipped}" --keep-instance
((RC == 0)) || fail "calibrate on a gzipped profile, handed another profile made from its trial, then that one again, exited $RC: $(cat "$tmp/out")"
# shellcheck disable=SC2016
grep -A8 -- '^calibrate-trial-2 ' "$fake/runner-starts" | grep -qE '^/work/loadgen neighbour-drive -dsn-file "\$f" -profile /work/steps/calibrate/neighbour-profile-2\.json -start-minute 40 -minutes 10 -full-minute -warmup 1800s -duration 2580s -conns 64 -out /work/steps/calibrate/neighbour-trial-2\.json( sh)?$' &&
  cmp -s "$another" "$fake/runner/work/steps/calibrate/neighbour-profile-2.json" ||
  fail "the trial did not run again on the other profile over that profile's own trial_window: $(grep -A8 -- '^calibrate-' "$fake/runner-starts")"
# shellcheck disable=SC2016
grep -A8 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qE '^/work/loadgen neighbour-drive -dsn-file "\$f" -profile /work/steps/calibrate/neighbour-profile-3\.json -full-minute -warmup 1800s -duration 5580s -conns 64 -out /work/steps/calibrate/neighbour\.json( sh)?$' &&
  cmp -s "$another" "$fake/runner/work/steps/calibrate/neighbour-profile-3.json" ||
  fail "the hour did not run on the second trial's profile, handed in again: $(grep -A8 -- '^calibrate-' "$fake/runner-starts")"
[ "$(wc -l <"$fake/calibrate-handed")" = 2 ] ||
  fail "the pause after the second trial did not wait for a profile of its own: $(cat "$fake/calibrate-handed")"
in_order "trial=$(kline ' -start-minute 17 -minutes 20 ')" "paused=$(awk '/ cp .*calibrate\/paused / { print NR; exit }' "$fake/kubectl.log")" \
  "second-trial=$(kline ' -start-minute 40 -minutes 10 ')" "second-shipped=$(awk '/job-files/ && /neighbour-trial-2\.json/ { print NR; exit }' "$fake/kubectl.log")" \
  "paused-again=$(awk '/ cp .*calibrate\/paused / && ++n == 2 { print NR; exit }' "$fake/kubectl.log")" \
  "whole=$(awk '/neighbour-drive/ && /-profile \/work\/steps\/calibrate\/neighbour-profile-3\.json/ { print NR; exit }' "$fake/kubectl.log")"
grep -qE "^calibrate [^ ]+ neighbour-trial-2\.json$" "$fake/job-files-runs" && grep -qE "^calibrate [^ ]+ neighbour\.json calibrate\.json$" "$fake/job-files-runs" ||
  fail "calibrate did not ship the second trial at its pause, then the hour: $(cat "$fake/job-files-runs")"
jq -e --arg ps "$nprofile_sha" --arg as "$(sha256sum <"$another" | cut -d' ' -f1)" '.trial_profiles_sha256 == [$ps, $as] and .whole_profile_sha256 == $as
  and .trial_start_minute == 40 and .trial_minutes == 10 and .trial_duration_s == 2580
  and [.steps[].step][-5:] == ["drive-trial", "profile-wait", "drive-trial-2", "profile-wait", "drive-whole"]' "$cal_json" >/dev/null ||
  fail "calibrate.json does not name the profile of each trial and of the hour, the last trial's minutes and each trial's and pause's step: $(cat "$cal_json" 2>/dev/null)"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = create ] && [ ! -f "$fake/lock.json" ] ||
  fail "calibrate --keep-instance deleted the instance or did not run down: $(scratch_verbs)"
grep -qF -- "instance --namespace $ns --instance-prefix $cloudsql_prefix --tool-configmap $tool_configmap --tool-key $tool_key delete $inst" "$tmp/out" ||
  fail "calibrate --keep-instance does not name the instance's delete command: $(cat "$tmp/out")"
pass "calibrate refuses each flag it does not take by name, a tier outside production's series, each missing required flag, each malformed value and a profile with no sizes or no minutes for the trial, all before the tool runs; it creates the instance at the tier (Enterprise, zonal, PD-SSD for the profile's sizes with 30% free, track_io_timing on), brings up the runner on it opening nothing, runs the target guard on its postgres, makes pg_stat_statements there, stages the schemas and the profile and seeds the neighbour databases, drives a trial of the whole load for the warm-up and the minutes that the profile's trial_window names, each window opening on a full minute, ships it with the instance and the seed, and pauses for the issue pod's profile: the trial's own, handed in again, starts the hour on it, and another made from that trial runs the trial again on it, over its own trial_window, ships that and pauses for a new one; it ships the hour's records and calibrate.json, runs down and deletes the instance (kept with --keep-instance); its runner and SQL pods take a run-job Job's deadline"
}

part_calibrate_profile_stops() {

calibrate_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-no-profile
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-32-212992 --profile-wait 30s
{ ((RC == 1)) && grep -qF 'reached /work/steps/calibrate/profile.json within 30s' "$tmp/out"; } ||
  fail "calibrate with no profile by --profile-wait exited $RC or does not say so: $(cat "$tmp/out")"
! grep -q '^calibrate-whole ' "$fake/runner-starts" || fail "calibrate drove the hour with no profile handed in"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "calibrate with no profile did not run down and delete the instance: $(scratch_verbs)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-dead-runner
FAKE_RUNNER_ENDED="Failed OOMKilled" run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC == 1)) && grep -qF 'ended (Failed OOMKilled) while it waited for the profile' "$tmp/out"; } ||
  fail "calibrate whose runner died in its pause exited $RC or does not say so: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] || fail "calibrate whose runner died in its pause did not delete the instance: $(scratch_verbs)"

local broken=$tmp/calibrate-broken.json bad
printf '{"databases": [' >"$broken"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-refused
FAKE_CALIBRATE_PROFILE="$broken $stranger $bare $another_windowless $nprofile" run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
((RC == 0)) || fail "calibrate handed four files it cannot take, then its trial's profile, exited $RC: $(cat "$tmp/out")"
for bad in "does not read as a JSON object" "ran the profile 0000, not $nprofile_sha" "is no profile: it holds no database" "names no trial_window"; do
  grep -F "/work/steps/calibrate/profile.json is not taken" "$tmp/out" | grep -qF -- "$bad" || fail "calibrate does not say that a handed-in file $bad: $(cat "$tmp/out")"
done
! grep -q '^calibrate-trial-2 ' "$fake/runner-starts" || fail "calibrate drove a trial on a file it cannot take"
grep -q '^calibrate-whole ' "$fake/runner-starts" && cmp -s "$nprofile" "$fake/runner/work/steps/calibrate/neighbour-profile-2.json" ||
  fail "calibrate did not drive the hour on the trial's profile, handed in after four files it refused: $(cat "$fake/runner-starts")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-leftover
mkdir -p "$fake/runner/work/steps/calibrate"
cp -- "$nprofile" "$fake/runner/work/steps/calibrate/profile.json"
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-32-212992 --profile-wait 30s
{ ((RC == 1)) && ! grep -q '^calibrate-whole ' "$fake/runner-starts"; } ||
  fail "calibrate took a file that was in the runner before its pause as the answer to it: exit $RC: $(cat "$tmp/out")"

local by_hand=$tmp/calibrate-by-hand.json reason file cal_json=$fake/runner/work/steps/calibrate/calibrate.json
printf '{"stop": "no ruling on the reads of legion_infra within 20 minutes"}\n' >"$by_hand"
for file in "$stopped" "$by_hand"; do
  reason=$(jq -r .stop "$file")
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-stop-$(basename "$file" .json)
  FAKE_CALIBRATE_PROFILE=$file run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
  { ((RC == 1)) && grep -qF "stops before its hour: $reason" "$tmp/out"; } ||
    fail "calibrate handed the stop $file exited $RC or does not say why: $(cat "$tmp/out")"
  ! grep -q '^calibrate-whole ' "$fake/runner-starts" || fail "calibrate drove the hour after the stop $file"
  grep -qE "^calibrate [^ ]+ calibrate\.json$" "$fake/job-files-runs" ||
    fail "calibrate handed the stop $file did not ship calibrate.json: $(cat "$fake/job-files-runs")"
  jq -e --arg r "$reason" --slurpfile f "$file" --arg ps "$nprofile_sha" '.stop == {reason: $r, setting: $f[0].setting} and .trial_profiles_sha256 == [$ps] and .whole_profile_sha256 == null and [.steps[].step][-2:] == ["drive-trial", "profile-wait"]' "$cal_json" >/dev/null ||
    fail "calibrate.json does not record the stop $file, its setting, its trial and no hour: $(cat "$cal_json" 2>/dev/null)"
  [ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] && [ ! -f "$fake/lock.json" ] ||
    fail "calibrate handed the stop $file did not run down and delete the instance: $(scratch_verbs)"
  [ "$file" = "$by_hand" ] || { grep -qE 'broker: .*[^0-9.]0\.9[^0-9].*[^0-9.]2[^0-9.].*[^0-9.]0\.999([^0-9]|$)' "$tmp/out" && grep -qE 'legion_infra: .*[^0-9.]1\.267[^0-9].*[^0-9.]1\.1[^0-9].*[^0-9.]1\.025([^0-9]|$)' "$tmp/out"; } ||
    fail "calibrate handed the stop $file does not print the cost and the number of each database's reads and its CPU of its target: $(cat "$tmp/out")"
done
pass "no profile by --profile-wait and a stop, with a setting or a reason alone, each end calibrate before its hour, deleting the instance; a stop is recorded in calibrate.json and shipped; a file that is no JSON object, one made from another run's trial, and one made from this one that holds neither a stop nor a database or names no minutes for its trial are each named with why, and the run waits on for the profile it can take; a file left from before the pause answers nothing"
}

part_calibrate_no_trial() {

local cal_json
calibrate_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-no-trial
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}" --no-trial
{ ((RC != 0)) && grep -qF -- "--no-trial runs the hour at once, so no pause waits for a profile: give no --profile-wait" "$tmp/out"; } ||
  fail "calibrate took --no-trial with --profile-wait: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-no-trial-runs
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-32-212992 --neighbour-conns 1 --no-trial
((RC == 0)) || fail "calibrate --no-trial exited $RC: $(cat "$tmp/out")"
[ "$(grep -c '^calibrate-' "$fake/runner-starts")" = 1 ] &&
  grep -A8 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qE '^/work/loadgen neighbour-drive -dsn-file "\$f" -profile /work/steps/calibrate/neighbour-profile\.json -full-minute -warmup 1800s -duration 5580s -conns 1 -out /work/steps/calibrate/neighbour\.json( sh)?$' ||
  fail "calibrate --no-trial did not drive the hour alone, on the profile given, on 1 connection: $(grep -A8 -- '^calibrate-' "$fake/runner-starts")"
[ -z "$(kline '/work/steps/calibrate/paused')" ] || fail "calibrate --no-trial paused"
grep -qE "^calibrate [^ ]+ instance\.json neighbour-seed\.json neighbour\.json calibrate\.json$" "$fake/job-files-runs" ||
  fail "calibrate --no-trial does not ship the instance, the seed, the hour's record and calibrate.json: $(cat "$fake/job-files-runs")"
cal_json=$fake/runner/work/steps/calibrate/calibrate.json
jq -e --arg ps "$nprofile_sha" '[.steps[].step] == ["create", "up", "guard", "pg-stat-statements", "neighbour-seed", "drive-whole"]
  and .trial_start_minute == null and .trial_minutes == null and .trial_duration_s == null and .profile_wait_s == null
  and .trial_profiles_sha256 == [] and .whole_profile_sha256 == $ps and .conns == 1 and .stop == null' "$cal_json" >/dev/null ||
  fail "calibrate.json of --no-trial names a trial or a pause, or not the hour's profile: $(cat "$cal_json" 2>/dev/null)"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "calibrate --no-trial did not run down and delete the instance: $(scratch_verbs)"
unset FAKE_FAST_SLEEP
pass "calibrate --no-trial drives the hour alone on the profile given, with no pause, and ships its records"
}

part_calibrate_run_stops() {

calibrate_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-guard
FAKE_GUARD=broker run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC == 1)) && grep -qF 'the copy target guard refused the database postgres' "$tmp/out"; } || fail "calibrate whose guard refused exited $RC or does not say so: $(cat "$tmp/out")"
[ ! -s "$fake/neighbour-runs" ] && ! grep -qF 'pg_stat_statements' "$fake/pod-calls" 2>/dev/null || fail "calibrate opened an instance its guard refused"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "calibrate whose guard refused did not run down and delete the instance: $(scratch_verbs)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-trial-failed
FAKE_CALIBRATE_PROFILE=$nprofile FAKE_RC_FAIL_JOB=calibrate-trial run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC == 1)) && grep -qF 'loadgen neighbour-drive (trial) ended with 1' "$tmp/out"; } || fail "calibrate whose trial failed exited $RC or does not say so: $(cat "$tmp/out")"
[ -z "$(kline '/work/steps/calibrate/paused')" ] && ! grep -q '^calibrate-whole ' "$fake/runner-starts" || fail "calibrate paused or drove the hour after its trial failed"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] || fail "calibrate whose trial failed did not delete the instance: $(scratch_verbs)"
unset FAKE_FAST_SLEEP
pass "a refused guard and a failed trial each stop calibrate, deleting the instance"
}

part_embed_query_delays() {

local delays=$tmp/query-delays.json name=eqd stop cp judge
printf '{"schema": 1, "delays": []}\n' >"$delays"
replay_mix_setup "$tmp/root-embed-query-delays"
run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-query-delays "$tmp/no-such-delays.json"
{ ((RC != 0)) && grep -qF -- "--embed-query-delays '$tmp/no-such-delays.json' is not a file" "$tmp/out"; } ||
  fail "replay-mix took a missing --embed-query-delays: $(cat "$tmp/out")"
[ ! -d "$run_dir/steps/$name" ] || fail "a refused replay-mix made its step directory"
run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-query-delays "$delays"
((RC == 0)) || fail "replay-mix --embed-query-delays exited $RC: $(cat "$tmp/out")"
cmp -s "$delays" "$fake/runner/work/stub-embed/$name/query-delays" || fail "the delays were not staged in the runner"
grep -qE "^stub-embed-$name .* -query-delays /work/stub-embed/$name/query-delays " "$fake/runner-starts" ||
  fail "the stub embedder was not started with -query-delays: $(grep '^stub-embed-' "$fake/runner-starts")"
stop=$(rline2 "stub-embed-$name" 'kill -TERM') cp=$(rline "cp /work/logs/stub-embed-$name.log /work/steps/$name/stub-embed.log") judge=$(rline 'loadgen judge-input')
in_order "embed-stop=$stop" "embed-log=$cp" "judge-input=$judge"
grep -qF -- "-mix /work/steps/$name/mix-2026-11-30.json -embed-query-delays /work/stub-embed/$name/query-delays" "$fake/judge-input-runs" ||
  fail "judge-input was not given -embed-query-delays: $(cat "$fake/judge-input-runs")"
! grep -F 'job-files' "$fake/kubectl.log" | grep -q 'stub-embed.log\|query-delays' || fail "job-files shipped the stub embedder's log or the delays"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix exited $RC: $(cat "$tmp/out")"
pass "replay-mix --embed-query-delays stages the file in the runner, starts the stub embedder with -query-delays, copies its log into the step directory after its stop and before judge-input, gives judge-input -embed-query-delays and ships neither through job-files; a missing file is refused before the step"
}

part_run_job_shape() {

local image doc cm job mountdir flag args=() before1=$tmp/rj-before-1.sql before2=$tmp/rj-before-2.sql
local -A files=([hot-set-relations]=$tmp/rj-hot.txt [graph-kinds]=$tmp/rj-kinds.json [reuse-copy]=$tmp/rj-copy.json [mix]=$tmp/rj-mix.json
  [embed-query-delays]=$tmp/rj-delays.json [neighbour-profile]=$tmp/rj-neighbour.json)
run_job_doc() {
  doc=$(PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$tmp/out") || fail "run-job did not print YAML: $(cat "$tmp/out")"
  cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
  job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
  mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
}
reset_fake
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
for flag in "${!files[@]}"; do
  printf 'the %s file\n' "$flag" >"${files[$flag]}"
  args+=("--$flag" "${files[$flag]}")
done
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- shape "${args[@]}"
((RC == 0)) || fail "run-job -- shape exited $RC: $(cat "$tmp/out")"
run_job_doc
for flag in "${!files[@]}"; do
  [ "$(jq -r --arg k "$flag" '.data[$k]' <<<"$cm")" = "$(cat "${files[$flag]}")" ] || fail "the Job's ConfigMap does not carry --$flag's bytes: $(jq -c .data <<<"$cm")"
  jq -e --arg f "--$flag" --arg p "$mountdir/$flag/${files[$flag]##*/}" '.spec.template.spec.containers[0].args | index($f) as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
    fail "the Job's --$flag arg of shape is not the mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
done
printf 'the first SQL\n' >"$before1"
printf 'the second SQL\n' >"$before2"
printf '{"schema":1,"databases":[]}\n' | gzip -n >"$tmp/rj-schema.json.gz"
files[neighbour-profile]=$tmp/rj-neighbour.json.gz
printf 'the neighbour-profile file\n' | gzip -n >"${files[neighbour-profile]}"
printf 'the mark\n' >"$tmp/rj-mark.sql"
printf 'the guard\n' >"$tmp/rj-guard.sql"
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  prepare --before-multiply-sql "$before1" --before-multiply-sql "$before2" --neighbour-profile "${files[neighbour-profile]}" --neighbour-schema "$tmp/rj-schema.json.gz" \
  --mark-sql "$tmp/rj-mark.sql" --guard-sql "$tmp/rj-guard.sql"
((RC == 0)) || fail "run-job -- prepare exited $RC: $(cat "$tmp/out")"
run_job_doc
jq -e '(.data["before-multiply-sql"] | rtrimstr("\n")) == "the first SQL" and (.data["before-multiply-sql-2"] | rtrimstr("\n")) == "the second SQL"
  and .data["mark-sql"] == "the mark\n" and .data["guard-sql"] == "the guard\n"' <<<"$cm" >/dev/null ||
  fail "the Job's ConfigMap does not carry each --before-multiply-sql under a key of its own, the neighbour files and the mark and guard: $(jq -c .data <<<"$cm")"
if jq -e '.binaryData | has("neighbour-schema")' <<<"$cm" >/dev/null; then
  jq -er '.binaryData["neighbour-schema"]' <<<"$cm" | base64 -d >"$tmp/rj-schema-mounted.json.gz" ||
    fail "the Job's ConfigMap could not mount --neighbour-schema"
else
  jq -ej '.data["neighbour-schema"]' <<<"$cm" >"$tmp/rj-schema-mounted.json.gz" ||
    fail "the Job's ConfigMap carries no --neighbour-schema"
fi
cmp -s "$tmp/rj-schema.json.gz" "$tmp/rj-schema-mounted.json.gz" ||
  fail "the Job's ConfigMap changed the gzip bytes of --neighbour-schema"
[ "$(jq -r '.binaryData["neighbour-profile"] // ""' <<<"$cm" | base64 -d | cksum)" = "$(cksum <"${files[neighbour-profile]}")" ] ||
  fail "the Job's ConfigMap does not carry the gzip bytes of --neighbour-profile: $(jq -c '{data, binaryData}' <<<"$cm")"
jq -e --arg d "$mountdir" '[.spec.template.spec.containers[0].args[] | select(startswith($d))] == [($d + "/before-multiply-sql/rj-before-1.sql"), ($d + "/before-multiply-sql-2/rj-before-2.sql"),
  ($d + "/neighbour-profile/rj-neighbour.json.gz"), ($d + "/neighbour-schema/rj-schema.json.gz"), ($d + "/mark-sql/rj-mark.sql"), ($d + "/guard-sql/rj-guard.sql")]' <<<"$job" >/dev/null ||
  fail "the Job's --before-multiply-sql, neighbour, mark and guard args are not each its own mounted path, in order: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
printf '{"name": "example-scratch-r1"}\n' >"$tmp/rj-instance.json"
mkdir -p "$tmp/rj-check" "$tmp/rj-inputs"
printf 'echo recall\n' >"$tmp/rj-check/meaning-recall-check.sh"
printf 'select 1;\n' >"$tmp/rj-inputs/meaning-recall-check.sql"
printf 'select 2;\n' >"$tmp/rj-inputs/meaning-recall-worker.sql"
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  recall --namespace dispatch-scratch --instance example-scratch-r1 --instance-file "$tmp/rj-instance.json" --command-file "$tmp/rj-check/meaning-recall-check.sh" \
  --check-input "$tmp/rj-inputs/meaning-recall-check.sql" --check-input "$tmp/rj-inputs/meaning-recall-worker.sql" --check-arg -v --check-arg sessions=4
((RC == 0)) || fail "run-job -- recall exited $RC: $(cat "$tmp/out")"
run_job_doc
jq -e '.data == {"instance-file": "{\"name\": \"example-scratch-r1\"}\n", "command-file": "echo recall\n", "check-input": "select 1;\n", "check-input-2": "select 2;\n"}' <<<"$cm" >/dev/null ||
  fail "the Job's ConfigMap does not carry recall's --instance-file, --command-file and each --check-input: $(jq -c .data <<<"$cm")"
jq -e --arg d "$mountdir" --arg i "$image" '.spec.template.spec as $p | $p.containers[0] as $c
  | [$c.args[] | select(startswith($d))] == [($d + "/instance-file/rj-instance.json"), ($d + "/command-file/meaning-recall-check.sh"),
    ($d + "/check-input/meaning-recall-check.sql"), ($d + "/check-input-2/meaning-recall-worker.sql")]
  and ([$c.args[] | select(. == "-v" or . == "sessions=4")] == ["-v", "sessions=4"])
  and $p.volumes[0].configMap.items == [{key: "instance-file", path: "instance-file/rj-instance.json"}, {key: "command-file", path: "command-file/meaning-recall-check.sh"},
    {key: "check-input", path: "check-input/meaning-recall-check.sql"}, {key: "check-input-2", path: "check-input-2/meaning-recall-worker.sql"}]
  and ([$c.env[] | select(.name == "LOADTEST_IMAGE")] == [{name: "LOADTEST_IMAGE", value: $i}])
  and ([$c.env[] | select(.name == "LOADTEST_IMAGE_REF")] == [{name: "LOADTEST_IMAGE_REF", value: $i}])' <<<"$job" >/dev/null ||
  fail "the Job's recall args are not each its mounted path, the script and its files under their own names, or the Job does not carry its image as LOADTEST_IMAGE: $(jq -c '.spec.template.spec | {args: .containers[0].args, volumes, env: .containers[0].env}' <<<"$job")"
head -c 2048 /dev/zero >"$tmp/rj-recall.test"
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  recall --namespace dispatch-scratch --instance example-scratch-r1 --instance-file "$tmp/rj-instance.json" --check-binary "$tmp/rj-recall.test"
{ ((RC != 0)) && grep -qF -- "--check-binary is a test binary" "$tmp/out" && ! grep -q 'kind: Job' "$tmp/out"; } ||
  fail "run-job took recall's --check-binary: $(cat "$tmp/out")"
run_cluster status --namespace "$ns"
pass "run-job carries shape's --hot-set-relations, --reuse-copy, --mix, --embed-query-delays and --neighbour-profile, each of prepare's --before-multiply-sql under a key of its own, its --neighbour-schema, --mark-sql and --guard-sql, and recall's --instance-file, --command-file and each --check-input in the Job's ConfigMap, each arg rewritten to its mounted path (the script and its files under their own names), gives the Job its image as LOADTEST_IMAGE and refuses recall's --check-binary"
}

part_catalog() {

local image out=$tmp/catalog/skus.json bad flags job doc created read_at deleted
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'c%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-catalog FAKE_FAST_SLEEP=5
mkdir -p "$tmp/catalog"
jq -n '{skus: [range(0; 600) | {skuId: "AAAA-BBBB-\(.)", description: "Cloud SQL for PostgreSQL: Zonal - vCPU in Americas \(.)",
  serviceRegions: ["us-west1"], pricingInfo: [{pricingExpression: {usageUnit: "h", tieredRates: [{unitPrice: {currencyCode: "USD", units: "0", nanos: 41300000}}]}}]}]}' \
  >"$fake/catalog-fixture.json"
(($(stat -c %s "$fake/catalog-fixture.json") > 49152)) || fail "the catalog fixture fits one chunk"
for bad in "--out $out|--image <ref@sha256> is required" "--image $image|--out FILE is required" \
  "--image not-a-digest --out $out|--image 'not-a-digest' is not" "--image $image --out $tmp/nowhere/skus.json|--out '$tmp/nowhere/skus.json' is in no directory" \
  "--image $image --out $out --restore-service-account Bad_SA|--restore-service-account 'Bad_SA' is not" "--image $image --out $out extra|no positional arguments"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster catalog --namespace "$ns" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "catalog took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster catalog --image "$image" --out "$out"
{ ((RC != 0)) && grep -qF -- '--namespace is required' "$tmp/out"; } || fail "catalog took no --namespace: $(cat "$tmp/out")"
no_create || fail "a refused catalog created something"

run_cluster catalog --namespace "$ns" --image "$image" --out "$out"
((RC == 0)) || fail "catalog exited $RC: $(cat "$tmp/out")"
cmp -s "$fake/catalog-fixture.json" "$out" || fail "catalog's --out is not the SKU list the Job framed: $(head -c 200 "$out" 2>/dev/null)"
job=$(awk '$1 == "create" { print $2; exit }' "$fake/catalog-events")
[[ $job =~ ^catalog-[0-9a-f]{8}$ ]] || fail "the catalog Job's name is not catalog-<4 random bytes>: $job"
doc=$(doc_of Job "$job" "$fake/created.yaml" | PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))') ||
  fail "the catalog Job is not YAML: $(cat "$fake/created.yaml")"
jq -e --arg img "$image" --arg j "$job" '.spec.template.spec as $s | $s.containers[0] as $c
  | $c.image == $img and $s.serviceAccountName == "dispatch-copy-restore" and $s.automountServiceAccountToken == true and $s.restartPolicy == "Never"
  and $s.hostAliases == [{ip: "199.36.153.8", hostnames: ["cloudbilling.googleapis.com"]}]
  and .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 900
  and .spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"
  and .spec.template.metadata.labels["dispatch-loadtest/role"] == "catalog"
  and ($c.command | .[0:2] == ["sh", "-c"] and (.[2] | test("loadgen catalog-fetch -out /tmp/catalog/catalog.json")) and (.[2] | test("loadgen job-files -step /tmp/catalog")) and .[-1] == $j)' \
  <<<"$doc" >/dev/null ||
  fail "the catalog Job is not the image's loadgen catalog-fetch and job-files under the Job's name, as the restore identity with cloudbilling.googleapis.com at Google's private address, one pod no autoscaler evicts, backoffLimit 0 and a deadline of 900 s: $doc"
created=$(awk -v j="$job" '$1 == "create" && $2 == j { print $3 }' "$fake/catalog-events")
read_at=$(kline "logs job/$job")
deleted=$(awk -v j="$job" '$1 == "delete" && $2 == j { print $3 }' "$fake/catalog-events")
in_order "create=$created" "log=$read_at" "delete=$deleted"
grep -qF 'loadgen catalog-fetch: wrote the SKUs' "$LOADTEST_CLUSTER_ROOT/catalog/$job.log" || fail "catalog did not keep the Job's log in CLUSTER_ROOT/catalog"
[ ! -f "$fake/lock.json" ] || fail "catalog took the namespace's lock"

rm -f -- "$out" "$fake/catalog-events"
run_cluster catalog --namespace "$ns" --image "$image" --out "$out" --restore-service-account other-account
((RC == 1)) || fail "catalog of a Job the Catalog refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'ended Failed, so no SKU list was written' "$tmp/out" && grep -qF '401 Unauthorized' "$tmp/out" ||
  fail "catalog's stop does not name the failed Job and its log: $(cat "$tmp/out")"
[ ! -e "$out" ] && grep -q '^delete catalog-' "$fake/catalog-events" || fail "the failed catalog wrote --out or kept its Job: $(cat "$fake/catalog-events")"

rm -f -- "$fake/catalog-events"
FAKE_CATALOG=corrupt run_cluster catalog --namespace "$ns" --image "$image" --out "$out"
((RC == 1)) || fail "catalog of a changed chunk exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'does not reassemble to its header' "$tmp/out" || fail "catalog's stop does not say the frame does not reassemble: $(cat "$tmp/out")"
[ -z "$(ls -A "$tmp/catalog")" ] && grep -q '^delete catalog-' "$fake/catalog-events" ||
  fail "the changed chunk left a file beside --out or kept its Job: $(ls -A "$tmp/catalog") $(cat "$fake/catalog-events")"
pass "catalog reads Cloud SQL's SKU list in a Job of its own (catalog-<4 random bytes>, one pod no autoscaler evicts, backoffLimit 0, 900 s) as the restore identity with cloudbilling.googleapis.com at Google's private address, reads the framed list from its log once it has ended, deletes the Job, writes --out where the frame reassembles to its header's bytes and sha256, and takes no lock; a Job the Catalog refused and a changed chunk stop it with no --out, and each flag is refused before any Job"
}

recall_setup() {
loadgen=$tmp/recall-loadgen run=lt-c1-d1-w1-r2-rc
check_version=9c1b7e04d2a3 stop_what='pass_index:search_items(project_key,kind,issue_key)'
check_sh=$tmp/recall-check/meaning-recall-check.sh check_sql=$tmp/recall-inputs/meaning-recall-check.sql
worker_sql=$tmp/recall-inputs/meaning-recall-worker.sql dup_sql=$tmp/recall-dup/meaning-recall-check.sql binary=$tmp/recall-bin/recall-test
inst_file=$tmp/recall-instance.json other_file=$tmp/recall-other.json lost_file=$tmp/recall-lost.json
want_dsn="host='10.9.8.7' port='5432' user='recall' password='${cloudsql_pw//\'/\\\'}' dbname=dispatch sslmode=require"
head_sha=$(printf 'a%.0s' {1..40}) main_sha=$(printf 'b%.0s' {1..40})
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'd%.0s' {1..64})
inst=$(scratch_full rc1) other=$(scratch_full rc2) lost=$(scratch_full rc3)
reset_fake
go build -o "$loadgen" ./loadtest
chmod +x "$loadgen"
export LOADTEST_CLUSTER_ROOT=$tmp/root-recall FAKE_FAST_SLEEP=5 LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$loadgen
export LOADTEST_RUN_NAME=$run LOADTEST_IMAGE=$image
for code in "$inst 10.9.8.7 $inst_file" "$other 10.9.8.12 $other_file" "$lost 10.9.8.13 $lost_file"; do
  read -r -a flags <<<"$code"
  jq -n --arg n "${flags[0]}" --arg a "${flags[1]}" '{name: $n, secret: ($n + "-login"), address: $a, tier: "db-custom-32-212992"}' >"${flags[2]}"
done
jq -n --arg p "$cloudsql_pw" '{user: "recall", password: $p}' >"$fake/secret.$inst-login.json"
jq -n --arg p "other-$other" '{user: "other", password: $p}' >"$fake/secret.$other-login.json"
psql_args=(--check-dsn-env COPY_DSN --check-env COPY_HOST=10.9.8.7 --check-env PROD_ADDRESS=10.0.0.9 --check-env "HEAD_SHA=$head_sha"
  --check-env "MAIN_SHA=$main_sha" --check-env COPY_MULTIPLE=10 --check-arg -v --check-arg issue_l=64 --check-arg -vissue_d=400
  --check-arg -v --check-arg ask_one=32 --check-arg -v --check-arg sessions=4)
go_args=(--check-dsn-env DISPATCH_BENCH_DATABASE_URL --check-arg '-test.run=^TestEachKindsMeaningWalkKeepsTheExactTopHundred$' --check-arg -test.timeout=150m)
recall_lines() {
  local verdict=$2 second="" m_head=$head_sha one=32
  case $2 in
    empty) return 0 ;;
    head) m_head=$(printf 'c%.0s' {1..40}) verdict=pass ;;
    depth) one=40 verdict=pass ;;
    two-pass) verdict=pass second=pass ;;
    pass-miss) verdict=pass second=miss ;;
  esac
  if [ "$1" = go ]; then
    printf '%s\n' '=== RUN   TestEachKindsMeaningWalkKeepsTheExactTopHundred'
    [ "$2" = gopass ] || recall_lines psql "$2" "$3"
    printf '%s\n' '--- PASS: TestEachKindsMeaningWalkKeepsTheExactTopHundred (812.00s)' PASS
  elif [ "$2" = none ]; then
    printf '%s\n' 'psql:/etc/recall/meaning-recall-check.sql:41: ERROR:  relation "meaning_vectors" does not exist' "E|wall_seconds|3|exit|$3"
  elif [ "$2" = refused ]; then
    printf '%s\n' 'REFUSED|input|issue_x' "E|wall_seconds|1|exit|$3"
  elif [ "$2" = refused-late ]; then
    printf '%s\n' "M|head|$head_sha|main|$main_sha|multiple|10" 'REFUSED|input|Frozen_At' "E|wall_seconds|1|exit|$3"
  elif [ "$2" = stopped ]; then
    printf '%s\n' "STOPPED|not_ready|$stop_what" "E|wall_seconds|12|exit|$3|version|$check_version"
  elif [ "$2" = exit4 ]; then
    printf '%s\n' "E|wall_seconds|12|exit|$3|version|$check_version"
  else
    printf '%s\n' 'P|0|issue:none:every,ask_part:none:one' "M|head|$m_head|main|$main_sha|multiple|10" 'N|issue|52000' \
      'K|issue|none|every|64|400|100|5000|12|3|0|0|12|0|20|20|0.9950|0.9600|halving_2|32|200|100|0.9600|0.8800|pass' \
      "K|ask_part|none|one|$one|$one|100|6590|4|1|0|0|4|0|20|20|1|0.9900|noshort|16|16|100|0.9700|0.9000|pass" \
      'D|issue|none|every|halving_2|32|200|100|20|0.9600|0.8800|missed' 'T|total|812' "V|$verdict" ${second:+"V|$second"} "E|wall_seconds|812|exit|$3"
  fi
}
recall_fixture() {
  local dsn_env=COPY_DSN args="-v issue_l=64 -vissue_d=400 -v ask_one=32 -v sessions=4" lines
  [ "$2" = psql ] || dsn_env=DISPATCH_BENCH_DATABASE_URL args='-test.run=^TestEachKindsMeaningWalkKeepsTheExactTopHundred$ -test.timeout=150m'
  lines=$(recall_lines "$2" "$3" "$4")
  mkdir -p "${1%/*}"
  {
    printf '#!/usr/bin/env bash\n'
    printf 'want=%q dsn_env=%q args=%q env=%q\n' "$want_dsn" "$dsn_env" "$args" "10.9.8.7 10.0.0.9 $head_sha $main_sha 10"
    printf '%s\n' '[ "${!dsn_env-}" = "$want" ] || { echo "recall: $dsn_env is not the DSN of the instance"; exit 97; }' \
      '[ -z "${DSN_HOST+x}${DSN_PORT+x}${DSN_USER+x}${DSN_PASSWORD+x}" ] || { echo "recall: a part of the DSN is in the env beside $dsn_env"; exit 97; }' \
      '[ "$*" = "$args" ] || { echo "recall: the args are not those given: $*"; exit 97; }'
    [ "$2" != psql ] || printf '%s\n' \
      '[ "${COPY_HOST-} ${PROD_ADDRESS-} ${HEAD_SHA-} ${MAIN_SHA-} ${COPY_MULTIPLE-}" = "$env" ] || { echo "recall: the env is not the one given"; exit 97; }' \
      'here=$(cd "$(dirname "$0")" && pwd)' \
      '[ -f "$here/meaning-recall-check.sql" ] && [ -f "$here/meaning-recall-worker.sql" ] || { echo "recall: the .sql files are not beside the script"; exit 97; }'
    [ "$3" = empty ] || printf '%s\n' 'for i in $(seq 1 250); do echo "recall line $i"; done'
    [ -z "$lines" ] || printf "cat <<'LINES'\n%s\nLINES\n" "$lines"
    printf 'exit %s\n' "$4"
  } >"$1"
}
recall_log() { { [ "$2" = empty ] || seq -f 'recall line %g' 1 250; recall_lines "$@"; }; }
mkdir -p "${check_sql%/*}" "${dup_sql%/*}"
printf 'select 1;\n' >"$check_sql"
printf 'select 2;\n' >"$worker_sql"
printf 'select 3;\n' >"$dup_sql"
recall_fixture "$check_sh" psql pass 0
recall_fixture "$binary" go pass 0
framed() {
  local head got
  head=$(awk -v r="$run" -v n="$1" '$1 == "loadtest-file" && $2 == r && $3 == n && $4 == "begin" { print $5, $6 }' "$tmp/out")
  awk -v r="$run" -v n="$1" '$1 == "loadtest-file" && $2 == r && $3 == n && $4 ~ /^[0-9]+\/[0-9]+$/ { print $5 }' "$tmp/out" | base64 -d >"$tmp/framed" || return 0
  got="$(stat -c %s "$tmp/framed") $(sha256sum <"$tmp/framed" | cut -d' ' -f1)"
  [ -z "$head" ] || [ "$head" != "$got" ] || cat -- "$tmp/framed"
}
created_doc() {
  PATH=$real_path python3 -c 'import sys,yaml,json
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d and d.get("kind") == sys.argv[2] and d["metadata"]["name"] == sys.argv[3]: print(json.dumps(d))' "$fake/created.yaml" "$1" "$2"
}
}

part_recall() {

local code bad flags job cm doc rec want_log
recall_setup
local i_ok="--instance $inst --instance-file $inst_file" c_ok="--command-file $check_sh --check-commit $head_sha --deadline 45m"
for bad in "--instance-file $inst_file $c_ok|--instance NAME is required" \
  "--instance Bad_Name --instance-file $inst_file $c_ok|--instance 'Bad_Name' is not" \
  "--instance $inst $c_ok|--instance-file FILE is required" \
  "--instance $inst --instance-file $tmp/none.json $c_ok|--instance-file '$tmp/none.json' is not a file" \
  "--instance $inst --instance-file $other_file $c_ok|--instance-file '$other_file' is not the tool's instance line of $inst" \
  "$i_ok --check-commit $head_sha --deadline 45m|--check-binary FILE or --command-file FILE is required" \
  "$i_ok --check-binary $binary $c_ok|--check-binary and --command-file are two checks" \
  "$i_ok --check-binary $tmp/none --check-commit $head_sha --deadline 45m|--check-binary '$tmp/none' is not a file" \
  "$i_ok --check-binary $binary --check-input $check_sql --check-commit $head_sha --deadline 45m|--check-input goes with --command-file" \
  "$i_ok --check-binary $binary --deadline 45m|--check-commit SHA is required" \
  "$i_ok --command-file $check_sh --deadline 45m|--check-commit SHA is required" \
  "$i_ok --command-file $check_sh --check-commit abc --deadline 45m|--check-commit 'abc' is not" \
  "$i_ok --command-file $tmp/none.sh --check-commit $head_sha --deadline 45m|--command-file '$tmp/none.sh' is not a file" \
  "$i_ok $c_ok --check-input $tmp/none.sql|--check-input '$tmp/none.sql' is not a file" \
  "$i_ok $c_ok --check-input $check_sql --check-input $dup_sql|are named meaning-recall-check.sql" \
  "$i_ok $c_ok --check-dsn-env 9X|--check-dsn-env '9X' is not" \
  "$i_ok $c_ok --check-env NOVALUE|--check-env 'NOVALUE' is not NAME=VALUE" \
  "$i_ok $c_ok --check-dsn-env COPY_DSN --check-env COPY_DSN=x|--check-env COPY_DSN is the DSN's name" \
  "$i_ok $c_ok --check-env A=1 --check-env A=2|--check-env gives A twice" \
  "$i_ok --command-file $check_sh --check-commit $head_sha|--deadline D is required" \
  "$i_ok --command-file $check_sh --check-commit $head_sha --deadline 1h30m|--deadline '1h30m' is not" \
  "$i_ok $c_ok --dry-run --ready-max 5m|--ready-max bounds a counted check's wait for its copy to be ready, which a --dry-run skips" \
  "$i_ok $c_ok --ready-max 1h30m|--ready-max '1h30m' is not" \
  "$i_ok $c_ok --image not-a-digest|--image 'not-a-digest' is not" \
  "$i_ok $c_ok extra|no positional arguments"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster recall --namespace "$ns" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "recall took '${bad%%|*}': $(cat "$tmp/out")"
done
read -r -a flags <<<"$i_ok $c_ok"
run_cluster recall --namespace "$ns" "${flags[@]}" --check-arg $'-v\nsessions=4'
{ ((RC != 0)) && grep -qF -- 'holds a line break' "$tmp/out"; } || fail "recall took a --check-arg holding a line break: $(cat "$tmp/out")"
LOADTEST_RUN_NAME='' run_cluster recall --namespace "$ns" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- '--name RUN is required' "$tmp/out"; } || fail "recall took no run name: $(cat "$tmp/out")"
LOADTEST_IMAGE='' run_cluster recall --namespace "$ns" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- '--image REF@sha256:DIGEST is required' "$tmp/out"; } || fail "recall took no image: $(cat "$tmp/out")"
LOADTEST_CLUSTER_IN_CLUSTER='' LOADTEST_CLUSTER_LOADGEN='' run_cluster recall --namespace "$ns" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- 'LOADTEST_CLUSTER_LOADGEN' "$tmp/out"; } || fail "recall took no loadgen outside in-cluster mode: $(cat "$tmp/out")"
no_create || fail "a refused recall created something"

run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$check_sh" --check-input "$check_sql" \
  --check-input "$worker_sql" --check-commit "$head_sha" --deadline 150m "${psql_args[@]}"
((RC == 0)) || fail "recall exited $RC: $(cat "$tmp/out")"
job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
cm=$(awk '$1 == "create" && $2 == "configmap" { print $3; exit }' "$fake/recall-events")
[[ $job =~ ^recall-[0-9a-f]{8}$ && $cm == "$job-command" ]] || fail "the recall Job and its ConfigMap are not recall-<4 random bytes> and its -command: $(cat "$fake/recall-events")"
grep -qxF "  name: $run-$job" "$fake/named.yaml" || fail "the recall Job does not take the run's prefix $run-"
doc=$(doc_of Job "$job" "$fake/created.yaml" | PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))') ||
  fail "the recall Job is not YAML: $(cat "$fake/created.yaml")"
jq -e --arg img "$image" --arg cm "$cm" --arg s "$inst-login" '.spec.template.spec as $p | $p.containers[0] as $c
  | .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 10800 and $c.image == $img and $p.restartPolicy == "Never"
  and $p.automountServiceAccountToken == false and ($p | has("serviceAccountName") | not)
  and .spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"
  and ([$c.env[] | .valueFrom.secretKeyRef.name // empty] | unique) == [$s]
  and ([$c.env[] | select(.value != null) | {(.name): .value}] | add) == {DSN_HOST: "10.9.8.7", DSN_PORT: "5432"}
  and $p.volumes == [{name: "command", configMap: {name: $cm}}, {name: "check", emptyDir: {}}]' <<<"$doc" >/dev/null ||
  fail "the recall Job is not one pod of --image, backoffLimit 0, --deadline's 9000 s and --ready-max's default 1800 s, no ServiceAccount token, the instance's address and login Secret alone, the check's ConfigMap and its /work/check: $doc"
jq -e --arg sh "$(cat "$check_sh")" --arg env "$(printf 'COPY_HOST=10.9.8.7\nPROD_ADDRESS=10.0.0.9\nHEAD_SHA=%s\nMAIN_SHA=%s\nCOPY_MULTIPLE=10' "$head_sha" "$main_sha")" \
  '(.data | del(.["recall.ready"])) == {"meaning-recall-check.sh": ($sh + "\n"), "meaning-recall-check.sql": "select 1;\n", "meaning-recall-worker.sql": "select 2;\n",
  "recall.args": "-v\nissue_l=64\n-vissue_d=400\n-v\nask_one=32\n-v\nsessions=4\n", "recall.env": ($env + "\n")}
  and (.data["recall.ready"] | startswith("max=1800\n"))' <<<"$(created_doc ConfigMap "$cm")" >/dev/null ||
  fail "the check's ConfigMap does not hold the script and each --check-input under its own name, the args and env a line each, and the readiness wait at --ready-max's default 1800 s: $(created_doc ConfigMap "$cm")"
in_order "configmap=$(awk -v c="$cm" '$1 == "create" && $3 == c { print $4 }' "$fake/recall-events")" \
  "job=$(awk -v j="$job" '$1 == "create" && $3 == j { print $4 }' "$fake/recall-events")" "log=$(kline "logs job/$run-$job")" \
  "delete=$(awk -v j="$job" '$1 == "delete" && $2 == "job" && $3 == j { print $4 }' "$fake/recall-events")"
grep -qE "^delete configmap $cm " "$fake/recall-events" || fail "recall did not delete the check's ConfigMap: $(cat "$fake/recall-events")"
want_log=$(recall_log psql pass 0)
[ "$(framed recall.log | sed 1d)" = "$want_log" ] && [[ $(framed recall.log | head -n1) =~ ^WAIT\|ready\|[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\|[0-9]$ ]] ||
  fail "recall did not frame the readiness wait's line and then the check's whole output as recall.log under $run: $(grep -c '^loadtest-file' "$tmp/out") framed lines, the first $(framed recall.log | head -n1)"
[ "$(cat "$fake/recall-ready-polls" 2>/dev/null)" = 1 ] && grep -qx 'order by 1, 3, 4 login=env' "$fake/psql-runs" ||
  fail "the pod did not read the copy's readiness once, with the instance's login in psql's env alone: $(cat "$fake/recall-ready-polls" 2>/dev/null) reads, $(tail -n 3 "$fake/psql-runs" 2>/dev/null)"
rec=$(framed recall.json)
jq -e --arg i "$inst" --arg sha "$(sha256sum <"$check_sh" | cut -d' ' -f1)" --arg c "$head_sha" --arg m "$main_sha" \
  --arg s1 "$(sha256sum <"$check_sql" | cut -d' ' -f1)" --arg s2 "$(sha256sum <"$worker_sql" | cut -d' ' -f1)" --arg log "$want_log" '
  .instance == $i and .command_sha256 == $sha and .exit_status == 0 and (has("passed") | not)
  and .check == {kind: "psql", sha256: $sha, server_commit: $c, inputs: [{name: "meaning-recall-check.sql", sha256: $s1}, {name: "meaning-recall-worker.sql", sha256: $s2}]}
  and .outcome == "pass" and .reason == null and .verdict == "pass" and .depths_passed == {issue_l: 64, issue_d: 400, ask_one: 32}
  and .m == {head: $c, main: $m, multiple: 10}
  and .readings[0] == {kind: "issue", case: "none", form: "every", l: 64, d: 400, ef_search: 100, crossover: 5000, slices_walked: 12, slices_exact: 3,
    walked_without_graph: 0, graphs_not_as_specified: 0, slices_reading_graph: 12, default_rows: 0, queries: 20, queries_walked: 20, mean: 0.995,
    lowest: 0.96, control: "halving_2", ctl_l: 32, ctl_d: 200, ctl_ef_search: 100, ctl_mean: 0.96, ctl_lowest: 0.88, verdict: "pass"}
  and (.readings | length) == 2 and .readings[1].kind == "ask_part" and .readings[1].walked_without_graph == 0 and .readings[1].graphs_not_as_specified == 0
  and .controls == [{kind: "issue", case: "none", form: "every", control: "halving_2", l: 32, d: 200, ef_search: 100, queries: 20, mean: 0.96, lowest: 0.88, floor: "missed"}]
  and .wrapper == {wall_seconds: 812, exit: 0} and .errors == [] and .unparsed == [] and .post == ($log | split("\n"))
  and .refused_input == null and .not_ready == null and (.ready_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$")) and .ready_waited_s < 30
  and ([.started_at, .ended_at] | all(test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))) and .took_s >= 0
  and .took_s == ((.ended_at | fromdateiso8601) - (.started_at | fromdateiso8601))
  and (.output_tail | length) == 200 and .output_tail[-1] == "E|wall_seconds|812|exit|0"' <<<"$rec" >/dev/null ||
  fail "recall.json does not record the instance, the script, its files and commit, exit 0, outcome pass from V|pass, the depths passed, the M line, each K and D line by its fields, the E line, the whole output to post and its last 200 lines: $rec"
cmp -s <(jq -S . <<<"$rec") <(jq -S . "$LOADTEST_CLUSTER_ROOT/recall/$run-$job/recall.json") || fail "recall did not keep recall.json in CLUSTER_ROOT/recall/$run-$job"
! compgen -G "$fake/*lock.json" >/dev/null || fail "recall took a lock"
! grep -qF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/created.yaml" "$fake/psql-runs" "$tmp/out" ||
  fail "the instance's password is on a command line, in a manifest or in the Job's log"
: >"$fake/recall-events"
run_cluster_fake_clock recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --check-binary "$binary" --check-commit "$head_sha" \
  --deadline 31m "${go_args[@]}" \
  --check-env CB_RECALL_ISSUE_L=64 --check-env CB_RECALL_ISSUE_D=400 --check-env CB_RECALL_ASK_ONE=32
((RC == 0)) || fail "recall of a binary exited $RC: $(cat "$tmp/out")"
job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
cm=$(awk '$1 == "create" && $2 == "configmap" { print $3; exit }' "$fake/recall-events")
in_order "job=$(awk -v j="$job" '$1 == "create" && $3 == j { print $4 }' "$fake/recall-events")" \
  "cp=$(kline "cp $binary $job-r8m2c:/work/check/recall.test -c recall")" \
  "ready=$(kline "exec $job-r8m2c -c recall -- /bin/sh -c echo '$(sha256sum <"$binary" | cut -d' ' -f1)  /work/check/recall.test' | sha256sum -c --status && chmod 0755 /work/check/recall.test && touch /work/check/ready")" \
  "log=$(kline "logs job/$run-$job")"
jq -e '(.data | del(.["recall.ready"])) == {"recall.args": "-test.run=^TestEachKindsMeaningWalkKeepsTheExactTopHundred$\n-test.timeout=150m\n", "recall.env": "CB_RECALL_ISSUE_L=64\nCB_RECALL_ISSUE_D=400\nCB_RECALL_ASK_ONE=32\n"}
  and (.data["recall.ready"] | startswith("max=1800\n"))' <<<"$(created_doc ConfigMap "$cm")" >/dev/null ||
  fail "the binary's ConfigMap does not hold its args, environment depths and readiness wait: $(created_doc ConfigMap "$cm")"
[ "$(doc_of Job "$job" "$fake/created.yaml" | awk '$1 == "activeDeadlineSeconds:" { print $2 }')" = 3660 ] ||
  fail "the binary's Job does not take --deadline's 1860 s and --ready-max's default 1800 s"
[ "$(framed recall.log | sed 1d)" = "$(recall_log go pass 0)" ] && [[ $(framed recall.log | head -n1) == "WAIT|ready|"* ]] ||
  fail "recall did not frame the readiness wait's line and the binary's whole output as recall.log"
rec=$(framed recall.json)
jq -e --arg sha "$(sha256sum <"$binary" | cut -d' ' -f1)" --arg c "$head_sha" '.check == {kind: "binary", sha256: $sha, server_commit: $c, inputs: []}
  and .command_sha256 == null and .exit_status == 0 and .outcome == "pass" and .verdict == "pass" and .depths_passed == {issue_l: 64, issue_d: 400, ask_one: 32}
  and (.readings | length) == 2 and .readings[0].kind == "issue" and .controls[0].floor == "missed" and .m.multiple == 10 and .unparsed == []' <<<"$rec" >/dev/null ||
  fail "recall.json of the binary does not record it, its commit and the readings, control and verdict of its section 4 lines: $rec"
recall_fixture "$tmp/recall-gopass/recall-test" go gopass 0
run_cluster_fake_clock recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --check-binary "$tmp/recall-gopass/recall-test" \
  --check-commit "$head_sha" --deadline 31m "${go_args[@]}"
{ ((RC == 0)) && jq -e '.outcome == "no_result" and .exit_status == 0 and .verdict == null' <<<"$(framed recall.json)" >/dev/null; } ||
  fail "a binary that printed --- PASS and no verdict line was not recorded as no result (exit $RC): $(framed recall.json)"
recall_fixture "$tmp/recall-godepth/recall-test" go depth 0
: >"$fake/recall-events"
run_cluster_fake_clock recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --check-binary "$tmp/recall-godepth/recall-test" \
  --check-commit "$head_sha" --deadline 31m "${go_args[@]}" \
  --check-env CB_RECALL_ISSUE_L=64 --check-env CB_RECALL_ISSUE_D=400 --check-env CB_RECALL_ASK_ONE=32
{ ((RC == 0)) && jq -e '.outcome == "no_result" and .exit_status == 0 and .verdict == "pass"
  and (.reason | type == "string" and contains("ask_part") and contains("40"))
  and .depths_passed == {issue_l: 64, issue_d: 400, ask_one: 32}' <<<"$(framed recall.json)" >/dev/null; } ||
  fail "a binary whose K line disagrees with its CB_RECALL depths was not recorded as no result (exit $RC): $(framed recall.json)"
: >"$fake/recall-events"
FAKE_RECALL_CP_FAIL=1 run_cluster_fake_clock recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --check-binary "$binary" \
  --check-commit "$head_sha" --deadline 31m "${go_args[@]}"
{ ((RC == 1)) && grep -qF "copying the check's binary $binary into the Job" "$tmp/out"; } || fail "recall whose copy failed exited $RC or did not say so: $(cat "$tmp/out")"
! grep -q '^loadtest-file ' "$tmp/out" || fail "recall framed a file of a binary it did not copy in"
grep -qE '^delete job recall-' "$fake/recall-events" && grep -qE '^delete configmap recall-' "$fake/recall-events" ||
  fail "recall kept the Job or the ConfigMap of a binary it did not copy in: $(cat "$fake/recall-events")"

: >"$fake/recall-events"
run_cluster recall --namespace "$ns" --instance "$lost" --instance-file "$lost_file" --command-file "$check_sh" --check-input "$check_sql" \
  --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m "${psql_args[@]}"
((RC == 0)) || fail "recall of a Job cut at its deadline exited $RC: $(cat "$tmp/out")"
jq -e '.outcome == "no_result" and .reason == "the Job was cut at its deadline" and .exit_status == null and .took_s == null and .post == []' <<<"$(framed recall.json)" >/dev/null ||
  fail "recall.json of a Job cut at its deadline does not record no result: $(framed recall.json)"
grep -qE '^delete job recall-' "$fake/recall-events" && grep -qE '^delete configmap recall-' "$fake/recall-events" ||
  fail "recall kept the Job or the ConfigMap of a Job cut at its deadline: $(cat "$fake/recall-events")"

local same_name=$tmp/recall-indexes-same-name
printf '%s\n' 'key|issues|issues_project_key_status_idx|1|project_key' 'key|issues|issues_project_key_status_idx|2|status' \
  'key|search_items|search_items_project_key_kind_expr_idx|1|project_key' 'key|search_items|search_items_project_key_kind_expr_idx|2|kind' \
  "key|search_items|search_items_project_key_kind_expr_idx|3|(author ->> 'id'::text)" \
  'key|search_items|search_items_project_key_kind_issue_key_idx|1|project_key' 'key|search_items|search_items_project_key_kind_issue_key_idx|2|kind' \
  'key|search_items|search_items_project_key_kind_issue_key_idx|3|status' \
  'key|search_items|search_items_project_key_kind_written_at_idx|1|project_key' 'key|search_items|search_items_project_key_kind_written_at_idx|2|kind' \
  'key|search_items|search_items_project_key_kind_written_at_idx|3|written_at' >"$same_name"
for spec in "polls2 2 pass" "fill 1000 search_items_fill" "same-name 0 $stop_what"; do
  read -r variant code want <<<"$spec"
  rm -f -- "$fake/recall-ready-polls" "$fake/recall-indexes" "$fake/naps.log"
  [ "$variant" != same-name ] || cp -- "$same_name" "$fake/recall-indexes"
  : >"$fake/recall-events"
  FAKE_RECALL_FILL_POLLS=$code run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$check_sh" \
    --check-input "$check_sql" --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m --ready-max 1m "${psql_args[@]}"
  ((RC == 0)) || fail "recall whose copy is ready as $variant exited $RC: $(cat "$tmp/out")"
  job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
  [ "$(doc_of Job "$job" "$fake/created.yaml" | awk '$1 == "activeDeadlineSeconds:" { print $2 }')" = 2760 ] ||
    fail "the Job of a check whose copy is ready as $variant does not take --deadline's 2700 s and --ready-max's 60 s"
  [ "$(cat "$fake/recall-ready-polls" 2>/dev/null)" = 3 ] && [ "$(grep -c ' 30$' "$fake/naps.log" 2>/dev/null)" = 2 ] ||
    fail "the pod did not read the copy's readiness three times, 30 s apart, as $variant: $(cat "$fake/recall-ready-polls" 2>/dev/null) reads, naps $(cat "$fake/naps.log" 2>/dev/null)"
  rec=$(framed recall.json)
  if [ "$variant" = polls2 ]; then
    [ "$(framed recall.log | sed 1d)" = "$want_log" ] && [[ $(framed recall.log | head -n1) == "WAIT|ready|"*"|60" ]] &&
      jq -e '.outcome == "pass" and .not_ready == null and (.ready_at | type) == "string" and .ready_waited_s == 60' <<<"$rec" >/dev/null ||
      fail "the check did not run once its copy was ready at the third read, 60 s in: $(framed recall.log | head -n1) $rec"
  else
    [ "$(framed recall.log)" = "WAIT|not_ready|$want|60" ] &&
      jq -e --arg w "$want" '.outcome == "no_result" and .reason == "not ready after 1m" and .not_ready == $w and .ready_at == null
        and .ready_waited_s == 60 and .exit_status == 124 and .verdict == null and .post == []' <<<"$rec" >/dev/null ||
      fail "a copy not ready as $variant within --ready-max did not end with no check run, not ready after 1m, naming $want: $(framed recall.log) $rec"
  fi
done

rm -f -- "$fake/recall-ready-polls" "$fake/recall-indexes"
: >"$fake/recall-events"
run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$check_sh" --check-input "$check_sql" \
  --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m --dry-run "${psql_args[@]}"
((RC == 0)) || fail "recall --dry-run exited $RC: $(cat "$tmp/out")"
job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
cm=$(awk '$1 == "create" && $2 == "configmap" { print $3; exit }' "$fake/recall-events")
[ "$(doc_of Job "$job" "$fake/created.yaml" | awk '$1 == "activeDeadlineSeconds:" { print $2 }')" = 2700 ] &&
  jq -e '.data | has("recall.ready") | not' <<<"$(created_doc ConfigMap "$cm")" >/dev/null && [ ! -e "$fake/recall-ready-polls" ] &&
  [ "$(framed recall.log)" = "$want_log" ] &&
  jq -e '.outcome == "pass" and .ready_at == null and .ready_waited_s == null and .not_ready == null' <<<"$(framed recall.json)" >/dev/null ||
  fail "recall --dry-run waited for the copy, or its Job is not bound by --deadline's 2700 s alone: $(cat "$fake/recall-ready-polls" 2>/dev/null) reads, $(framed recall.json)"
pass "recall runs the recall check in a Job of its own (the run's prefix, recall-<4 random bytes>, one pod of --image, backoffLimit 0, --deadline over two hours and --ready-max) with no ServiceAccount token and the instance's DSN alone under --check-dsn-env: the psql reference beside its --check-input files under their own names with its args and env, or a test binary the pod waits for until recall has copied it in and checked its sha256; a counted check starts only once the pod, with the instance's login in psql's env, reads every 30 s the fill done and each pass index by its key columns, never its name, and a copy not ready within --ready-max runs no check; a --dry-run skips the wait; it frames recall.json (the check's kind, sha256, commit and files, the depths passed, the outcome pass from the one verdict line, no result for a binary with no verdict line, a copy not ready or a cut Job, not_ready, ready_at and ready_waited_s, each M, K, D and E line by its fields and what to post) and recall.log under the run's name, takes no lock and puts the password on no command line; each flag, another instance's line, a binary with no commit, a check with no deadline and a dry run given --ready-max among them, is refused before any Job"
}

part_recall_variants() {

local spec variant code want dry rec
recall_setup


for spec in "miss 0 miss" "no_proof 0 control_never_falls" "invalid 0 invalid" "none 3 no_result" "head 0 no_result" "depth 0 no_result" "empty 0 no_result" \
  "refused 3 no_result" "refused-late 3 no_result" "two-pass 0 no_result" "pass-miss 0 no_result" "maybe 0 no_result" \
  "stopped 4 setup_stop dry" "stopped 4 no_result" "exit4 4 no_result dry"; do
  read -r variant code want dry <<<"$spec"
  recall_fixture "$tmp/recall-$variant/meaning-recall-check.sh" psql "$variant" "$code"
  : >"$fake/recall-events"
  run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$tmp/recall-$variant/meaning-recall-check.sh" \
    --check-input "$check_sql" --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m ${dry:+"--dry-run"} "${psql_args[@]}"
  ((RC == 0)) || fail "recall of a check that ends $variant exited $RC: $(cat "$tmp/out")"
  rec=$(framed recall.json)
  jq -e --arg w "$want" --argjson x "$code" --arg v "$variant" --arg dry "$dry" --arg stop "$stop_what" --arg e4 "E|wall_seconds|12|exit|4|version|$check_version" \
    --arg ver "$check_version" '.outcome == $w and .exit_status == $x
    and (if $v == "none" then .reason == "the check exited 3" and .verdict == null and .readings == []
           and .post == ["psql:/etc/recall/meaning-recall-check.sql:41: ERROR:  relation \"meaning_vectors\" does not exist", "E|wall_seconds|3|exit|3"]
           and .errors == [.post[0]]
         elif $v == "head" then (.reason | test("^its M line is not the run the check was given: head c{40} where a{40} was given$"))
         elif $v == "depth" then .reason == "readings at depths other than those passed: ask_part none one at L 40, D 40"
         elif $v == "empty" then .reason == "no M line names the head, main and multiple the check ran with" and .post == []
           and (.output_tail | length) == 1 and (.output_tail[0] | startswith("WAIT|ready|"))
         elif $v == "refused" then .reason == "the check exited 3" and .refused_input == "issue_x" and .unparsed == []
         elif $v == "refused-late" then .reason == "the check exited 3" and .refused_input == "Frozen_At" and .unparsed == []
         elif $v == "two-pass" or $v == "pass-miss" then .reason == "2 verdict lines, where the check prints one" and .verdict == null and (.readings | length) == 2
         elif $v == "maybe" then .reason == "the verdict \"maybe\" is none of pass, miss, no_proof and invalid" and .verdict == "maybe" and (.readings | length) == 2
         elif $v == "stopped" and $dry != "" then .reason == null and .not_ready == $stop and .verdict == null and .post == [$e4]
           and .wrapper == {wall_seconds: 12, exit: 4, version: $ver} and .unparsed == [] and .ready_at == null and .ready_waited_s == null
         elif $v == "stopped" then .reason == ("the check stopped at setup on a copy the readiness wait found ready: STOPPED|not_ready|" + $stop)
           and .not_ready == $stop and .post == [$e4] and .unparsed == [] and .ready_waited_s < 30
         elif $v == "exit4" then .reason == "the check exited 4 with 0 STOPPED|not_ready lines, where its setup stop prints one" and .not_ready == null
           and .post == [$e4]
         else .reason == null and .verdict == $v and (.readings | length) == 2 end)' <<<"$rec" >/dev/null ||
    fail "recall.json of a check that ends $variant (exit $code${dry:+, a dry run}) does not record the outcome $want: $rec"
  grep -qE '^delete job recall-' "$fake/recall-events" || fail "recall kept the Job of a check that ends $variant"
done

pass "recall.json of a psql check records its outcome from the one verdict line, setup_stop for a dry run's setup stop, and no result with its reason for a non-zero exit, a counted copy's setup stop, another head, another depth, no verdict, two verdict lines and a verdict word other than the four, with the error lines and what to post; recall deletes each check's Job"
}

part_shape_window() {

local open got
for open in 1800 2460; do
  reset_fake
  rm -f -- "$tmp/window-kills" "$tmp/window-naps"
  mkdir -p "$fake/runner/work/steps/shape"
  got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod
    printf '%s\n' "$clock_start" >"$fake/clock"
    window_meta() {
      local s=0001-01-01T00:00:00Z e=0001-01-01T00:00:00Z
      if (($(<"$fake/clock") >= clock_start + open)); then
        s=$(date -u -d "@$((clock_start + open))" +%Y-%m-%dT%H:%M:%S.123456789Z) e=$(date -u -d "@$((clock_start + open + 3600))" +%Y-%m-%dT%H:%M:%S.123456789Z)
      fi
      jq -n --arg st "$(date -u -d "@$clock_start" +%Y-%m-%dT%H:%M:%SZ)" --arg s "$s" --arg e "$e" '{start: $st, window_start: $s, window_end: $e}' \
        >"$fake/runner/work/steps/shape/meta.json"
    }
    now() { printf %s "$(<"$fake/clock")"; }
    sleep() {
      printf '%s\n' "$1" >>"$tmp/window-naps"
      printf '%s\n' "$(($(<"$fake/clock") + $1))" >"$fake/clock"
      window_meta
    }
    replay_arm_kill() { printf '%s\n' "$(now)" >>"$tmp/window-kills"; }
    replay_logs_follow() { :; }
    window_meta
    RUN_DIR=$tmp/root-window/lt-20261222t101010-beef
    OPT=([kill-at]=31m [kill]=dispatch-pod [warmup]=7200s)
    REPLAY_WARMUP_MIN=1800s REPLAY_WARMUP_END_FILE=/work/steps/shape/warmup-done PREWARM_STEP=""
    REPLAY_START_S=$clock_start REPLAY_WINDOW_START_S=$((clock_start + 7200)) REPLAY_WINDOW_END_S=$((clock_start + 7200 + 3600))
    replay_mix_arms_fire shape
    printf '%s %s\n' "$((REPLAY_WINDOW_START_S - clock_start))" "$((REPLAY_WINDOW_END_S - clock_start))"
  ) || fail "the measured replay's timed arms on a window that opened at $open s failed"
  [ "$got" = "$open $((open + 3600))" ] ||
    fail "after the arms the window is '$got' s from the replay's start, not the one that opened, $open to $((open + 3600)), as meta.json gives it"
  [ "$(cat "$tmp/window-kills" 2>/dev/null)" = "$((clock_start + open + 60))" ] ||
    fail "the arm 60 s past --warmup did not fire once, 60 s into the window that opened at $open s: it fired at $(paste -sd' ' "$tmp/window-kills" 2>/dev/null) (the replay started at $clock_start), its naps $(paste -sd' ' "$tmp/window-naps" 2>/dev/null)"
done
pass "with a warm-up that ends at a file, the measured replay's timed arm past --warmup fires that far into the window loadgen run opened, as its meta.json gives it once written, early (the file there at the least warm-up) or later, not into the planned window, and the window's end that bounds a prewarm step's graph wait is that window's"
}

part_shape_past_60() {

local p60_id p60_out
for p60_id in stop restart; do
  p60_out=$({
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    OPT=([prewarm]=restart,stop,restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs [prewarm-duration]=1m [prewarm-at]=30s [prewarm-past-60]=$p60_id
      [prewarm-past-60-size]=3m [prewarm-scope-bytes]=1 [warmup]=1800s)
    shape_prewarm_opts && echo "taken $SHAPE_PAST_60"
  } 2>&1) || true
  [ "$(tail -n1 <<<"$p60_out")" = "taken $p60_id" ] || fail "shape refused the prewarm step $p60_id as the step past 60 minutes: $p60_out"
done

shape_past_60_kinds prewarm-late prewarm-early yield

local ustep=prewarm-restart ujob=graphs-warm-prewarm-restart uat kind rec got run_dir
for kind in before graph replay; do
  reset_fake
  run_dir=$tmp/root-unjudged/$kind
  rm -rf -- "$run_dir" "$tmp/unjudged-arms"
  mkdir -p "$run_dir/steps/$ustep" "$fake/runner/work/steps/$ustep"
  uat=2400
  [ "$kind" != before ] || uat=600
  got=$(
    export FAKE_GRAPH_HOLD=$ustep FAKE_RC_UNTIL_STOP=1
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-unjudged RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
    printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
    copy_is_ours() { :; }
    printf '%s\n' "$clock_start" >"$fake/clock"
    now() { printf %s "$(<"$fake/clock")"; }
    u_step=$ustep u_at=$((clock_start + uat))
    sleep() {
      local t=$(($(<"$fake/clock") + $1))
      printf '%s\n' "$t" >"$fake/clock"
      ((t < u_at)) || : >"$fake/runner/work/steps/$u_step/yield"
    }
    replay_arm_prewarm() { printf '%s\n' "$(($(now) - clock_start))" >>"$tmp/unjudged-arms"; }
    replay_logs_follow() { :; }
    GRAPH_BOUNDS=('ask_part>10000' 'comment_block>10000' 'document_block>10000' 'issue>=5100' 'message_block>10000')
    OPT=([warmup]=1800s) PREWARM_STEP=restart PREWARM_AT=1800 SHAPE_PAST_60="" SHAPE_PREWARM_POLL_SECONDS=120
    REPLAY_START_S=$clock_start REPLAY_WINDOW_START_S=$((clock_start + 1800)) REPLAY_WINDOW_END_S=$((clock_start + 5400))
    if [ "$kind" = graph ]; then
      printf '%s\n' "$((clock_start + 1900))" >"$fake/clock"
      prewarm_graph_wait "$ustep" 3500
      printf '%s %s\n' "$(($(<"$fake/clock") - clock_start))" "$PREWARM_WRC"
    else
      replay_mix_arms_fire "$ustep"
      printf '%s %s\n' "$(($(<"$fake/clock") - clock_start))" "${PREWARM_YIELD_AT:+yield}"
    fi
  ) || fail "the unjudged prewarm step ($kind) failed: $got"
  got=$(tail -n1 <<<"$got")
  read -r -a rec <<<"$got"
  ((${rec[0]:-0} >= uat && ${rec[0]:-0} < uat + 120)) && [ -e "$fake/runner/work/steps/$ustep/window-end" ] ||
    fail "the unjudged prewarm step ($kind) did not end within one look of its yield at $uat s, touching its window-end file: seconds and end '$got'"
  case $kind in
    before)
      [ "${rec[1]:-}" = yield ] && [ ! -e "$tmp/unjudged-arms" ] ||
        fail "the unjudged prewarm step whose yield came before its restart fired the restart: '$got', arms at $(paste -sd' ' "$tmp/unjudged-arms" 2>/dev/null)"
      ;;
    graph)
      [ "${rec[1]:-}" = 1 ] && [ "$(cat "$fake/runner-stops" 2>/dev/null)" = "$ujob" ] && grep -qF -- " -timeout 3500s " "$fake/runner-starts" ||
        fail "the unjudged prewarm step's graph wait, bound by the rest of its window, was not stopped at the yield with exit 1: '$got', stops $(cat "$fake/runner-stops" 2>/dev/null)"
      ;;
    replay) [ "${rec[1]:-}" = yield ] && [ "$(cat "$tmp/unjudged-arms" 2>/dev/null)" = 1800 ] || fail "the unjudged prewarm step did not fire its restart once at 1800 s and end at its yield: '$got'" ;;
  esac
done

reset_fake
run_dir=$tmp/root-prewarm-cut
rm -rf -- "$run_dir" "$tmp/prewarm-cut-runs"
mkdir -p "$run_dir"
got=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns RUNNER_POD=$runner_pod RUN=lt-prewarm-cut RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
  printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
  shape_prewarm_setting() { :; }
  dispatch_start() { :; }
  shape_past_60_plan() { printf '%s\n' "$1" >"$RUN_DIR/$HUB_STORE_CUT_STEP"; }
  prewarm_window_end() { :; }
  shape_prewarm_report() { :; }
  replay_mix_run() {
    printf '%s\n' "$1" >>"$tmp/prewarm-cut-runs"
    PREWARM_REQUESTED_AT=2026-12-22T10:30:00.000Z SHAPE_PAST_60_ENDED=hub_store
    printf "the hub's store watch cut the step %s of run %s: nats-0's claim holds 91 GiB\n" "$1" "$RUN" >"$RUN_DIR/$HUB_STORE_CUT"
  }
  OPT=([mix]=mix.json [rate-multiple]=10 [session-multiple]=1 [mix-hour]=peak)
  PREWARM_LIST=(restart stop) SHAPE_PAST_60=restart SHAPE_PREWARM_DURATION=1m SHAPE_PAST_60_SIZE_SECONDS=180
  PREWARM_STEPS_JSON='[{"step": "prewarm-restart"}, {"step": "prewarm-stop"}]'
  shape_prewarm
  printf '%s\n' "$PREWARM_STEPS_JSON"
) || fail "the prewarm steps after a cut of the step past 60 minutes failed: $got"
[ "$(cat "$tmp/prewarm-cut-runs" 2>/dev/null)" = prewarm-restart ] &&
  jq -e '.[1].skipped == true and (.[1].skip_reason | test("store watch cut the step prewarm-restart")) and (.[0] | has("skipped") | not)' <<<"$(tail -n1 <<<"$got")" >/dev/null ||
  fail "a prewarm step ran after the store watch cut the step past 60 minutes, or is not recorded skipped with the cut: runs $(paste -sd' ' "$tmp/prewarm-cut-runs" 2>/dev/null), $(tail -n1 <<<"$got")"

p60_out=$({
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  OPT=([prewarm]=stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3,restart:DISPATCH_MEANING_PREWARM_SCOPE=rerank,restart
    [prewarm-duration]=1m [prewarm-at]=30s [prewarm-past-60]=stop [prewarm-scope-bytes]=1 [warmup]=1800s)
  HUB_CLAIM_BYTES=5000000000
  shape_prewarm_opts && printf '%s|%s|%s|%s|%s\n' "${PREWARM_LIST[*]}" "${PREWARM_KIND[stop]}" "${PREWARM_SETTING[stop]}" "$SHAPE_PAST_60_SIZE_SECONDS" \
    "$(jq -c '.[0]' <<<"$PREWARM_STEPS_JSON")"
} 2>&1) || true
[ "$(tail -n1 <<<"$p60_out")" = 'stop restart restart-2|stop|DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3|60|{"step":"prewarm-stop","kind":"stop","settings":{"DISPATCH_MEANING_PREWARM_SCOPE":"rerank","DISPATCH_MEANING_PREWARM_SESSIONS":"3"}}' ] ||
  fail "shape did not take a stop step with its settings as the step past 60 minutes, or asked --hub-claim-bytes for --prewarm-past-60-size: $p60_out"

local gib=1073741824 store_case
for store_case in short room; do
  reset_fake
  run_dir=$tmp/root-prewarm-store-$store_case
  rm -rf -- "$run_dir" "$tmp/prewarm-store-runs"
  mkdir -p "$run_dir"
  for got in "nats-1 $clock_start 10" "nats-0 $clock_start 1" "nats-1 $((clock_start + 3600)) $([ "$store_case" = short ] && echo 40 || echo 30)" \
    "nats-0 $((clock_start + 3600)) 1"; do
    read -r -a rec <<<"$got"
    jq -nc --arg at "$(date -u -d "@${rec[1]}" +%Y-%m-%dT%H:%M:%SZ)" --arg p "${rec[0]}" --argjson s $((100 * gib)) --argjson u $((rec[2] * gib)) \
      '{at: $at, pod: $p, size_bytes: $s, used_bytes: $u}' >>"$run_dir/hub-store.jsonl"
  done
  got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-prewarm-store RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
    printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
    shape_prewarm_setting() { :; }
    dispatch_start() { :; }
    shape_past_60_plan() { :; }
    prewarm_window_end() { :; }
    shape_prewarm_report() { :; }
    replay_mix_run() {
      printf '%s\n' "$1" >>"$tmp/prewarm-store-runs"
      PREWARM_REQUESTED_AT=2026-12-22T10:30:00.000Z SHAPE_PAST_60_ENDED=prewarm_end
    }
    OPT=([mix]=mix.json [rate-multiple]=10 [session-multiple]=1 [mix-hour]=peak [warmup]=1800s)
    PREWARM_LIST=(stop restart restart-2) SHAPE_PAST_60=stop SHAPE_PREWARM_DURATION=1h SHAPE_PREWARM_SECONDS=3600 SHAPE_PAST_60_SIZE_SECONDS=3600
    PREWARM_STEPS_JSON='[{"step": "prewarm-stop"}, {"step": "prewarm-restart"}, {"step": "prewarm-restart-2"}]'
    shape_prewarm
    printf '%s\n' "$PREWARM_STEPS_JSON"
  ) || fail "the prewarm steps after the store's reading ($store_case) failed: $got"
  if [ "$store_case" = short ]; then
    [ "$(cat "$tmp/prewarm-store-runs" 2>/dev/null)" = prewarm-stop ] &&
      jq -e --argjson need $((45 * gib)) --argjson room $((40 * gib)) '.[1].skipped == true and .[2].skipped == true
        and (.[1].skip_reason | contains("store left cannot hold the step prewarm-restart: nats-1") and contains("writes \($need) bytes over its 5400 s, and \($room) bytes are left"))
        and .[2].skip_reason == .[1].skip_reason' <<<"$(tail -n1 <<<"$got")" >/dev/null ||
      fail "a prewarm step the hub's store left cannot hold started, or its skip does not name the store: runs $(paste -sd' ' "$tmp/prewarm-store-runs" 2>/dev/null), $(tail -n1 <<<"$got")"
  else
    [ "$(paste -sd' ' "$tmp/prewarm-store-runs" 2>/dev/null)" = "prewarm-stop prewarm-restart prewarm-restart-2" ] ||
      fail "a prewarm step the hub's store left holds was skipped: runs $(paste -sd' ' "$tmp/prewarm-store-runs" 2>/dev/null), $(tail -n1 <<<"$got")"
  fi
done
pass "shape's step past 60 minutes may be any prewarm step (the stop step, or a restart others follow) and ends at the prewarm's end (its graph wait's) once its window has run --prewarm-duration, early or late, and at its yield file; each time it touches its window's end file (a stale one removed before the step), stops a graph wait still running and records how it ended, when, the bytes the prewarm read and left of the scope and, for a cut, the projected end at the prewarm's rate; no prewarm step runs after the store watch's cut of it; and any other prewarm step ends within one look of its yield file, before its restart (which it then never fires), in its graph wait (stopped, exit 1) or while its replay runs on, touching its window-end file"
}

shape_past_60_kinds() {
local kind got rec run_dir want lo want_wrc life entry why step=prewarm-restart-3 job=graphs-warm-prewarm-restart-3 ws=$((clock_start + 1800))
for kind in "$@"; do
  reset_fake
  run_dir=$tmp/root-past-60/$kind
  rm -rf -- "$run_dir"
  mkdir -p "$run_dir/steps/$step" "$fake/runner/work/steps/$step"
  : >"$fake/runner/work/steps/$step/window-end"
  life=30000
  [ "$kind" != life ] || life=7200
  got=$(
    export FAKE_GRAPH_HOLD=$step
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-past-60 RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
    printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
    copy_is_ours() { :; }
    printf '%s\n' "$clock_start" >"$fake/clock"
    now() { printf %s "$(<"$fake/clock")"; }
    p60_step=$step p60_job=$job
    sleep() {
      local t=$(($(<"$fake/clock") + $1)) at=$((ws + 4800))
      printf '%s\n' "$t" >"$fake/clock"
      case $kind in
        prewarm-late | prewarm-early)
          [ "$kind" = prewarm-late ] || at=$((ws + 1200))
          if ((t >= at)) && [ -e "$fake/graph-jobs/$p60_job.held" ]; then
            rm -f -- "$fake/graph-jobs/$p60_job.held"
            echo 0 >"$fake/graph-jobs/$p60_job.rc"
          fi
          ;;
        yield) ((t < ws + 2400)) || : >"$fake/runner/work/steps/$p60_step/yield" ;;
        fix_room) ((t < ws + 2400)) || : >"$fake/runner/work/steps/$p60_step/fix-room" ;;
        store) ((t < ws + 3000)) || hub_store_stop nats-0 107374182400 96636764160 ;;
      esac
    }
    GRAPH_BOUNDS=('ask_part>10000' 'comment_block>10000' 'document_block>10000' 'issue>=5100' 'message_block>10000')
    OPT=([warmup]=1800s) PREWARM_STEP=restart-3 SHAPE_PAST_60=restart-3 SHAPE_PREWARM_SECONDS=3600 SHAPE_SCOPE_BYTES=10000000000
    SHAPE_PREWARM_POLL_SECONDS=120 SHAPE_DELETE_AFTER=$(date -u -d "@$((ws + life + 1800))" +%Y-%m-%dT%H:%M:%SZ)
    shape_past_60_plan "$step"
    printf '%s\n' "$((ws + 100))" >"$fake/clock"
    REPLAY_WINDOW_START_S=$ws
    shape_past_60_watch "$step"
    replay_prewarm_rate "$step"
    shape_past_60_end "$step"
    PREWARM_STEPS_JSON='[{"step": "prewarm-restart-3"}]'
    prewarm_cut_record restart-3
    printf '%s\n' "$PREWARM_STEPS_JSON" "${PREWARM_CUT_WHY:-none}"
    printf '%s %s %s %s %s %s\n' "$SHAPE_PAST_60_ENDED" "$(($(<"$fake/clock") - ws))" "$SHAPE_PAST_60_WRC" "$SHAPE_PAST_60_DURATION" \
      "${PREWARM_YIELD_AT:-none}" "${PREWARM_FIX_ROOM_AT:-none}"
  ) || fail "the step past 60 minutes ($kind) failed: $got"
  read -r -a rec <<<"$(tail -n1 <<<"$got")"
  case $kind in
    prewarm-late) want=prewarm_end lo=4800 want_wrc=0 ;;
    prewarm-early) want=prewarm_end lo=3600 want_wrc=0 ;;
    yield | fix_room) want=$kind lo=2400 want_wrc=1 ;;
    life) want=instance_life lo=7200 want_wrc=1 ;;
    store) want=hub_store lo=3000 want_wrc=1 ;;
  esac
  [ "${rec[0]:-}" = "$want" ] && ((${rec[1]:-0} >= lo && ${rec[1]:-0} < lo + 240)) && [ "${rec[2]:-}" = "$want_wrc" ] && [ "${rec[3]:-}" = "${life}s" ] ||
    fail "the step past 60 minutes ($kind) did not end $want within one look of $lo s into its window, its graph wait's exit $want_wrc and its window at most ${life}s: ended, seconds, exit and window '$got'"
  entry=$(tail -n3 <<<"$got" | head -n1) why=$(tail -n2 <<<"$got" | head -n1)
  case $kind in
    yield) [[ ${rec[4]:-} == 20* && ${rec[5]:-} == none && $why == *"ended at its yield file: a run waits for this run's place" ]] &&
      jq -e 'length == 1 and (.[0].yield_at | test("^20")) and (.[0] | has("fix_room_at") | not)' <<<"$entry" >/dev/null ;;
    fix_room) [[ ${rec[4]:-} == none && ${rec[5]:-} == 20* && $why == *"ended at its fix-room file: a named fix to the recall check would no longer fit after step 5" ]] &&
      jq -e 'length == 1 and (.[0].fix_room_at | test("^20")) and (.[0] | has("yield_at") | not)' <<<"$entry" >/dev/null ;;
    *) [[ ${rec[4]:-} == none && ${rec[5]:-} == none && $why == none ]] ;;
  esac || fail "the step past 60 minutes ($kind) did not record its cut as its own (yield_at or fix_room_at, and the later steps' skip reason): $got"
  in_order "stale=$(kline "rm -f -- /work/steps/$step/window-end")" "graph-wait=$(kline "$job sh -c")" \
    "window-end=$(kline "touch /work/steps/$step/window-end")"
  [ -e "$fake/runner/work/steps/$step/window-end" ] || fail "the step past 60 minutes ($kind) did not touch its window's end file"
  # shellcheck disable=SC2016
  jq -e --arg e "$want" '.ended == $e and (.at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))
    and .bytes_read == 4000000000 and .bytes_left == 6000000000
    and .projected_end == (if $e == "prewarm_end" then null else (.at | fromdateiso8601) + 3000 | todateiso8601 end)' \
    "$fake/runner/work/steps/$step/prewarm-end-restart-3.json" >/dev/null ||
    fail "prewarm-end-restart-3.json ($kind) does not record how the step ended, when, the bytes read and left of the scope and, for a cut, the projected end at the prewarm's rate: $(cat "$fake/runner/work/steps/$step/prewarm-end-restart-3.json" 2>/dev/null)"
  if [ "$want_wrc" = 1 ]; then
    [ "$(cat "$fake/runner-stops" 2>/dev/null)" = "$job" ] || fail "the cut step past 60 minutes ($kind) did not stop its graph wait alone: $(cat "$fake/runner-stops" 2>/dev/null)"
  fi
  if [ "$kind" = store ]; then
    [ ! -e "$run_dir/hub-store-stop.txt" ] && grep -qF "the hub's store watch cut the step $step of run lt-past-60: nats-0's claim holds" "$run_dir/hub-store-cut.txt" ||
      fail "the store watch past its stop line stopped the run, or recorded no cut of the step past 60 minutes: $(cat "$run_dir/hub-store-stop.txt" "$run_dir/hub-store-cut.txt" 2>/dev/null)"
  fi
done
}

part_shape_past_60_cuts() {

shape_past_60_kinds fix_room life store
pass "shape's step past 60 minutes ends at its fix-room file, at the instance's life (--delete-after less 1800 s, its window's longest length) and at the hub's store watch past its stop line, which cuts it and stops nothing of the run; each time it touches its window's end file, stops its graph wait and records how it ended, when, the bytes the prewarm read and left of the scope and the projected end at the prewarm's rate"
}

part_bus_allow_batched() {

local listener_at edit_at dispatch_at sdir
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
}

# shellcheck source=packages/envoy/loadtest/cluster/test-standins.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-standins.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-prewindow.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-prewindow.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-cilane.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-cilane.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-recall.sh disable=SC1091
source "$here/test-recall.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-sql-proxy.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-sql-proxy.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-shape-readings.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-shape-readings.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-failover.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-failover.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-requests.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-requests.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-fleet.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-fleet.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-end-run.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-end-run.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-long-run.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-long-run.sh"
if [[ $cluster_test_part == image-* ]]; then
# shellcheck source=packages/envoy/loadtest/cluster/test-image.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-image.sh"
fi

"part_${cluster_test_part//-/_}"
check_part_end "$cluster_test_part" "$CLUSTER_TEST_MARK" "$fake"
