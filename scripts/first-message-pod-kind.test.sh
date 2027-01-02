#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
script=$repository/scripts/e2e/first-message-pod-kind.sh
sandbox_lib=$repository/scripts/e2e/lib/kind-sandbox.sh
broker_lib=$repository/scripts/e2e/lib/kind-broker.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/first-message-pod-kind-test.XXXXXXXX")
hung=()
finish_test() {
  local p comm
  for p in "${hung[@]}"; do
    comm=$(cat "/proc/$p/comm" 2>/dev/null) || continue
    [ "$comm" != sleep ] || kill -KILL "$p" 2>/dev/null || true
  done
  rm -rf -- "$work"
}
trap finish_test EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

image=ghcr.io/cybermonklabs/legion-worker@sha256:0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0
real_timeout=$(command -v timeout)
bin=$work/bin
mkdir -p "$bin"

cat >"$bin/docker" <<'SH'
#!/bin/sh
set -eu
fx=$FIXTURE
printf '%s|%s\n' "${BOUNDED_LIMIT:--}" "$*" >>"$fx/docker.log"
mode() { if [ -e "$fx/fault.$1" ]; then cat "$fx/fault.$1"; fi; }
apply() {
  case $(mode "$1") in
    fail) exit 1 ;;
    keep) exit 0 ;;
    hang) printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60 ;;
    hang-once) rm -f "$fx/fault.$1"; printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60 ;;
    hang-child) printf '%s\n' "$$" >>"$fx/hung.pids"; probe-child hang & printf '%s\n' "$!" | tee -a "$fx/hung.pids" >>"$fx/children.pids"; exec sleep 60 ;;
    stubborn-child) printf '%s\n' "$$" >>"$fx/hung.pids"; probe-child stubborn & printf '%s\n' "$!" | tee -a "$fx/hung.pids" >>"$fx/children.pids"; exec sleep 60 ;;
    exit-*) code=$(mode "$1"); exit "${code#exit-}" ;;
  esac
}
option() {
  want=$1
  shift
  while [ $# -gt 1 ]; do
    if [ "$1" = "$want" ]; then printf '%s\n' "$2"; return; fi
    shift
  done
}
case $1 in
  run)
    case " $* " in
      ' run --rm --network none --cpus 1 --memory 256m -v '*'/kubectl:ro '*'/kubectl version --client=true ') apply kubectl-version; exit 0 ;;
      *' run -d '*) key=pg ;;
      *' --userns=host '*) key=probe ;;
      *' chown '*) key=cleanup ;;
      *' --entrypoint /bin/bash '*) key=driver ;;
      *) echo "unexpected container: $*" >&2; exit 99 ;;
    esac
    name=$(option --name "$@")
    name=${name:-unnamed-$key}
    envfile=$(option --env-file "$@")
    if [ -n "$envfile" ]; then printf '%s %s %s\n' "$(stat -c %a "$envfile")" "${envfile##*/}" "$name" >>"$fx/envfiles.log"; fi
    if [ "$key" = probe ]; then : >"$fx/containers/$name"; apply probe; rm -f "$fx/containers/$name"; echo present; exit 0; fi
    : >"$fx/containers/$name"
    apply "$key"
    if [ "$key" = pg ]; then echo 5e1f0c0ffee5e1f0c0ffee5e1f0c0ffee5e1f0c0ffee5e1f0c0ffee5e1f0c0f; exit 0; fi
    rm -f "$fx/containers/$name" ;;
  exec)
    case $3 in
      pg_isready) apply pg_isready ;;
      psql) apply psql; echo 400 ;;
      *) echo "unexpected exec: $*" >&2; exit 99 ;;
    esac ;;
  inspect) apply inspect; echo 172.18.0.9 ;;
  rm)
    apply rm
    for name in "$@"; do :; done
    rm -f "$fx/containers/$name" ;;
  ps)
    apply ps
    filter=$(option --filter "$@")
    name=${filter#name=^/}
    name=${name%\$}
    if [ -e "$fx/containers/$name" ]; then echo "c0ffee-$name"; fi ;;
  *) echo "unexpected docker call: $*" >&2; exit 99 ;;
esac
SH

cat >"$bin/kind" <<'SH'
#!/bin/sh
set -eu
fx=$FIXTURE
printf '%s|%s\n' "${BOUNDED_LIMIT:--}" "$*" >>"$fx/kind.log"
mode() { if [ -e "$fx/fault.$1" ]; then cat "$fx/fault.$1"; fi; }
apply() {
  case $(mode "$1") in
    hang) printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60 ;;
    hang-once) rm -f "$fx/fault.$1"; printf '%s\n' "$$" >>"$fx/hung.pids"; exec sleep 60 ;;
    fail) echo "kind stand-in: $1 fails" >&2; exit 1 ;;
    fail-once) rm -f "$fx/fault.$1"; echo "kind stand-in: $1 fails" >&2; exit 1 ;;
  esac
}
case "$1 $2" in
  'create cluster') : >"$fx/clusters/$4"; apply create ;;
  'version ') echo 'kind v0.33.0 stand-in' ;;
  'get clusters')
    if grep -q '|delete cluster ' "$fx/kind.log"; then apply relist; fi
    apply clusters
    found=
    for cluster in "$fx"/clusters/*; do
      [ -e "$cluster" ] || continue
      echo "${cluster##*/}"
      found=1
    done
    [ -n "$found" ] || echo 'No kind clusters found.' >&2 ;;
  'delete cluster')
    [ "$(mode delete)" = keep ] || rm -f "$fx/clusters/$4"
    apply delete ;;
  *) echo "unexpected kind call: $*" >&2; exit 99 ;;
