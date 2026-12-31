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
      *' run -d '*) key=pg ;;
      *' chown '*) key=cleanup ;;
      *' --entrypoint /bin/bash '*) key=driver ;;
      *) echo "unexpected container: $*" >&2; exit 99 ;;
    esac
    name=$(option --name "$@")
    name=${name:-unnamed-$key}
    envfile=$(option --env-file "$@")
    if [ -n "$envfile" ]; then printf '%s %s %s\n' "$(stat -c %a "$envfile")" "${envfile##*/}" "$name" >>"$fx/envfiles.log"; fi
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
case "$1 $2" in
  'get clusters')
    found=
    for cluster in "$fx"/clusters/*; do
      [ -e "$cluster" ] || continue
      echo "${cluster##*/}"
      found=1
    done
    [ -n "$found" ] || echo 'No kind clusters found.' >&2 ;;
  'delete cluster') rm -f "$fx/clusters/$4" ;;
  *) echo "unexpected kind call: $*" >&2; exit 99 ;;
esac
SH

cat >"$bin/kubectl" <<'SH'
#!/bin/sh
printf '%s|%s\n' "${BOUNDED_LIMIT:--}" "$*" >>"$FIXTURE/kubectl.log"
if [ -e "$FIXTURE/fault.kubectl" ]; then printf '%s\n' "$$" >>"$FIXTURE/hung.pids"; exec sleep 60; fi
echo 'kubectl output'
SH

cat >"$bin/timeout" <<'SH'
#!/bin/sh
set -eu
if [ "$#" -lt 5 ] || [ "$1" != -k ] || [ "$2" != 10 ] || [ "$3" != --verbose ]; then
  echo "timeout stand-in: want -k 10 --verbose LIMIT COMMAND, got: $*" >&2
  exit 125
fi
asked=$4
shift 4
{ printf '%s|' "$asked"; printf '%s' "$*" | tr '\n' ' '; echo; } >>"$FIXTURE/timeout.log"
limit=$asked
if [ "$limit" -gt "$FIXTURE_SHORT" ]; then limit=$FIXTURE_SHORT; fi
exec "$REAL_TIMEOUT" -k 1 --verbose "$limit" env BOUNDED_LIMIT="$asked" "$@"
SH
chmod +x "$bin"/*

setup() {
  fx=$work/$1
  mkdir -p "$fx/containers" "$fx/clusters" "$fx/base" "$fx/repo/scripts/e2e/lib"
  cp "$script" "$fx/repo/scripts/e2e/first-message-pod-kind.sh"
  {
    cat "$sandbox_lib"
    printf '%s\n' \
      'kind_sandbox_install_kind() { kind_bin=$(command -v kind); }' \
      'kind_sandbox_create() { kind_cluster=$1 kind_context=kind-$1 kind_kubeconfig=$2/kubeconfig kind_node=$1-control-plane; : >"$FIXTURE/clusters/$1"; }' \
      'kind_sandbox_install_agent_sandbox() { :; }' \
      'kind_sandbox_install_gvisor() { :; }' \
      'kind_sandbox_load_image() { :; }' \
      'kind_sandbox_internal_kubeconfig() { : >"$1"; }'
  } >"$fx/repo/scripts/e2e/lib/kind-sandbox.sh"
  {
    cat "$broker_lib"
    printf '%s\n' \
      'kind_broker_start() { kind_broker_url=https://broker.test kind_broker_deployment=broker kind_broker_token_file=$2/broker-token kind_broker_ca_dir=$2/broker-ca; }' \
      'kind_broker_registrations() { echo 2; }'
  } >"$fx/repo/scripts/e2e/lib/kind-broker.sh"
  short=30
  evidence=$fx/evidence
}

start() {
  set -m
  env -u LEGION_E2E_RACE -u XDG_RUNTIME_DIR \
    FIXTURE="$fx" FIXTURE_SHORT="$short" REAL_TIMEOUT="$real_timeout" \
    PATH="$bin:$PATH" RUNNER_TEMP="$fx/base" LEGION_E2E_IMAGE="$image" FIRST_MESSAGE_POD_EVIDENCE_DIR="$evidence" \
    bash "$fx/repo/scripts/e2e/first-message-pod-kind.sh" >"$fx/out" 2>"$fx/err" &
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

pg_name() { sed -n 's/^[^|]*|run -d --init --name \([^ ]*\) .*/\1/p' "$fx/docker.log"; }

