#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'daemon-dispatch-skew live: %s\n' "$*" >&2; exit 1; }
runfiles=${TEST_SRCDIR:?}
net_cgroup=${LEGION_TEST_NET_CGROUP:-}
while [[ $net_cgroup == *//* ]]; do net_cgroup=${net_cgroup//\/\//\/}; done
[[ ${LEGION_TEST_DOCKER_HOST:-} == unix://*/legion-test-docker/docker.sock && $net_cgroup == */legion-test-net/tests ]] ||
  fail 'requires the isolated test Docker: LEGION_TEST_DOCKER_HOST unix://<path>/legion-test-docker/docker.sock and LEGION_TEST_NET_CGROUP <prefix>/legion-test-net/tests'
[[ ${SKEW_LIVE_ARM:-} == pass || ${SKEW_LIVE_ARM:-} == failure ]] || fail "SKEW_LIVE_ARM is '${SKEW_LIVE_ARM:-}', not pass or failure"
umask 077
evidence=$(realpath -m "${TEST_UNDECLARED_OUTPUTS_DIR:?}")
cgroup_root=/sys/fs/cgroup
test_cgroup=$net_cgroup
docker_cgroup=${test_cgroup%/tests}/dockerd
here=$(cd "$(dirname "$0")" && pwd -P)
# shellcheck source=/dev/null # daemon-dispatch-skew-live-go.sh, beside this script
source "$here/daemon-dispatch-skew-live-go.sh"

step() {
  local stamp line
  stamp=$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ) || stamp="UNKNOWN (date exited $?)"
  line="daemon-dispatch-skew live: step $1 $stamp"
  printf '%s\n' "$line"
  printf '%s\n' "$line" >>"$evidence/timing.txt" ||
    { echo "daemon-dispatch-skew live: cannot write the step $1 to timing.txt" >&2; return 1; }
}

cgroup_snapshot() {
  local name=$1 path=$2 key value
  printf '%s %s\n' "$name" "$path"
  for key in memory.max cpu.max memory.peak; do
    value='UNKNOWN (controller not exposed at this level)'
    if [[ -r $path/$key ]]; then read -r value <"$path/$key" || value='UNKNOWN (read failed)'; fi
    printf '  %s=%s\n' "$key" "$value"
  done
}

read_parent_memory() {
  local key value
  parent_current=UNKNOWN parent_anon=UNKNOWN parent_file=UNKNOWN
  parent_inactive=UNKNOWN parent_working_set=UNKNOWN
  if ! read -r parent_current 2>/dev/null <"$cgroup_root/memory.current" ||
     [[ ! $parent_current =~ ^[0-9]+$ ]]; then
    parent_current=UNKNOWN
  fi
  while read -r key value; do
    [[ $value =~ ^[0-9]+$ ]] || continue
    case $key in
      anon) parent_anon=$value ;;
      file) parent_file=$value ;;
      inactive_file) parent_inactive=$value ;;
    esac
  done 2>/dev/null <"$cgroup_root/memory.stat" || return 1
  [[ $parent_current != UNKNOWN && $parent_anon != UNKNOWN &&
     $parent_file != UNKNOWN && $parent_inactive != UNKNOWN ]] || return 1
  parent_working_set=$((parent_current > parent_inactive ? parent_current - parent_inactive : 0))
}

print_parent_memory() {
  printf '  memory.current=%s\n  anon=%s\n  file=%s\n  inactive_file=%s\n  working_set=%s\n' \
    "$parent_current" "$parent_anon" "$parent_file" "$parent_inactive" "$parent_working_set"
}

parent_limits() {
  cgroup_snapshot parent "$cgroup_root"
  local rc=0
  read_parent_memory || rc=1
  print_parent_memory
  cgroup_snapshot test "$cgroup_root$test_cgroup"
  cgroup_snapshot dockerd "$cgroup_root$docker_cgroup"
  return "$rc"
}

stop_group() {
  local pid=$1 until=$((SECONDS + 10))
  kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
  while kill -0 -- "-$pid" 2>/dev/null && ((SECONDS < until)); do sleep 0.2 || true; done
  if kill -0 -- "-$pid" 2>/dev/null; then
    echo 'skew process group still running after 10 s; sent SIGKILL' | tee -a "$evidence/interrupted.txt" || true
    kill -KILL -- "-$pid" 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || true
}