esac
SH

cat >"$bin/kubectl" <<'SH'
#!/bin/sh
printf '%s|%s\n' "${BOUNDED_LIMIT:--}" "$*" >>"$FIXTURE/kubectl.log"
hang=
if [ -e "$FIXTURE/fault.kubectl" ]; then read -r hang <"$FIXTURE/fault.kubectl"; fi
case " $* " in *' --tail=-1 '*) read=logs ;; *) read=record ;; esac
if [ "$hang" = "$read" ]; then printf '%s\n' "$$" >>"$FIXTURE/hung.pids"; exec sleep 60; fi
case " $* " in
  *' logs deployment/broker -c broker '*)
    echo 'broker: registered-session one'
    if [ -e "$FIXTURE/fault.broker-log" ]; then exit "$(cat "$FIXTURE/fault.broker-log")"; fi
    exit 0 ;;
esac
echo 'kubectl output'
SH

printf '#!%s\n' "$BASH" >"$bin/probe-child"
cat >>"$bin/probe-child" <<'SH'
record() {
  local now=${EPOCHREALTIME//[!0-9]/} probe=ended status=() line
  { mapfile -t status <"/proc/$PPID/status"; } 2>/dev/null || true
  for line in "${status[@]}"; do
    case $line in
      State:[[:space:]][ZX]*) ;;
      State:*) probe=running ;;
      SigPnd:* | ShdPnd:*) [ "$probe" = ended ] || (((0x${line##*[[:space:]]} & 0x4000) == 0)) || probe=pending ;;
    esac
  done
  printf '%s %s\n' "${now:0:13}" "$probe" >>"$FIXTURE/children.term"
}
case $1 in
  hang) trap 'record; exit 143' TERM ;;
  stubborn) trap record TERM ;;
esac
while :; do
  sleep 60 &
  wait "$!" || true
done
SH

printf '#!%s\n' "$BASH" >"$bin/timeout"
cat >>"$bin/timeout" <<'SH'
set -eu
foreground=
if [ "${3:-}" = --foreground ]; then
  foreground=--foreground
  kill_flag=$1 kill_after=$2
  shift 3
  set -- "$kill_flag" "$kill_after" "$@"
fi
if [ "$#" -lt 5 ] || [ "$1" != -k ] || [ "$2" != 10 ] || [ "$3" != --verbose ]; then
  echo "timeout stand-in: want -k 10 [--foreground] --verbose [--] LIMIT COMMAND, got: $*" >&2
  exit 125
fi
shift 3
ends=none
if [ "$1" = -- ]; then
  ends=--
  shift
fi
if [ "$#" -lt 2 ]; then
  echo "timeout stand-in: want a LIMIT and a COMMAND after the options, got: $*" >&2
  exit 125
fi
asked=$1
shift
call=$*
call=${call//$'\n'/ }
now=${EPOCHREALTIME//[!0-9]/}
printf '%s|%s\n' "$asked" "$call" >>"$FIXTURE/timeout.log"
printf '%s|%s|%s\n' "${now:0:13}" "$asked" "$call" >>"$FIXTURE/started.log"
printf '%s|%s|%s\n' "${foreground:-none}" "$ends" "$1" >>"$FIXTURE/foreground.log"
limit=$asked
if [ "$limit" -gt "$FIXTURE_SHORT" ]; then limit=$FIXTURE_SHORT; fi
export BOUNDED_LIMIT=$asked
exec "$REAL_TIMEOUT" -k 1 $foreground --verbose "$limit" "$@"
SH
chmod +x "$bin"/*

setup() {
  fx=$work/$1
  mkdir -p "$fx/containers" "$fx/clusters" "$fx/base" "$fx/tmp" "$fx/repo/scripts/e2e/lib" "$fx/repo/node_modules"
  cp "$script" "$fx/repo/scripts/e2e/first-message-pod-kind.sh"
  {
    cat "$sandbox_lib"
    printf '%s\n' 'kind_sandbox_install_kind() { kind_bin=$(command -v kind); }'
    if [ "${2:-}" != real-create ]; then
      printf '%s\n' 'kind_sandbox_create() { kind_cluster=$1 kind_context=kind-$1 kind_kubeconfig=$2/kubeconfig kind_node=$1-control-plane; : >"$FIXTURE/cluster-created"; : >"$FIXTURE/clusters/$1"; }'
    fi
    printf '%s\n' \
      'kind_sandbox_install_agent_sandbox() { :; }' \
      'kind_sandbox_install_gvisor() { :; }' \
      'kind_sandbox_worker_image() { : >"$FIXTURE/image-read"; return 1; }' \
      'kind_sandbox_load_image() { : >"$FIXTURE/image-read"; }' \
      'kind_sandbox_internal_kubeconfig() { : >"$1"; }'
  } >"$fx/repo/scripts/e2e/lib/kind-sandbox.sh"
  {
    cat "$broker_lib"
    printf '%s\n' \
      "kind_broker_start() { kind_broker_url=https://broker.test kind_broker_deployment=broker kind_broker_token_file=\$2/broker-token kind_broker_ca_dir=\$2/broker-ca kind_broker_registered='^broker: registered-session'; }"
    if [ "${2:-}" != real-registrations ]; then printf '%s\n' 'kind_broker_registrations() { kind_broker_registration_count=2; }'; fi
  } >"$fx/repo/scripts/e2e/lib/kind-broker.sh"
  short=30
  evidence=$fx/evidence
  launcher=()
}

start() {
  set -m
  env --default-signal=INT -u LEGION_E2E_RACE -u XDG_RUNTIME_DIR \
    FIXTURE="$fx" FIXTURE_SHORT="$short" REAL_TIMEOUT="$real_timeout" \
    PATH="$bin:$PATH" RUNNER_TEMP="$fx/base" TMPDIR="$fx/tmp" LEGION_E2E_IMAGE="$image" FIRST_MESSAGE_POD_EVIDENCE_DIR="$evidence" \
    "${launcher[@]}" bash "$fx/repo/scripts/e2e/first-message-pod-kind.sh" >"$fx/out" 2>"$fx/err" &
  pid=$!
  set +m
}

finish() {
  local tenths=0 p
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$tenths" -ge 450 ]; then
      kill -KILL -- "-$pid" 2>/dev/null || true
      break
    fi
    sleep 0.1
    tenths=$((tenths + 1))
  done
  ended_ms=$(date +%s%3N)
  status=0
  wait "$pid" || status=$?
  [ "$tenths" -lt 450 ] || status=unfinished
  if [ -e "$fx/hung.pids" ]; then
    while read -r p; do hung+=("$p"); done <"$fx/hung.pids"
  fi
}

run_case() {
  start
  finish
}

lines() { if [ -e "$1" ]; then grep -c -- "$2" "$1" || true; else echo 0; fi; }

empty_dir() { [ -z "$(ls -A "$1")" ] && echo true || echo false; }

work_dirs() { compgen -G "$fx/base/first-message-pod.*" || true; }

no_work_dir() { is "$(work_dirs)" ''; }

stopped() {
  local p alive
  if [ ! -s "$1" ]; then
    echo "UNKNOWN: no process was recorded in $1" >&2
    echo false
    return
  fi
  for _ in $(seq 30); do
    alive=
    while read -r p; do if kill -0 "$p" 2>/dev/null; then alive=$p; fi; done <"$1"
    if [ -z "$alive" ]; then echo true; return; fi
    sleep 0.1
  done
  echo false
}

running() {
  local p state
  live=0 recorded=0 ran_file=$1
  if [ -s "$1" ]; then
    while read -r p; do
      recorded=$((recorded + 1))
      { read -r state <"/proc/$p/stat"; } 2>/dev/null || continue
      state=${state##*) }
      [ "${state%% *}" = Z ] || live=$((live + 1))
    done <"$1"
  fi
}

ran_at_stop() {
  if [ "$recorded" -eq 0 ]; then echo "UNKNOWN: no process was recorded in $ran_file before the stop"; fi
  check "$1 ($live of the $recorded processes it recorded alive, want all and 1 or more)" \
    "$([ "$recorded" -gt 0 ] && [ "$live" -eq "$recorded" ] && echo true || echo false)"
}

child_ran() {
  local at='' probe='' after=UNKNOWN
  if [ -s "$fx/children.term" ]; then read -r at probe <"$fx/children.term"; fi
  if [ -z "$at" ]; then echo "UNKNOWN: the probe's child recorded no TERM in $fx/children.term"; fi
  if [ -n "$at" ] && [ -n "$probe_ms" ]; then after=$((at - probe_ms)); fi
  check "$1: its child still runs at the probe's deadline (it takes the deadline's TERM ${after}ms after the probe starts, want ${short}000ms or more)" \
    "$([ "$after" != UNKNOWN ] && [ "$after" -ge $((short * 1000)) ] && echo true || echo false)"
  check "$1: its child takes its first TERM from the deadline (the probe's own process was ${probe:-UNKNOWN} then, want ended or pending)" \
    "$(case $probe in ended | pending) echo true ;; *) echo false ;; esac)"
}

pg_name() { sed -n 's/^[^|]*|run -d --init --name \([^ ]*\) .*/\1/p' "$fx/docker.log"; }

interrupt() {
  local pattern=$1 target=$2 signal=$3 tenths=0
  start
  until { [ "$(lines "$fx/docker.log" "$pattern")" -gt 0 ] && [ -s "$fx/hung.pids" ]; } || [ "$tenths" -ge 300 ]; do
    sleep 0.1
    tenths=$((tenths + 1))
  done
  sleep 0.5
  sent_ms=$(date +%s%3N)
  running "$fx/hung.pids"
  case $target in
    group) kill "-$signal" -- "-$pid" 2>/dev/null || true ;;
    pid) kill "-$signal" "$pid" 2>/dev/null || true ;;
    burst) for _ in $(seq 200); do kill "-$signal" "$pid" 2>/dev/null || break; done ;;
  esac
  finish
}