setup full
run_case
pg=$(pg_name)
total=$(lines "$fx/docker.log" '.')
check "full run: passes" "$(is "$status" 0)"
check "full run: PostgreSQL was named first-message-pod-pg-<pid>" "$(contains "$pg" '^first-message-pod-pg-[0-9][0-9]*$')"
if [ "$total" -eq 0 ]; then echo "UNKNOWN: no docker call was logged in $fx/docker.log"; fi
check "full run: Docker was called" "$([ "$total" -gt 0 ] && echo true || echo false)"
check "full run: the driver is the one Docker call without a deadline" \
  "$(is "$(lines "$fx/docker.log" '^-|')$(lines "$fx/docker.log" '^-|run --rm --name first-message-pod-[0-9]*-driver ')" 11)"
check "full run: both env files were mode 600" \
  "$(is "$(sort "$fx/envfiles.log" | sed 's/ [^ ]*$//' | tr '\n' ' ')" '600 driver.env 600 postgres.env ')"
check "full run: removal of each container was proven by an exact-name listing" \
  "$(is "$(lines "$fx/docker.log" '^60|ps -aq --no-trunc --filter name=^/first-message-pod-')" 2)"
check "full run: no container remains" "$(empty_dir "$fx/containers")"
check "full run: kind deleted the run's cluster once, under a deadline" "$(is "$(lines "$fx/kind.log" '^600|delete cluster --name first-message-pod-[0-9]* ')" 1)"
check "full run: the cluster is gone" "$(empty_dir "$fx/clusters")"
check "full run: the work directory is gone" "$(no_work_dir)"

setup early
evidence=/dev/null/first-message-evidence
run_case
check "evidence directory that cannot be made: the run fails" "$(is "$status" 1)"
check "evidence directory that cannot be made: the work directory is gone" "$(no_work_dir)"

setup driver-fails
echo exit-3 >"$fx/fault.driver"
run_case
check "failed driver: exits with the driver's status" "$(is "$status" 3)"
check "failed driver: the work directory is gone" "$(no_work_dir)"
check "failed driver: no container remains" "$(empty_dir "$fx/containers")"

setup credentials-kept-work
echo fail >"$fx/fault.psql"
echo fail >"$fx/fault.cleanup"
run_case
left=$(work_dirs)
check "work directory that cannot be removed: the run fails" "$(is "$status" 1)"
check "work directory that cannot be removed: named" "$(contains "$(<"$fx/err")" "could not remove the run's work directory")"
check "work directory that cannot be removed: it is still there" "$([ -n "$left" ] && [ -d "$left" ] && echo true || echo false)"
check "work directory that cannot be removed: no credential file is left in it" \
  "$([ -n "$left" ] && [ ! -e "$left/driver.env" ] && [ ! -e "$left/postgres.env" ] && echo true || echo false)"
check "work directory that cannot be removed: the cleanup container is removed" "$(empty_dir "$fx/containers")"
if [ -n "$left" ]; then rm -rf -- "$left"; fi

for fault in keep fail; do
  setup "rm-$fault"
  echo "$fault" >"$fx/fault.rm"
  run_case
  pg=$(pg_name)
  case $fault in keep) said='docker rm -f -v that exits 0 and leaves the container' ;; fail) said='docker rm -f -v that fails' ;; esac
  check "$said: the run fails" "$(is "$status" 1)"
  check "$said: names the container" "$(contains "$(<"$fx/err")" "container $pg is still present")"