interrupt_group() {
  interrupted=true
  [[ -n $interrupted_at ]] || interrupted_at=${EPOCHREALTIME//[!0-9]/}
  [[ -n $group ]] || return 0
  trap '' INT TERM HUP
  echo 'skew run interrupted; sent SIGTERM to the test process group' | tee "$evidence/interrupted.txt" || true
  stop_group "$group"
  exit 1
}

census_budget() {
  local left=$((($1 - ${EPOCHREALTIME//[!0-9]/}) / 1000 - 1100))
  ((left <= $2)) || left=$2
  ((left >= 200)) || return 1
  printf -v budget '%d.%03d' $((left / 1000)) $((left % 1000))
}

final_census() {
  local end=$1 cli prefix=skew-live-${work##*.}- listed name status listings=0 began=$SECONDS rc=0 seen='' arm intended='' budget once=false
  if [[ ! -s $work/docker-cli ]]; then
    if [[ -d $work/pass || -d $work/failure ]]; then
      echo "final container census of $prefix*: UNKNOWN (the run recorded no Docker CLI)"
      return 1
    fi
    echo "final container census of $prefix*: not taken, since no arm started"
    return 0
  fi
  cli=$(<"$work/docker-cli")
  for arm in pass failure; do
    [[ -e $work/$arm/intended-container ]] || continue
    name=''
    if IFS= read -r name 2>/dev/null <"$work/$arm/intended-container" && [[ $name =~ ^$prefix$arm-[0-9a-f]{8}$ ]]; then
      intended+=" $name"
    else
      echo "intended container of the $arm arm: UNKNOWN (${name:-unreadable} is no $arm name under $prefix*)"
      rc=1
    fi
  done
  echo "intended containers:${intended:- none}"
  if census_settled "$work" "$group" "$interrupted_at"; then once=true; fi
  while true; do
    if ! census_budget "$end" 2000; then
      ((listings == 0)) || break
      echo "listing 1 of $prefix*: UNKNOWN (no time left in the census budget)"
      rc=1
      break
    fi
    status=0
    listed=$(DOCKER_HOST=$LEGION_TEST_DOCKER_HOST timeout --foreground -k 1 "$budget" "$cli" ps -a --filter "name=^/$prefix" --format '{{.Names}}') || status=$?
    listings=$((listings + 1))
    if ((status != 0)); then
      echo "listing $listings of $prefix*: UNKNOWN (docker ps exited $status)"
      rc=1
    fi
    while IFS= read -r name; do
      [[ -n $name ]] || continue
      seen+=" $name" rc=1
      if [[ $name =~ ^$prefix(pass|failure)-[0-9a-f]{8}$ ]] && census_budget "$end" 3000 &&
        DOCKER_HOST=$LEGION_TEST_DOCKER_HOST timeout --foreground -k 1 "$budget" "$cli" rm --force --volumes -- "$name" >/dev/null; then
        echo "listing $listings: removed leftover container $name"
      else
        echo "listing $listings: could not remove leftover container $name"
      fi
    done <<<"$listed"
    [[ $once == false ]] || break
    ((${EPOCHREALTIME//[!0-9]/} + 2300000 < end)) || break
    sleep 1
  done
  if [[ -z $seen ]] && ((rc == 0)); then
    echo "final container census of $prefix*: none in $listings listings over $((SECONDS - began)) s"
  else
    echo "final container census of $prefix*: FAILED (${seen:+leftovers:$seen; }$listings listings over $((SECONDS - began)) s)"
  fi
  return "$rc"
}

password_scan() {
  local arm value patterns=$work/password-patterns status=0 matched found=0 file hash hashes=''
  local -a files
  for arm in pass failure; do
    [[ -d $work/$arm ]] || continue
    if IFS= read -r value 2>/dev/null <"$work/$arm/password" && [[ $value =~ ^[0-9a-f]{32}$ ]]; then
      printf '%s\n' "$value" >>"$patterns" || { echo 'password scan: UNKNOWN (cannot write the private pattern file)'; return 1; }
      hash=$(printf '%s' "$value" | sha256sum) && [[ ${hash%% *} =~ ^[0-9a-f]{64}$ ]] ||
        { echo "password scan: UNKNOWN (cannot hash the $arm arm's password)"; return 1; }
      hashes+="$arm ${hash%% *}"$'\n'
    else
      echo "password scan: UNKNOWN (the $arm arm kept no readable password)"
      return 1
    fi
  done
  [[ -s $patterns ]] || { echo 'password scan: UNKNOWN (no arm kept a password)'; return 1; }
  find "$evidence" -type f ! -path "$evidence/password-scan.txt" ! -path "$evidence/password-sha256.txt" -print0 >"$work/evidence-files" ||
    { echo "password scan: UNKNOWN (find exited $? under $evidence)"; return 1; }
  mapfile -d '' files < <(sort -z "$work/evidence-files") || { echo 'password scan: UNKNOWN (cannot sort the evidence file list)'; return 1; }
  ((${#files[@]} > 0)) || { echo "password scan: UNKNOWN (found no evidence file under $evidence)"; return 1; }
  printf '%s' "$hashes" >"$evidence/password-sha256.txt" || { echo 'password scan: UNKNOWN (cannot write password-sha256.txt)'; return 1; }
  files+=("$evidence/password-sha256.txt")
  matched=$(grep -lF -f "$patterns" -- "${files[@]}") || status=$?
  ((status <= 1)) || { echo "password scan: UNKNOWN (grep exited $status over ${#files[@]} files)"; return 1; }
  for file in "${files[@]}"; do printf 'scanned %s\n' "${file#"$evidence"/}"; done
  [[ -z $matched ]] || found=$(grep -c . <<<"$matched")
  echo "password scan: ${#files[@]} files, $found matches"
  [[ -z $matched ]] || { printf 'password found in %s\n' "${matched//$'\n'/ }"; return 1; }
}

redact_stream() {
  local said
  local -a interactive=()
  trap '' INT TERM HUP
  export LC_ALL=C
  if said=$(awk -W interactive 'BEGIN {exit}' 2>&1) && [[ -z $said ]]; then interactive=(-W interactive); fi
  exec awk "${interactive[@]}" -v pass="$work/pass/password" -v failure="$work/failure/password" '
    function secret(file,   value, got) {
      value = ""
      got = (getline value < file)
      close(file)
      return (got > 0 && length(value) == 32 && value !~ /[^0-9a-f]/) ? value : ""
    }
    function runs(line,   out, run) {
      out = ""
      while (match(line, /[0-9a-fA-F]+/)) {
        run = substr(line, RSTART, RLENGTH)
        out = out substr(line, 1, RSTART - 1) ((RLENGTH == 32 && run !~ /[A-F]/) ? "[redacted]" : run)
        line = substr(line, RSTART + RLENGTH)
      }
      return out line
    }
    {
      p = secret(pass)
      f = secret(failure)
      if (p != "") gsub(p, "[redacted]")
      if (f != "") gsub(f, "[redacted]")
      print runs($0)
      fflush()
    }'
}

close_stream() {
  local end=$1 status=0
  [[ -n ${redactor:-} ]] || return 0
  ((end <= ${EPOCHREALTIME//[!0-9]/} + 5000000)) || end=$((${EPOCHREALTIME//[!0-9]/} + 5000000))
  exec 1>&"$raw_out" 2>&"$raw_err"
  while kill -0 "$redactor" 2>/dev/null && ((${EPOCHREALTIME//[!0-9]/} < end)); do sleep 0.1 || true; done
  if kill -0 "$redactor" 2>/dev/null; then
    echo 'daemon-dispatch-skew live: the output redactor still ran at the end of its close budget, at most 5 s after the launcher closed its output' >&2
    return 1
  fi
  wait "$redactor" || status=$?
  ((status == 0)) || { echo "daemon-dispatch-skew live: the output redactor exited $status" >&2; return 1; }
}

exit_signal() {
  exit_cancelled=true
  echo 'skew run interrupted during its exit; the exit goes on and the run fails' | tee -a "$evidence/interrupted.txt" || true
}

on_signal() {
  if [[ " ${FUNCNAME[*]} " != *" finish "* ]]; then
    interrupt_group
    return
  fi
  exit_signal
  [[ ${exit_decided:-false} == false ]] || exit 1
}

exit_steps() {
  local rc=0
  step exit-steps-start || rc=1
  final_census "$1" | tee "$evidence/final-census.txt" || rc=1
  step census-done || rc=1
  parent_limits | tee "$evidence/cgroups-final.txt" || true
  password_scan | tee "$evidence/password-scan.txt" || rc=1
  step exit-steps-done || rc=1
  return "$rc"
}

shielded() {
  local end=$1 floor=$((${EPOCHREALTIME//[!0-9]/} + 2000000)) pid
  shift
  ((end >= floor)) || end=$floor
  set -m
  {
    trap '' INT TERM HUP
    "$@"
  } </dev/null &
  pid=$!
  set +m
  while kill -0 -- "-$pid" 2>/dev/null && ((${EPOCHREALTIME//[!0-9]/} < end)); do sleep 0.1 || true; done
  if kill -0 -- "-$pid" 2>/dev/null; then
    echo "daemon-dispatch-skew live: $1 still ran at the end of its exit budget, or a process it started did; sent SIGKILL to its process group" >&2
    kill -KILL -- "-$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    return 1
  fi
  wait "$pid"
}

finish() {
  local rc=$? now=${EPOCHREALTIME//[!0-9]/} end steps_end close_end
  trap on_signal INT TERM HUP
  trap - EXIT
  end=$((now + 15000000)) steps_end=$((now + 20000000)) close_end=$((now + 25000000))
  if [[ -n $interrupted_at ]]; then
    end=$((now + 12000000))
    ((end <= interrupted_at + 19000000)) || end=$((interrupted_at + 19000000))
    steps_end=$((interrupted_at + 22000000)) close_end=$((interrupted_at + 27000000))
  fi
  shielded "$steps_end" exit_steps "$end" || ((rc)) || rc=1
  close_stream "$close_end" || ((rc)) || rc=1
  shielded "$((close_end + 2000000))" rm -rf -- "$work" || ((rc)) || rc=1
  exit_decided=true
  [[ ${exit_cancelled:-false} == false ]] || rc=1
  exit "$rc"
}

if (($# == 0)); then
  unset DOCKER_CONTEXT
  mkdir -p "$evidence"
  work=$(mktemp -d "${TEST_TMPDIR:?}/skew-live.XXXXXXXX")
  group='' interrupted=false interrupted_at='' rc=0 redactor='' exit_cancelled=false exit_decided=false
  trap finish EXIT
  trap on_signal INT TERM HUP
  resolved_work=$(realpath "$work") || fail 'cannot resolve the scratch directory'
  work=$resolved_work
  export SKEW_WORK=$work
  exec {raw_out}>&1 {raw_err}>&2
  exec > >(redact_stream) 2>&1
  redactor=$!
  step launcher-start || fail 'cannot write timing.txt'
  { parent_limits || true; } | tee "$evidence/cgroups-start.txt" || fail 'cannot write cgroups-start.txt'
  set +m
  setsid -w "$runfiles/${SKEW_WITH_TOOLS:?}" --with-tools &
  group=$!
  [[ $interrupted == false ]] || interrupt_group
  wait "$group" || rc=$?
  exit "$rc"
fi
[[ $# == 1 && $1 == --with-tools ]] || fail 'unexpected test arguments'
pgid=$(ps -o pgid= -p "$$") || fail 'cannot read the test process group'
[[ ${pgid//[[:space:]]/} == "$$" ]] || fail "test process $$ does not lead its process group ($pgid)"
actual_cgroup=$(awk -F: '$1 == "0" {print $3}' /proc/self/cgroup) || actual_cgroup="UNKNOWN (awk exited $?)"
printf 'process cgroup %s; LEGION_TEST_NET_CGROUP %s; recorded, no verdict\n' "${actual_cgroup:-UNKNOWN (no 0:: line)}" "$test_cgroup" |
  tee -a "$evidence/cgroups-start.txt"
trap 'interrupted=true' INT TERM HUP
interrupted=false sampler=''

work=${SKEW_WORK:?}
step tools-ready
mkdir -p "$work/home"
export HOME=$work/home GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
SKEW_DOCKER=$(command -v docker)
repo=$work/source

python3 -c 'import json, re, sys; print("Python", sys.version.split()[0], sys.executable)' |
  tee "$evidence/python.txt" || fail 'the skew script needs the grade image Python 3 interpreter and standard library'

version=$(timeout --foreground -k 2 30 "$SKEW_DOCKER" version --format '{{.Server.Version}}') ||
  fail "cannot read the Docker server version (docker version exited $?)"
[[ -n $version ]] || fail 'cannot read the Docker server version (docker version printed nothing)'
printf 'Docker server %s\n' "$version" | tee "$evidence/docker-version.txt"
printf '%s\n' "$SKEW_DOCKER" >"$work/docker-cli"
step docker-version-done
export SKEW_POSTGRES=$runfiles/${SKEW_POSTGRES_BINARY:?}
daemon=a8d1243215896292303a83ca01ebe3213e20485f
dispatch=05cdb479489f0cb6fca2362c549173e3d85161d2
git init -q --template= --object-format=sha1 "$repo"
link_skew_repo "$repo" "$runfiles/${SKEW_REPO_OBJECTS:?}" "$runfiles/${SKEW_REPO_SHALLOW:?}" "$runfiles/${SKEW_REPO_RECORD:?}" \
  "$daemon" e1bb7969bac5f60267fcc32de148782c909a5b50 "$dispatch" 96936e289b64c565941acc076dff9ca18bae9ab4 "$evidence/sources.txt"
mkdir -p "$work/trees"
ln -s "$runfiles/${SKEW_DAEMON_TREE:?}" "$work/trees/$daemon"
ln -s "$runfiles/${SKEW_DISPATCH_TREE:?}" "$work/trees/$dispatch"
step repo-linked
test_binary=$runfiles/${SKEW_DAEMON_BINARY:?}
test2json=$runfiles/${SKEW_TEST2JSON:?}
check_build_record daemon "$test_binary" "$runfiles/${SKEW_DAEMON_RECORD:?}" "$daemon" \
  e1bb7969bac5f60267fcc32de148782c909a5b50 "$work/daemon-record.txt" >/dev/null &
daemon_check=$! dispatch_status=0
(check_build_record dispatch "$runfiles/${SKEW_DISPATCH_BINARY:?}" "$runfiles/${SKEW_DISPATCH_RECORD:?}" "$dispatch" \
  96936e289b64c565941acc076dff9ca18bae9ab4 "$work/dispatch-record.txt" >/dev/null) || dispatch_status=$?
wait "$daemon_check" && ((dispatch_status == 0)) || exit 1
cat -- "$work/daemon-record.txt" "$work/dispatch-record.txt" | tee -a "$evidence/sources.txt" ||
  fail 'cannot keep the build records in sources.txt'
step records-checked
mkdir -p "$work/envoy"
ln -s "$runfiles/$SKEW_DISPATCH_BINARY" "$work/envoy/dispatch"
mkdir -p "$repo/scripts/e2e"
cp -- "$here/daemon-dispatch-skew.sh" "$repo/scripts/e2e/"

sample_database() {
  local pid=$1 rows
  while kill -0 "$pid" 2>/dev/null; do
    if [[ -s $SKEW_ARM_PRIVATE/container ]] && rows=$(sample_rows); then
      printf '%s\n' "$rows" >>"$SKEW_ARM_EVIDENCE/pg-stat-samples.tsv"
      printf '%s\n' "$rows" >"$SKEW_ARM_EVIDENCE/pg-stat-last.tsv"
    fi
    sleep 0.2
  done
}

check_cleanup() {
  local listed containers envfile='' workdirs files status=0
  local rc=0
  containers=$(list_arm_containers) || { status=$?; containers="UNKNOWN (docker ps exited $status)"; }
  listed=$(git -C "$repo" worktree list --porcelain | awk '/^worktree / {print}') || listed=UNKNOWN
  if [[ -s $SKEW_ARM_PRIVATE/env-file ]]; then envfile=$(<"$SKEW_ARM_PRIVATE/env-file"); fi
  workdirs=$(find "$SKEW_ARM_PRIVATE/tmp" -maxdepth 1 -name 'daemon-dispatch-skew.*' -print) || workdirs=UNKNOWN
  files=$(find "$SKEW_ARM_PRIVATE/tmp" -name postgres.env -print) || files=UNKNOWN
  printf 'docker ps -a matches: %s\nregistered worktrees: %s\nscript work directories: %s\npostgres.env matches: %s\n' \
    "${containers:-none}" "$listed" "${workdirs:-none}" "${files:-none}"
  [[ -z $containers && $listed == "worktree $repo" && -z $workdirs && -z $files ]] || rc=1
  if [[ -z $envfile ]]; then
    echo 'owned env file: UNKNOWN (the script never handed Docker a file)'
    rc=1
  elif [[ -e $envfile || -L $envfile ]]; then
    echo "owned env file remains: $envfile"
    rc=1
  else
    echo "owned env file removed: $envfile"
  fi
  return "$rc"
}

arm_error() {
  tail -n 80 "$SKEW_ARM_PRIVATE/script.log" | sanitize_log | cut -b 1-1000 >"$SKEW_ARM_EVIDENCE/unexpected.log" ||
    echo "daemon-dispatch-skew live: could not keep the tail of the $SKEW_ARM arm's log in unexpected.log" >&2
  fail "$*"
}

check_final_evidence() {
  local final=$SKEW_ARM_EVIDENCE/postgres-final.txt tsv=$SKEW_ARM_EVIDENCE/pg-stat-final.tsv rows='' ms
  local -a lines reasons=()
  if ! mapfile -t lines 2>/dev/null <"$final"; then
    echo 'final evidence: UNKNOWN (cannot read postgres-final.txt)'
    return 1
  fi
  ((${#lines[@]} == 4)) || reasons+=("postgres-final.txt holds ${#lines[@]} lines, not 4")
  [[ ${lines[0]:-} =~ ^memory\.peak=[1-9][0-9]*$ ]] || reasons+=("${lines[0]:-no memory.peak line}")
  memory_events_clean "${lines[1]:-}" || reasons+=("${lines[1]:-no memory.events line}")
  if [[ ${lines[2]:-} =~ ^pg_stat_database=[1-9][0-9]*\ rows\ in\ pg-stat-final\.tsv$ ]]; then
    rows=${lines[2]#pg_stat_database=}
    rows=${rows%% *}
    awk -F '\t' -v want="$rows" '
      NR == 1 { ok = $1 == "sample_utc" && NF == 2 && $2 ~ /^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z$/; next }
      NR == 2 { ok = ok && $0 == "datname\tnumbackends\txact_commit\ttup_inserted\ttup_returned"; next }
      { n++; if (!(NF == 5 && $1 != "" && $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ && $4 ~ /^[0-9]+$/ && $5 ~ /^[0-9]+$/)) { bad++; printf "pg-stat-final.tsv line %d is no row of a name and four counts: %s\n", NR, substr($0, 1, 200) } }
      END { if (!ok) print "pg-stat-final.tsv has no sample_utc line and header"; if (n != want) printf "pg-stat-final.tsv holds %d rows, not %d\n", n, want; exit !(ok && !bad && n == want) }
    ' "$tsv" >"$SKEW_ARM_PRIVATE/final-tsv.txt" 2>&1 || reasons+=("$(paste -sd ';' "$SKEW_ARM_PRIVATE/final-tsv.txt" 2>/dev/null || echo 'cannot read pg-stat-final.tsv')")
  else
    reasons+=("${lines[2]:-no pg_stat_database line}")
  fi
  if [[ ${lines[3]:-} =~ ^final_reads_ms=[0-9]+$ ]]; then
    ms=${lines[3]#final_reads_ms=}
    ((10#$ms <= 5000)) || reasons+=("the final reads took $ms ms, more than 5000")
  else
    reasons+=("${lines[3]:-no final_reads_ms line}")
  fi
  if ((${#reasons[@]})); then
    printf 'final evidence: FAILED: %s\n' "${reasons[@]}"
    return 1
  fi
  echo "final evidence: ${lines[0]}; oom_kill 0 and oom_group_kill 0;${rows:+ $rows rows in pg-stat-final.tsv;} final reads in $ms ms"
}

check_database() {
  local arm=$1 log=$2 lines container bridge before after bytes count key
  local lsn='^[0-9A-F]+/[0-9A-F]+$'
  local -a reasons=()
  lines=$({ grep -E '^(postgres .+ on .+:5432, max_connections [0-9]+|test DSN .+|wal_(lsn_before|lsn_after|bytes_during)_go_test=.*)$' "$log" || (($? == 1)); }) ||
    { echo 'database evidence: UNKNOWN (cannot read the script log)'; return 1; }
  [[ -z $lines ]] || printf '%s\n' "$lines"
  container=$(<"$SKEW_ARM_PRIVATE/container") || { echo 'database evidence: UNKNOWN (cannot read the verified container name)'; return 1; }
  bridge=$(grep -x 'bridge_address=[0-9a-f.:][0-9a-f.:]*' "$SKEW_ARM_EVIDENCE/postgres-limits.txt") ||
    { echo 'database evidence: UNKNOWN (postgres-limits.txt holds no bridge_address)'; return 1; }
  [[ $bridge != *$'\n'* ]] || { echo 'database evidence: FAILED: postgres-limits.txt holds more than one bridge_address'; return 1; }
  bridge=${bridge#bridge_address=}
  for key in '^postgres ' '^test DSN ' '^wal_lsn_before_go_test=' '^wal_lsn_after_go_test=' '^wal_bytes_during_go_test='; do
    count=$(grep -c -- "$key" <<<"$lines") || true
    [[ $count == 1 ]] || reasons+=("the script log holds ${count:-no} lines matching $key, not 1")
  done
  [[ $(grep -cxF -- "postgres $container on $bridge:5432, max_connections 1039" <<<"$lines") == 1 ]] ||
    reasons+=("no line says the verified container $container at its bridge address $bridge allows 1039 connections")
  [[ $(grep -cxF -- "test DSN postgres://postgres@$bridge:5432/postgres?sslmode=disable" <<<"$lines") == 1 ]] ||
    reasons+=("the test DSN does not point at $bridge:5432, the bridge address of $container")
  before=$(sed -n 's/^wal_lsn_before_go_test=//p' <<<"$lines")
  after=$(sed -n 's/^wal_lsn_after_go_test=//p' <<<"$lines")
  bytes=$(sed -n 's/^wal_bytes_during_go_test=//p' <<<"$lines")
  [[ $before =~ $lsn ]] || reasons+=("wal_lsn_before_go_test=${before:-missing}")
  [[ $after =~ $lsn ]] || reasons+=("wal_lsn_after_go_test=${after:-missing}")
  [[ $bytes =~ ^(0|[1-9][0-9]*)$ ]] || reasons+=("wal_bytes_during_go_test=${bytes:-missing}, not a count")
  if ((${#reasons[@]})); then
    printf 'database evidence: FAILED: %s\n' "${reasons[@]}"
    return 1
  fi
  printf '%s\n' "$bytes" >"$SKEW_ARM_PRIVATE/wal-bytes" || { echo 'database evidence: UNKNOWN (cannot keep the WAL count)'; return 1; }
  echo "database evidence: the test DSN points at $container on $bridge:5432; the cluster wrote $bytes bytes of WAL during the test binary run, from $before to $after"
}

record_samples() {
  local samples='none (no pg-stat-samples.tsv)' file=$SKEW_ARM_EVIDENCE/pg-stat-samples.tsv
  if [[ -e $file ]]; then
    samples=$(awk '$1 == "sample_utc" {n++} END {print n + 0}' "$file") || samples='UNKNOWN (cannot read pg-stat-samples.tsv)'
  fi
  echo "periodic pg_stat_database samples, supporting evidence with no pass or fail weight: $samples; the sampler exited $1"
}

name=TestTheDaemonReadsNoVersionThatStoresNoMarkdownAsEmptyAgainstScratchDispatch
package=github.com/sjawhar/legion/daemon/internal/daemon
run_arm() {
  local arm=$1 pattern=$2 rc=0 relay_status=0 cleanup_status=0 sample_status=0 output_status=0 final_status=0 database_status=0
  local log file relay relay_fd
  export SKEW_ARM=$arm SKEW_ARM_PRIVATE=$work/$arm SKEW_ARM_EVIDENCE=$evidence/$arm
  export DAEMON_DISPATCH_SKEW_PG_PREFIX="skew-live-${work##*.}-$arm"
  log=$SKEW_ARM_PRIVATE/script.log
  mkdir -p "$SKEW_ARM_EVIDENCE" "$SKEW_ARM_PRIVATE/tmp" "$SKEW_ARM_PRIVATE/out"
  step "arm-$arm-start"
  [[ $interrupted == false ]] || fail "$arm arm interrupted before startup"
  exec {relay_fd}> >(relay_script_output "$evidence/timing.txt" 3>&1 >"$log")
  relay=$!
  TMPDIR="$SKEW_ARM_PRIVATE/tmp" bash "$repo/scripts/e2e/daemon-dispatch-skew.sh" \
    --daemon-ref "$daemon" --dispatch-ref "$dispatch" --run "$pattern" --count 1 --out "$SKEW_ARM_PRIVATE/out" \
    --test-binary "$test_binary" --prebuilt-envoy "$work/envoy" --prebuilt-trees "$work/trees" --test2json "$test2json" \
    >&"$relay_fd" 2>&1 {relay_fd}>&- &
  child=$!
  exec {relay_fd}>&-
  if [[ $arm == pass ]]; then sample_database "$child" & sampler=$!; fi
  wait "$child" || rc=$?
  while [[ $interrupted == true ]] && kill -0 "$child" 2>/dev/null; do wait "$child" || rc=$?; done
  child=''
  wait "$relay" || relay_status=$?
  while [[ $interrupted == true ]] && kill -0 "$relay" 2>/dev/null; do wait "$relay" || relay_status=$?; done
  step "arm-$arm-script-done"
  if [[ -n $sampler ]]; then wait "$sampler" || sample_status=$?; sampler=''; fi

  printf '%s arm: script exited %s\n' "$arm" "$rc" | tee "$SKEW_ARM_EVIDENCE/exit.txt"
  keep_go_output "$log" "$SKEW_ARM_PRIVATE/out/test-binary.stderr.log" "$SKEW_ARM_EVIDENCE" "$SKEW_ARM_PRIVATE/out/test-binary.json" \
    "$SKEW_ARM_PRIVATE/out/test-binary.exit" "$package" || output_status=$?
  check_cleanup | tee "$SKEW_ARM_EVIDENCE/cleanup.txt" || cleanup_status=$?
  for file in env-file.txt cleanup-control.txt postgres-limits.txt postgres-final.txt go-failures.txt test-binary-stderr.txt; do
    if [[ -s $SKEW_ARM_EVIDENCE/$file ]]; then cat "$SKEW_ARM_EVIDENCE/$file"; fi
  done
  { grep -E '^(postgres .*max_connections [0-9]+|test DSN .+|wal_(lsn_before|lsn_after|bytes_during)_go_test=.*|SUMMARY .+|test binary exited .+|SKEW (PASS|FAIL.*)|skew-postgres: .+|daemon-dispatch-skew: .+)$' "$log" ||
    (($? == 1)); } | { grep -vE '^daemon-dispatch-skew: step ' || (($? == 1)); } | sanitize_log || arm_error "cannot read the $arm arm's script log"
  [[ $interrupted == false ]] || arm_error "$arm arm interrupted by SIGTERM or the Job deadline"
  ((relay_status == 0)) || arm_error "cannot copy the $arm arm's step times to timing.txt or its output to its script log"
  ((cleanup_status == 0)) || arm_error "$arm arm cleanup checks failed"
  ((output_status == 0)) || arm_error "$arm arm could not keep its test binary output in go-failures.txt and test-binary-stderr.txt"
  [[ -s $SKEW_ARM_PRIVATE/container ]] || arm_error "$arm arm did not verify a running Postgres container"
  check_final_evidence | tee "$SKEW_ARM_EVIDENCE/final-evidence.txt" || final_status=$?
  check_database "$arm" "$log" | tee "$SKEW_ARM_EVIDENCE/database.txt" || database_status=$?
  if [[ $arm == pass ]]; then
    record_samples "$sample_status" | tee "$SKEW_ARM_EVIDENCE/pg-stat-sampler.txt" ||
      echo 'daemon-dispatch-skew live: could not write pg-stat-sampler.txt' >&2
  fi

  if [[ $arm == failure ]]; then
    failure_arm_rejected "$rc" "$SKEW_ARM_PRIVATE/out" "$package" test-binary | tee "$SKEW_ARM_EVIDENCE/failure-decision.txt" ||
      arm_error 'failure arm did not reject a selector that matched no Go test'
  else
    [[ $rc == 0 ]] || arm_error "pass arm exited $rc"
  fi
  ((final_status == 0)) || arm_error "$arm arm has no complete final evidence from before the removal of its Postgres"
  ((database_status == 0)) || arm_error "$arm arm cannot show that its tests used its limited Postgres"
  if [[ $arm == failure ]]; then
    echo 'failure arm: the ^$ selector matched no Go test and the skew script rejected the run' | tee "$SKEW_ARM_EVIDENCE/failure.txt"
    step "arm-$arm-done"
    return
  fi
  jq -Rrse --arg name "$name" --arg package "$package" -f "$here/daemon-dispatch-skew-event.jq" "$SKEW_ARM_PRIVATE/out/test-binary.json" |
    tee "$SKEW_ARM_EVIDENCE/named-test.json" || arm_error "pass arm recorded no single passing terminal event of $name in $package"
  step "arm-$arm-done"
}

case $SKEW_LIVE_ARM in
  pass)
    run_arm pass "^$name\$"
    wal_floor "$(<"$work/pass/wal-bytes")" | tee -a "$evidence/pass/database.txt" ||
      fail 'the pass arm cannot show that its named test wrote to its limited Postgres'
    ;;
  failure)
    run_arm failure '^$'
    wal_ceiling "$(<"$work/failure/wal-bytes")" | tee -a "$evidence/failure/database.txt" ||
      fail 'the failure arm wrote more WAL than a run of no Go test may'
    ;;
esac