stop_to_cleanup() {
  local what=$1 stop=$2 name=$3 at rest first='' last='' gap longest=0 shown=UNKNOWN
  if [ -n "$stop" ] && [ -s "$fx/started.log" ]; then
    while IFS='|' read -r at rest; do
      [ "$at" -ge "$stop" ] || continue
      if [ -z "$first" ]; then
        first=$((at - stop))
      else
        gap=$((at - last))
        [ "$gap" -le "$longest" ] || longest=$gap
      fi
      last=$at
    done <"$fx/started.log"
  fi
  if [ -z "$first" ]; then
    echo "UNKNOWN: no bounded call started after the $name in $fx/started.log"
  else
    gap=$((ended_ms - last))
    [ "$gap" -le "$longest" ] || longest=$gap
    shown=${longest}ms
  fi
  check "$what: cleanup starts at once, not at the call's deadline (its first bounded call ${first:-UNKNOWN}ms after the $name, want under 5000ms)" \
    "$([ -n "$first" ] && [ "$first" -lt 5000 ] && echo true || echo false)"
  check "$what: cleanup never stops between its steps (its longest wait between bounded calls, or from its last call to the run's end, $shown, want under 5000ms)" \
    "$([ -n "$first" ] && [ "$longest" -lt 5000 ] && echo true || echo false)"
}