done

setup ps-fail
echo fail >"$fx/fault.ps"
run_case
pg=$(pg_name)
check "unreadable listing: the run fails" "$(is "$status" 1)"
check "unreadable listing: names the container" "$(contains "$(<"$fx/err")" "could not list containers, so container $pg may remain")"

setup pg-hang
short=2
echo hang >"$fx/fault.pg"
run_case
check "hung PostgreSQL start: the run fails" "$(is "$status" 1)"
check "hung PostgreSQL start: names its deadline" "$(contains "$(<"$fx/err")" 'did not finish within 600s')"
check "hung PostgreSQL start: names the container" "$(contains "$(<"$fx/err")" 'could not start PostgreSQL container first-message-pod-pg-[0-9]*$')"
check "hung PostgreSQL start: the container it made is removed" "$(empty_dir "$fx/containers")"
check "hung PostgreSQL start: the work directory is gone" "$(no_work_dir)"

setup probe-hang
short=2
echo hang-once >"$fx/fault.pg_isready"
run_case
probes=$(lines "$fx/timeout.log" '|docker exec first-message-pod-pg-[0-9]* pg_isready ')
check "a hung readiness probe: the next probe runs and the run passes" "$(is "$status" 0)"
check "a hung readiness probe: a second probe ran" "$([ "$probes" -ge 2 ] && echo true || echo false)"
check "a hung readiness probe: no probe asks for more than 10s" \
  "$(is "$(lines "$fx/timeout.log" '^\([0-9]\|10\)|docker exec first-message-pod-pg-[0-9]* pg_isready ')" "$probes")"

setup cleanup-hang
short=2
echo hang >"$fx/fault.cleanup"
run_case
check "hung ownership repair: the run fails" "$(is "$status" 1)"
check "hung ownership repair: names its deadline" "$(contains "$(<"$fx/err")" 'did not finish within 600s')"
check "hung ownership repair: its container is removed" "$(empty_dir "$fx/containers")"
left=$(work_dirs)
if [ -n "$left" ]; then rm -rf -- "$left"; fi

setup kubectl-hang
short=2
echo fail >"$fx/fault.psql"
touch "$fx/fault.kubectl"
run_case
check "hung kubectl after a failure: the run fails" "$(is "$status" 1)"
check "hung kubectl after a failure: the pod logs had a deadline" "$(contains "$(<"$fx/evidence/pod-logs.txt")" 'kind_k -n legion logs .* did not finish within 300s')"
check "hung kubectl after a failure: the broker log had a deadline" "$(contains "$(<"$fx/err")" 'kind_broker_logs .* did not finish within 120s')"
check "hung kubectl after a failure: the teardown had a deadline" "$(contains "$(<"$fx/err")" 'kind_sandbox_teardown 1 .* did not finish within 600s')"
check "hung kubectl after a failure: names the cluster left behind" "$(contains "$(<"$fx/err")" 'kind cluster first-message-pod-[0-9]* is still present')"
check "hung kubectl after a failure: PostgreSQL is still removed" "$(empty_dir "$fx/containers")"

setup interrupt
echo hang >"$fx/fault.driver"
start
tenths=0
until [ "$(lines "$fx/docker.log" '|run --rm --name first-message-pod-[0-9]*-driver ')" -gt 0 ] || [ "$tenths" -ge 300 ]; do
  sleep 0.1
  tenths=$((tenths + 1))
done
kill -INT -- "-$pid" 2>/dev/null || true
finish
check "INT during the driver: exits 130" "$(is "$status" 130)"
check "INT during the driver: the driver and PostgreSQL containers are removed" "$(empty_dir "$fx/containers")"
check "INT during the driver: the cluster is gone" "$(empty_dir "$fx/clusters")"
check "INT during the driver: the work directory is gone" "$(no_work_dir)"

summary "first-message-pod-kind.sh deadlines and cleanup"