call_started() {
  local at rest
  if [ -s "$fx/started.log" ]; then
    while IFS='|' read -r at rest; do
      case $rest in *"$1"*) echo "$at"; return ;; esac
    done <"$fx/started.log"
  fi
}

cleanup_timing() {
  local what=$1
  ran_at_stop "$what: the call it stops still runs just before the signal"
  check "$what: the call's process is stopped" "$(stopped "$fx/hung.pids")"
  stop_to_cleanup "$what" "$sent_ms" signal
}

part_full() {
  setup full
  run_case
  pg=$(pg_name)
  total=$(lines "$fx/docker.log" '.')
  check "full run: passes" "$(is "$status" 0)"
  check "full run: reports completed cleanup" "$(is "$(lines "$fx/out" '^first-message-pod-kind: cleanup status=0$')" 1)"
  check "full run: PostgreSQL was named first-message-pod-pg-<pid>" "$(contains "$pg" '^first-message-pod-pg-[0-9][0-9]*$')"
  if [ "$total" -eq 0 ]; then echo "UNKNOWN: no docker call was logged in $fx/docker.log"; fi
  check "full run: Docker was called" "$([ "$total" -gt 0 ] && echo true || echo false)"
  check "full run: every Docker, kind and kubectl call has a deadline" \
    "$(is "$(lines "$fx/docker.log" '^-|')$(lines "$fx/kind.log" '^-|')$(lines "$fx/kubectl.log" '^-|')" 000)"
  check "full run: the driver's deadline is 7200s" "$(is "$(lines "$fx/docker.log" '^7200|run --rm --name first-message-pod-[0-9]*-driver ')" 1)"
  bounded_calls=$(lines "$fx/foreground.log" '.')
  if [ "$bounded_calls" -eq 0 ]; then echo "UNKNOWN: no bounded call was logged in $fx/foreground.log"; fi
  check "full run: every deadline runs its call in timeout's own process group (no --foreground)" \
    "$([ "$bounded_calls" -gt 0 ] && [ "$(lines "$fx/foreground.log" '^none|')" -eq "$bounded_calls" ] && echo true || echo false)"
  check "full run: every deadline ends timeout's options with -- before the limit" \
    "$([ "$bounded_calls" -gt 0 ] && [ "$(lines "$fx/foreground.log" '^[^|]*|--|')" -eq "$bounded_calls" ] && echo true || echo false)"
  check "full run: both env files were mode 600" \
    "$(is "$(sort "$fx/envfiles.log" | sed 's/ [^ ]*$//' | tr '\n' ' ')" '600 driver.env 600 postgres.env ')"
  check "full run: removal of each container was proven by an exact-name listing" \
    "$(is "$(lines "$fx/docker.log" '^60|ps -aq --no-trunc --filter name=^/first-message-pod-')" 3)"
  check "full run: the teardown removed the /dev probe by its run-owned name" \
    "$(is "$(lines "$fx/docker.log" '^60|rm -f -v first-message-pod-[0-9]*-dev-probe$')" 1)"
  check "full run: no captured output file is left" "$(empty_dir "$fx/tmp")"
  check "full run: no container remains" "$(empty_dir "$fx/containers")"
  check "full run: kind deleted the run's cluster once, under a deadline" "$(is "$(lines "$fx/kind.log" '^600|delete cluster --name first-message-pod-[0-9]* ')" 1)"
  check "full run: the cluster is gone" "$(empty_dir "$fx/clusters")"
  check "full run: the work directory is gone" "$(no_work_dir)"
  busybox=$(sed -n 's/^kind_busybox=//p' "$sandbox_lib")
  if [ -z "$busybox" ]; then echo "UNKNOWN: no kind_busybox line in $sandbox_lib"; fi
  check "full run: one chown container gave the work directory back, with 1 CPU, 512 MiB, no network and a deadline of 600s" \
    "$(is "$(lines "$fx/docker.log" '|run .* chown ')$(lines "$fx/docker.log" "^600|run --rm --name $pg-cleanup --cpus 1 --memory 512m --network none --user 0:0 -v \\([^ :]*\\):\\1 $busybox chown -R $(id -u):$(id -g) \\1\$")" 11)"
}

part_early() {
  setup early
  evidence=/dev/null/first-message-evidence
  run_case
  check "evidence directory that cannot be made: the run fails" "$(is "$status" 1)"
  check "evidence directory that cannot be made: the work directory is gone" "$(no_work_dir)"

  local image='' missing diagnostic
  for missing in node_modules kubectl; do
    setup "preflight-$missing"
    if [ "$missing" = node_modules ]; then
      rmdir "$fx/repo/node_modules"
      diagnostic='node_modules is missing'
    else
      echo fail >"$fx/fault.kubectl-version"
      diagnostic='does not run in a container'
    fi
    run_case
    check "$missing preflight: exits 1" "$(is "$status" 1)"
    check "$missing preflight: names the failure" "$(contains "$(<"$fx/err")" "$diagnostic")"
    check "$missing preflight: never reads the worker image or creates a cluster" \
      "$([ ! -e "$fx/image-read" ] && [ ! -e "$fx/cluster-created" ] && echo true || echo false)"
  done
}

part_driver_fails() {
  setup driver-fails
  echo exit-3 >"$fx/fault.driver"
  run_case
  check "failed driver: exits with the driver's status" "$(is "$status" 3)"
  check "failed driver: the work directory is gone" "$(no_work_dir)"
  check "failed driver: no container remains" "$(empty_dir "$fx/containers")"
}

part_credentials_kept_work() {
  setup credentials-kept-work
  echo fail >"$fx/fault.psql"
  echo fail >"$fx/fault.cleanup"
  run_case
  left=$(work_dirs)
  check "work directory that cannot be removed: the run fails" "$(is "$status" 1)"
  check "work directory that cannot be removed: reports failed cleanup" "$(is "$(lines "$fx/out" '^first-message-pod-kind: cleanup status=1$')" 1)"
  check "work directory that cannot be removed: named" "$(contains "$(<"$fx/err")" "could not remove the run's work directory")"
  check "work directory that cannot be removed: it is still there" "$([ -n "$left" ] && [ -d "$left" ] && echo true || echo false)"
  check "work directory that cannot be removed: no credential file is left in it" \
    "$([ -n "$left" ] && [ ! -e "$left/driver.env" ] && [ ! -e "$left/postgres.env" ] && echo true || echo false)"
  check "work directory that cannot be removed: the cleanup container is removed" "$(empty_dir "$fx/containers")"
  if [ -n "$left" ]; then rm -rf -- "$left"; fi
}

rm_cases() {
  for fault in "$@"; do
    setup "rm-$fault"
    echo "$fault" >"$fx/fault.rm"
    run_case
    pg=$(pg_name)
    case $fault in keep) said='docker rm -f -v that exits 0 and leaves the container' ;; fail) said='docker rm -f -v that fails' ;; esac
    check "$said: the run fails" "$(is "$status" 1)"
    check "$said: names the container" "$(contains "$(<"$fx/err")" "container $pg is still present")"
  done
}

part_rm_keep() { rm_cases keep; }

part_rm_fail() { rm_cases fail; }

part_ps_fail() {
  setup ps-fail
  echo fail >"$fx/fault.ps"
  run_case
  pg=$(pg_name)
  check "unreadable listing: the run fails" "$(is "$status" 1)"
  check "unreadable listing: names the container" "$(contains "$(<"$fx/err")" "could not list containers, so container $pg may remain")"
}

part_pg_hang() {
  setup pg-hang
  short=2
  echo hang >"$fx/fault.pg"
  run_case
  check "hung PostgreSQL start: the run fails" "$(is "$status" 1)"
  check "hung PostgreSQL start: names its deadline" "$(contains "$(<"$fx/err")" 'did not finish within 600s')"
  check "hung PostgreSQL start: names the container" "$(contains "$(<"$fx/err")" 'could not start PostgreSQL container first-message-pod-pg-[0-9]*$')"
  check "hung PostgreSQL start: the container it made is removed" "$(empty_dir "$fx/containers")"
  check "hung PostgreSQL start: the work directory is gone" "$(no_work_dir)"
}

part_probe_hang() {
  setup probe-hang
  short=2
  echo hang-once >"$fx/fault.pg_isready"
  run_case
  probes=$(lines "$fx/timeout.log" '|docker exec first-message-pod-pg-[0-9]* pg_isready ')
  check "a hung readiness probe: the next probe runs and the run passes" "$(is "$status" 0)"
  check "a hung readiness probe: a second probe ran" "$([ "$probes" -ge 2 ] && echo true || echo false)"
  check "a hung readiness probe: no probe asks for more than 10s" \
    "$(is "$(lines "$fx/timeout.log" '^\([0-9]\|10\)|docker exec first-message-pod-pg-[0-9]* pg_isready ')" "$probes")"
}

part_cleanup_hang() {
  setup cleanup-hang
  short=2
  echo hang >"$fx/fault.cleanup"
  run_case
  check "hung ownership repair: the run fails" "$(is "$status" 1)"
  check "hung ownership repair: names its deadline" "$(contains "$(<"$fx/err")" 'did not finish within 600s')"
  check "hung ownership repair: its container is removed" "$(empty_dir "$fx/containers")"
  left=$(work_dirs)
  if [ -n "$left" ]; then rm -rf -- "$left"; fi
}

kubectl_hang_cases() {
  for reads in "$@"; do
    setup "kubectl-hang-$reads"
    short=2
    echo fail >"$fx/fault.psql"
    echo "$reads" >"$fx/fault.kubectl"
    run_case
    check "hung kubectl $reads reads after a failure: the run fails" "$(is "$status" 1)"
    case $reads in
      logs)
        check "hung kubectl logs reads after a failure: the pod logs had a deadline" "$(contains "$(<"$fx/evidence/pod-logs.txt")" '^kubectl --kubeconfig .* -n legion logs .* did not finish within 300s$')"
        check "hung kubectl logs reads after a failure: the broker log had a deadline" "$(contains "$(<"$fx/evidence/fake-broker.log")" '^kubectl --kubeconfig .* -n legion-broker logs deployment/broker .* did not finish within 120s$')"
        ;;
      record)
        check "hung kubectl record reads after a failure: each read of the teardown's failure record had a deadline" \
          "$(is "$(lines "$fx/evidence/cluster-at-failure.txt" '^kubectl --kubeconfig .* did not finish within 120s$')" 5)"
        ;;
    esac
    check "hung kubectl $reads reads after a failure: the cluster is still deleted" "$(empty_dir "$fx/clusters")"
    check "hung kubectl $reads reads after a failure: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
    check "hung kubectl $reads reads after a failure: the work directory is gone" "$(no_work_dir)"
  done
}

part_kubectl_hang_logs() { kubectl_hang_cases logs; }

part_kubectl_hang_record() { kubectl_hang_cases record; }

part_clusters_hang() {
  setup clusters-hang
  short=2
  echo hang-once >"$fx/fault.clusters"
  run_case
  check "hung cluster listing in the teardown: the run passes" "$(is "$status" 0)"
  check "hung cluster listing in the teardown: names the listing and its deadline" \
    "$(contains "$(<"$fx/err")" '^could not list kind clusters (.*kind get clusters did not finish within 60s), so kind cluster first-message-pod-[0-9]* is deleted all the same$')"
  check "hung cluster listing in the teardown: the cluster is deleted" "$(empty_dir "$fx/clusters")"
}

delete_cases() {
  for fault in "$@"; do
    setup "delete-$fault"
    short=2
    echo "$fault" >"$fx/fault.delete"
    run_case
    case $fault in
      hang) what='a kind delete that removes the cluster, then passes its deadline' said='kind delete cluster --name first-message-pod-[0-9]* .* did not finish within 600s' ;;
      fail) what='a kind delete that removes the cluster, then fails' said='kind stand-in: delete fails' ;;
    esac
    check "$what: the run fails" "$(is "$status" 1)"
    check "$what: names the cluster and the failure" \
      "$(contains "$(<"$fx/err")" "^could not delete kind cluster first-message-pod-[0-9]* (.*$said); delete it with: ")"
    check "$what: the cluster is gone, so only the deletion's own status fails the run" "$(empty_dir "$fx/clusters")"
    check "$what: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
    check "$what: the work directory is still removed" "$(no_work_dir)"
  done
}

part_delete_hang() { delete_cases hang; }

part_delete_fail() { delete_cases fail; }

part_delete_kept() {
  setup delete-kept
  echo keep >"$fx/fault.delete"
  run_case
  what='a kind delete that exits 0 and leaves the cluster'
  check "$what: the run fails" "$(is "$status" 1)"
  check "$what: names the cluster that kind still lists" \
    "$(contains "$(<"$fx/err")" '^kind still lists kind cluster first-message-pod-[0-9]* after its delete; delete it with: .* delete cluster --name first-message-pod-[0-9]*$')"
  check "$what: the cluster is still there" "$(is "$(empty_dir "$fx/clusters")" false)"
  check "$what: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
  check "$what: the work directory is still removed" "$(no_work_dir)"
}

delete_unlisted_cases() {
  for fault in "$@"; do
    setup "delete-unlisted-$fault"
    short=2
    echo "$fault" >"$fx/fault.relist"
    run_case
    case $fault in
      hang-once) what='a listing after the kind delete that passes its deadline' said='kind get clusters did not finish within 60s' ;;
      fail-once) what='a listing after the kind delete that fails' said='kind stand-in: relist fails' ;;
    esac
    check "$what: the run fails" "$(is "$status" 1)"
    check "$what: names the cluster and the listing's failure" \
      "$(contains "$(<"$fx/err")" "^could not list kind clusters after deleting kind cluster first-message-pod-[0-9]* (.*$said), so it may remain; delete it with: ")"
    check "$what: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"
    check "$what: the work directory is still removed" "$(no_work_dir)"
  done
}

part_delete_unlisted_hang() { delete_unlisted_cases hang-once; }

part_delete_unlisted_fail() { delete_unlisted_cases fail-once; }

part_driver_hang() {
  setup driver-hang
  short=2
  echo hang >"$fx/fault.driver"
  run_case
  check "hung driver: the run fails" "$([ "$status" != 0 ] && [ "$status" != unfinished ] && echo true || echo false)"
  check "hung driver: names the driver and its deadline" \
    "$(contains "$(<"$fx/err")" '^docker run --rm --name first-message-pod-[0-9]*-driver .* did not finish within 7200s$')"
  check "hung driver: the driver and PostgreSQL containers are removed" "$(empty_dir "$fx/containers")"
  check "hung driver: the cluster is gone" "$(empty_dir "$fx/clusters")"
  check "hung driver: the work directory is gone" "$(no_work_dir)"
}

setup_hang_cases() {
  for stuck in "$@"; do
    setup "setup-$stuck-hang" real-create
    short=2
    echo hang >"$fx/fault.$stuck"
    run_case
    case $stuck in
      probe) said='docker run --rm --name first-message-pod-[0-9]*-dev-probe --cpus 0.1 --memory 64m --userns=host .* did not finish within 300s' ;;
      create) said='kind create cluster --name first-message-pod-[0-9]* .* did not finish within 1200s' ;;
    esac
    check "hung $stuck in the shared setup: the run fails" "$([ "$status" != 0 ] && [ "$status" != unfinished ] && echo true || echo false)"
    check "hung $stuck in the shared setup: names the call and its deadline" "$(contains "$(<"$fx/err")" "$said")"
    check "hung $stuck in the shared setup: the cluster is gone" "$(empty_dir "$fx/clusters")"
    check "hung $stuck in the shared setup: no container remains" "$(empty_dir "$fx/containers")"
    check "hung $stuck in the shared setup: the work directory is gone" "$(no_work_dir)"
  done
}

part_setup_hang_probe() { setup_hang_cases probe; }

part_setup_hang_create() { setup_hang_cases create; }

interrupt_cases() {
  for during in "$@"; do
    setup "interrupt-$during"
    echo hang >"$fx/fault.$during"
    case $during in
      driver) interrupt '|run --rm --name first-message-pod-[0-9]*-driver ' group INT ;;
      pg) interrupt '|run -d --init --name first-message-pod-pg-' group INT ;;
    esac
    check "INT during the $during call: exits 130" "$(is "$status" 130)"
    cleanup_timing "INT during the $during call"
    check "INT during the $during call: the driver and PostgreSQL containers are removed" "$(empty_dir "$fx/containers")"
    check "INT during the $during call: the cluster is gone" "$(empty_dir "$fx/clusters")"
    check "INT during the $during call: the work directory is gone" "$(no_work_dir)"
  done
}

part_interrupt_driver() { interrupt_cases driver; }

part_interrupt_pg() { interrupt_cases pg; }

part_term_pid_driver() {
  setup term-pid-driver
  echo hang >"$fx/fault.driver"
  interrupt '|run --rm --name first-message-pod-[0-9]*-driver ' pid TERM
  check "TERM to the PID alone during the driver: exits 143" "$(is "$status" 143)"
  cleanup_timing "TERM to the PID alone during the driver"
  check "TERM to the PID alone during the driver: the driver and PostgreSQL containers are removed" "$(empty_dir "$fx/containers")"
  check "TERM to the PID alone during the driver: the cluster is gone" "$(empty_dir "$fx/clusters")"
  check "TERM to the PID alone during the driver: the work directory is gone" "$(no_work_dir)"
}

part_term_burst_driver() {
  setup term-burst-driver
  echo hang >"$fx/fault.driver"
  interrupt '|run --rm --name first-message-pod-[0-9]*-driver ' burst TERM
  what='a burst of TERMs to the PID alone during the driver'
  check "$what: exits 143" "$(is "$status" 143)"
  cleanup_timing "$what"
  check "$what: cleanup ran once (one cluster deletion)" "$(is "$(lines "$fx/kind.log" '|delete cluster --name first-message-pod-')" 1)"
  check "$what: the driver and PostgreSQL containers are removed" "$(empty_dir "$fx/containers")"
  check "$what: the cluster is gone" "$(empty_dir "$fx/clusters")"
  check "$what: the work directory is gone" "$(no_work_dir)"
}

int_probe_cases() {
  for target in "$@"; do
    setup "int-$target-probe" real-create
    echo hang >"$fx/fault.probe"
    interrupt '|run --rm .*--userns=host ' "$target" INT
    check "INT to the $target during the captured /dev probe: exits 130" "$(is "$status" 130)"
    cleanup_timing "INT to the $target during the captured /dev probe"
    check "INT to the $target during the captured /dev probe: the probe container is removed" "$(empty_dir "$fx/containers")"
    check "INT to the $target during the captured /dev probe: the cluster is gone" "$(empty_dir "$fx/clusters")"
    check "INT to the $target during the captured /dev probe: no captured output file is left" "$(empty_dir "$fx/tmp")"
    check "INT to the $target during the captured /dev probe: the work directory is gone" "$(no_work_dir)"
  done
}

part_int_probe_pid() { int_probe_cases pid; }

part_int_probe_group() { int_probe_cases group; }

part_probe_hang_child() {
  setup probe-hang-child real-create
  short=2
  echo hang-child >"$fx/fault.probe"
  start
  finish
  probe_ms=$(call_started '-dev-probe --cpus ')
  stop_to_cleanup "a probe whose child keeps its output open" "${probe_ms:+$((probe_ms + short * 1000))}" "probe's deadline"
  check "a probe whose child keeps its output open: the run fails" "$([ "$status" != 0 ] && [ "$status" != unfinished ] && echo true || echo false)"
  check "a probe whose child keeps its output open: the probe started (its bounded call at ${probe_ms:-UNKNOWN}ms)" "$([ -n "$probe_ms" ] && echo true || echo false)"
  check "a probe whose child keeps its output open: the deadline stopped the call's whole process group" "$(stopped "$fx/children.pids")"
  child_ran "a probe whose child keeps its output open"
  check "a probe whose child keeps its output open: names the probe and its deadline" \
    "$(contains "$(<"$fx/err")" 'docker run --rm --name first-message-pod-[0-9]*-dev-probe .* did not finish within 300s')"
  check "a probe whose child keeps its output open: no container remains" "$(empty_dir "$fx/containers")"
}

part_probe_stubborn_child() {
  setup probe-stubborn-child real-create
  short=2
  echo stubborn-child >"$fx/fault.probe"
  start
  finish
  probe_ms=$(call_started '-dev-probe --cpus ')
  stop_to_cleanup "a probe whose child ignores TERM" "${probe_ms:+$((probe_ms + short * 1000))}" "probe's deadline"
  check "a probe whose child ignores TERM: the run fails" "$([ "$status" != 0 ] && [ "$status" != unfinished ] && echo true || echo false)"
  check "a probe whose child ignores TERM: the probe started (its bounded call at ${probe_ms:-UNKNOWN}ms)" "$([ -n "$probe_ms" ] && echo true || echo false)"
  check "a probe whose child ignores TERM: the deadline killed the call's whole process group" "$(stopped "$fx/children.pids")"
  child_ran "a probe whose child ignores TERM"
  check "a probe whose child ignores TERM: names the probe and its deadline" \
    "$(contains "$(<"$fx/err")" 'docker run --rm --name first-message-pod-[0-9]*-dev-probe .* did not finish within 300s')"
  check "a probe whose child ignores TERM: no container remains" "$(empty_dir "$fx/containers")"
  check "a probe whose child ignores TERM: no captured output file is left" "$(empty_dir "$fx/tmp")"
}

part_term_pid_probe_stubborn_child() {
  setup term-pid-probe-stubborn-child real-create
  echo stubborn-child >"$fx/fault.probe"
  interrupt '|run --rm .*--userns=host ' pid TERM
  check "TERM to the PID alone during a probe whose child ignores TERM: exits 143" "$(is "$status" 143)"
  cleanup_timing "TERM to the PID alone during a probe whose child ignores TERM"
  check "TERM to the PID alone during a probe whose child ignores TERM: the stop killed the call's whole process group" "$(stopped "$fx/children.pids")"
  check "TERM to the PID alone during a probe whose child ignores TERM: the probe container is removed" "$(empty_dir "$fx/containers")"
  check "TERM to the PID alone during a probe whose child ignores TERM: no captured output file is left" "$(empty_dir "$fx/tmp")"
}

part_registrations_unread() {
  setup registrations-unread real-registrations
  echo 124 >"$fx/fault.broker-log"
  run_case
  check "a broker log read that fails after one registration line: the run fails" "$(is "$status" 1)"
  check "a broker log read that fails after one registration line: names the unread log" \
    "$(contains "$(<"$fx/err")" "the broker's log could not be read, so its registrations are not counted")"
  check "a broker log read that fails after one registration line: the cluster is gone" "$(empty_dir "$fx/clusters")"
}

part_registrations_read() {
  setup registrations-read real-registrations
  run_case
  check "a broker log read that succeeds with one registration line: the run passes" "$(is "$status" 0)"
  check "a broker log read that succeeds with one registration line: counts it" "$(contains "$(<"$fx/out")" 'the broker wrote 1 registrations')"
}

part_outer_timeout() {
  setup outer-timeout
  echo hang >"$fx/fault.driver"
  launcher=("$real_timeout" 300)
  start
  began=$SECONDS
  until { [ "$(lines "$fx/docker.log" '|run --rm --name first-message-pod-[0-9]*-driver ')" -gt 0 ] && [ -s "$fx/hung.pids" ]; } || [ $((SECONDS - began)) -ge 20 ]; do
    sleep 0.1
  done
  sleep 0.5
  sent_ms=$(date +%s%3N)
  running "$fx/hung.pids"
  kill -ALRM "$pid" 2>/dev/null || true
  finish
  what='under timeout bash <script>, a hung driver at the deadline (ALRM to timeout)'
  check "$what: timeout reports its deadline" "$(is "$status" 124)"
  ran_at_stop "$what: the driver still runs just before the ALRM"
  check "$what: the driver's process is stopped" "$(stopped "$fx/hung.pids")"
  stop_to_cleanup "$what" "$sent_ms" "outer timeout's TERM"
  check "$what: cleanup ran once (one cluster deletion)" "$(is "$(lines "$fx/kind.log" '|delete cluster --name first-message-pod-')" 1)"
  check "$what: cleanup ran once (one listing of PostgreSQL)" \
    "$(is "$(lines "$fx/docker.log" '|ps -aq --no-trunc --filter name=^/first-message-pod-pg-')" 1)"
  check "$what: no container remains" "$(empty_dir "$fx/containers")"
  check "$what: the cluster is gone" "$(empty_dir "$fx/clusters")"
  check "$what: the work directory is gone" "$(no_work_dir)"
}

part_outer_timeout_status() {
  setup outer-timeout-status
  echo exit-3 >"$fx/fault.driver"
  launcher=("$real_timeout" 60)
  run_case
  check "under timeout 60 bash <script>, a failed driver: keeps the driver's status" "$(is "$status" 3)"
  check "under timeout 60 bash <script>, a failed driver: cleanup ran once (one cluster deletion)" "$(is "$(lines "$fx/kind.log" '|delete cluster --name first-message-pod-')" 1)"
  check "under timeout 60 bash <script>, a failed driver: the cluster is gone" "$(empty_dir "$fx/clusters")"
}

parts=(full delete-hang delete-fail ps-fail interrupt-driver interrupt-pg driver-fails probe-hang credentials-kept-work int-probe-pid int-probe-group cleanup-hang driver-hang clusters-hang pg-hang term-pid-driver kubectl-hang-logs kubectl-hang-record early term-pid-probe-stubborn-child setup-hang-probe setup-hang-create delete-kept delete-unlisted-hang delete-unlisted-fail registrations-read rm-keep rm-fail registrations-unread probe-stubborn-child outer-timeout-status probe-hang-child term-burst-driver outer-timeout)
selected=()
case ${1:-} in
  '') selected=("${parts[@]}") ;;
  */*)
    if ! [[ $1 =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
      echo "usage: $0 [n/K | <part>], with 1 <= n <= K" >&2
      exit 2
    fi
    part_n=${BASH_REMATCH[1]} part_k=${BASH_REMATCH[2]}
    for index in "${!parts[@]}"; do
      ((index % part_k != part_n - 1)) || selected+=("${parts[$index]}")
    done
    ;;
  *) for part in "${parts[@]}"; do [ "$part" != "$1" ] || selected=("$part"); done ;;
esac
if [ "${#selected[@]}" -eq 0 ]; then
  echo "UNKNOWN: $1 selects no part, so nothing was checked; the parts: ${parts[*]}" >&2
  exit 2
fi
for part in "${selected[@]}"; do "part_${part//-/_}"; done
summary "first-message-pod-kind.sh deadlines and cleanup${1:+, $1: ${selected[*]}}"
