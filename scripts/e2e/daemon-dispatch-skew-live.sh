#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'daemon-dispatch-skew live: %s\n' "$*" >&2; exit 1; }
runfiles=${TEST_SRCDIR:?}
pack_state=$runfiles/${SKEW_PACK_STATE:?}
missing=$(cat -- "$pack_state" 2>/dev/null) || fail "cannot read the pack state $pack_state"
[[ -z $missing ]] || fail "missing inputs: $missing"
[[ ${LEGION_TEST_DOCKER_HOST:-} == unix://*/legion-test-docker/docker.sock &&
   ${LEGION_TEST_NET_CGROUP:-} == /init/legion-test-net/tests ]] || fail 'requires an isolated --grade-docker Job'
umask 077
evidence=$(realpath -m "${TEST_UNDECLARED_OUTPUTS_DIR:?}")
cgroup_root=/sys/fs/cgroup
test_cgroup=$LEGION_TEST_NET_CGROUP
docker_cgroup=${test_cgroup%/tests}/dockerd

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
  local end=$1 cli prefix=skew-live-${work##*.}- listed name status listings=0 began=$SECONDS rc=0 seen='' arm intended='' budget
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
  trap '' INT TERM HUP
  export LC_ALL=C
  exec awk -v pass="$work/pass/password" -v failure="$work/failure/password" '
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
  final_census "$1" | tee "$evidence/final-census.txt" || rc=1
  parent_limits | tee "$evidence/cgroups-final.txt" || rc=1
  password_scan | tee "$evidence/password-scan.txt" || rc=1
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
  if [[ -n $guard ]]; then kill "$guard" 2>/dev/null || true; wait "$guard" 2>/dev/null || true; fi
  if [[ -s $evidence/memory-guard.txt ]]; then rc=1; cat "$evidence/memory-guard.txt" || true; fi
  shielded "$steps_end" exit_steps "$end" || ((rc)) || rc=1
  close_stream "$close_end" || ((rc)) || rc=1
  shielded "$((close_end + 2000000))" rm -rf -- "$work" || ((rc)) || rc=1
  exit_decided=true
  [[ ${exit_cancelled:-false} == false ]] || rc=1
  exit "$rc"
}

watch_memory() {
  local owner=$1 reason
  while kill -0 "$owner" 2>/dev/null; do
    reason=''
    if ! read_parent_memory; then
      reason='UNKNOWN: cannot read the private parent cgroup memory.current or memory.stat'
    elif ((parent_working_set > 30 * 1024 * 1024 * 1024)); then
      reason="parent working set=$parent_working_set bytes exceeds 30 GiB"
    fi
    if [[ -n $reason ]]; then
      { printf '%s\n' "$reason" && print_parent_memory; } >"$evidence/memory-guard.txt" ||
        printf 'skew memory guard could not write evidence: %s\n' "$reason" >&2 || true
      kill -TERM "$owner" 2>/dev/null || true
      return 0
    fi
    sleep 1
  done
}

if (($# == 0)); then
  unset DOCKER_CONTEXT
  mkdir -p "$evidence"
  work=$(mktemp -d "${TEST_TMPDIR:?}/skew-live.XXXXXXXX")
  guard='' group='' interrupted=false interrupted_at='' rc=0 redactor='' exit_cancelled=false exit_decided=false
  trap finish EXIT
  trap on_signal INT TERM HUP
  resolved_work=$(realpath "$work") || fail 'cannot resolve the scratch directory'
  work=$resolved_work
  export SKEW_WORK=$work
  exec {raw_out}>&1 {raw_err}>&2
  exec > >(redact_stream) 2>&1
  redactor=$!
  parent_limits | tee "$evidence/cgroups-start.txt" || fail 'UNKNOWN: cannot read parent memory.current or memory.stat'
  read -r parent_memory <"$cgroup_root/memory.max" || fail 'cannot read parent memory.max'
  [[ $parent_memory == 34359738368 ]] || fail "parent memory.max is $parent_memory, expected 32 GiB"
  watch_memory "$$" &
  guard=$!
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
actual_cgroup=$(awk -F: '$1 == "0" {print $3}' /proc/self/cgroup)
[[ $actual_cgroup == "$test_cgroup" ]] || fail "test is outside its isolated cgroup: $actual_cgroup"
trap 'interrupted=true' INT TERM HUP
interrupted=false sampler=''

here=$(cd "$(dirname "$0")" && pwd -P)
work=${SKEW_WORK:?}
mkdir -p "$work/bin" "$work/home"
export HOME=$work/home GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export SKEW_DOCKER
SKEW_DOCKER=$(command -v docker)
printf '%s\n' "$SKEW_DOCKER" >"$work/docker-cli"
ln -s "$here/daemon-dispatch-skew-docker.sh" "$work/bin/docker"
repo=$work/source

python3 -c 'import json, re, sys; print("Python", sys.version.split()[0], sys.executable)' |
  tee "$evidence/python.txt" || fail 'the skew script needs the grade image Python 3 interpreter and standard library'

version=$(timeout --foreground -k 2 30 "$SKEW_DOCKER" version --format '{{.Server.Version}}') ||
  fail "cannot read the Docker server version (docker version exited $?)"
[[ -n $version ]] || fail 'cannot read the Docker server version (docker version printed nothing)'
printf 'Docker server %s\n' "$version" | tee "$evidence/docker-version.txt"
daemon=a8d1243215896292303a83ca01ebe3213e20485f
dispatch=05cdb479489f0cb6fca2362c549173e3d85161d2
git init -q --template= --object-format=sha1 "$repo"
proxies=()
for source in daemon dispatch; do
  case $source in
    daemon)
      commit=$daemon tree=e1bb7969bac5f60267fcc32de148782c909a5b50
      modules=${SKEW_DAEMON_MODULES:?} made=${SKEW_DAEMON_MODULES_COMMIT:?}
      ;;
    dispatch)
      commit=$dispatch tree=96936e289b64c565941acc076dff9ca18bae9ab4
      modules=${SKEW_DISPATCH_MODULES:?} made=${SKEW_DISPATCH_MODULES_COMMIT:?}
      ;;
  esac
  "$here/import-daemon-dispatch-skew-pack.sh" "$repo" "${pack_state%/*}/$source-pack" "$commit" "$tree" |
    tee -a "$evidence/sources.txt"
  from=''
  read -r from 2>/dev/null <"$runfiles/$made" || fail "cannot read $made, the commit of the $source pack's Go modules"
  [[ $from == "$commit $tree" ]] || fail "the Go modules of $source-pack come from '$from', not from commit $commit tree $tree"
  [[ -d $runfiles/$modules && $runfiles/$modules != *[,\|#?%[:space:]]* ]] ||
    fail "$modules, the Go modules of $source-pack, is no directory, or its path holds a character that a GOPROXY file URL would split or decode: , | # ? % or a space"
  # -L: the runfiles tree may hold the directory, and each file in it, as a link.
  zips=$(find -L "$runfiles/$modules" -type f -name '*.zip' | wc -l) || fail "cannot count the module zips in $modules"
  ((zips > 0)) || fail "$modules, the Go modules of $source-pack, holds no module zip"
  printf 'skew pack: %s module zips for commit %s, from its own go.work, go.work.sum, go.mod and go.sum files, in %s\n' \
    "$zips" "$commit" "$modules" | tee -a "$evidence/sources.txt"
  proxies+=("file://$runfiles/$modules")
done
# The daemon's go test and the Dispatch build that its tests run share one environment: go test puts
# GOROOT/bin first on the tests' PATH and passes its own environment on. So GOPROXY holds both packs'
# trees, the daemon's first, and no other. go holds each module it reads to the go.sum and go.work.sum
# files of the build that reads it, and the skew script fails the run when go test changed a sums file.
# The target takes the Go SDK alone (go_sdk), so this is the whole Go environment, offline. The caches
# are under TEST_TMPDIR, where with-tools.sh puts them for the go tool, and not in the scratch
# directory: a test's build with GOFLAGS= leaves read-only module files.
GOPROXY=$(IFS=,; printf '%s' "${proxies[*]}")
go_dirs=${TEST_TMPDIR:?}/go
mkdir -p "$go_dirs/modcache" "$go_dirs/cache" "$go_dirs/path"
export GOPROXY GOFLAGS='-modcacherw -mod=readonly' GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' \
  GOINSECURE='' GOENV=off GOWORK='' GOTOOLCHAIN=local GOMODCACHE=$go_dirs/modcache GOCACHE=$go_dirs/cache \
  GOPATH=$go_dirs/path
printf 'skew pack: GOPROXY is the daemon pack'\''s modules, then the Dispatch pack'\''s; GOFLAGS=%s\n' "$GOFLAGS" |
  tee -a "$evidence/sources.txt"
mkdir -p "$repo/scripts/e2e"
cp -- "$here/daemon-dispatch-skew.sh" "$repo/scripts/e2e/"

sample_database() {
  local pid=$1 name rows
  while kill -0 "$pid" 2>/dev/null; do
    if [[ -s $SKEW_ARM_PRIVATE/container ]]; then
      name=$(<"$SKEW_ARM_PRIVATE/container")
      if rows=$("$work/bin/docker" --sample "$name"); then
        printf '%s\n' "$rows" >>"$SKEW_ARM_EVIDENCE/pg-stat-samples.tsv"
        printf '%s\n' "$rows" >"$SKEW_ARM_EVIDENCE/pg-stat-last.tsv"
      fi
    fi
    sleep 0.2
  done
}

check_cleanup() {
  local listed containers envfile='' workdirs files status=0
  local rc=0
  containers=$("$work/bin/docker" --list) || { status=$?; containers="UNKNOWN (docker ps exited $status)"; }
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

sanitize_log() {
  LC_ALL=C sed -E 's#(postgres(ql)?://[^/@:]+):[^/@]+@#\1:[redacted]@#g; s/[[:xdigit:]]{32}/[redacted]/g'
}

arm_error() {
  tail -n 80 "$SKEW_ARM_PRIVATE/script.log" | sanitize_log | cut -b 1-1000 >"$SKEW_ARM_EVIDENCE/unexpected.log" ||
    echo "daemon-dispatch-skew live: could not keep the tail of the $SKEW_ARM arm's log in unexpected.log" >&2
  fail "$*"
}

keep_go_output() {
  local log=$1 stderr=$2 kept=$3 events=$4
  # The record starts with one line for each failure, so it keeps its first 400 lines.
  bash "$here/daemon-dispatch-skew-go-failures.sh" "$log" "$events" | sanitize_log | cut -b 1-1000 |
    awk 'NR <= 400 {print} END {if (NR > 400) print "… " NR - 400 " more lines of the failure record left out"}' \
      >"$kept/go-failures.txt" || return 1
  if [[ -e $stderr ]]; then
    { grep -v '^go: downloading ' "$stderr" || (($? == 1)); } |
      sanitize_log | cut -b 1-1000 | tail -n 200 >"$kept/go-test-stderr.txt" || return 1
  elif grep -Eq '^go test exited [0-9]+$' "$log"; then
    echo "daemon-dispatch-skew live: go test ran, and its standard error file $stderr is missing" >&2
    return 1
  fi
}

check_final_evidence() {
  local arm=$1 final=$SKEW_ARM_EVIDENCE/postgres-final.txt tsv=$SKEW_ARM_EVIDENCE/pg-stat-final.tsv rows='' ms
  local -a lines reasons=()
  if ! mapfile -t lines 2>/dev/null <"$final"; then
    echo 'final evidence: UNKNOWN (cannot read postgres-final.txt)'
    return 1
  fi
  ((${#lines[@]} == 4)) || reasons+=("postgres-final.txt holds ${#lines[@]} lines, not 4")
  [[ ${lines[0]:-} =~ ^memory\.peak=[1-9][0-9]*$ ]] || reasons+=("${lines[0]:-no memory.peak line}")
  [[ ${lines[1]:-} =~ ^memory\.events=low\ [0-9]+\;\ high\ [0-9]+\;\ max\ [0-9]+\;\ oom\ [0-9]+\;\ oom_kill\ 0\;\ oom_group_kill\ 0$ ]] ||
    reasons+=("${lines[1]:-no memory.events line}")
  if [[ $arm == failure ]]; then
    [[ ${lines[2]:-} == 'pg_stat_database=not read in this arm' ]] || reasons+=("${lines[2]:-no pg_stat_database line}")
  elif [[ ${lines[2]:-} =~ ^pg_stat_database=[1-9][0-9]*\ rows\ in\ pg-stat-final\.tsv$ ]]; then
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
  if [[ $arm == pass ]]; then
    [[ $before =~ $lsn ]] || reasons+=("wal_lsn_before_go_test=${before:-missing}")
    [[ $after =~ $lsn ]] || reasons+=("wal_lsn_after_go_test=${after:-missing}")
    [[ $bytes =~ ^[1-9][0-9]*$ ]] || reasons+=("wal_bytes_during_go_test=${bytes:-missing}, not a positive count")
  fi
  if ((${#reasons[@]})); then
    printf 'database evidence: FAILED: %s\n' "${reasons[@]}"
    return 1
  fi
  if [[ $arm == pass ]]; then
    echo "database evidence: the test DSN points at $container on $bridge:5432; the cluster wrote $bytes bytes of WAL during go test, from $before to $after"
  else
    echo "database evidence: the test DSN points at $container on $bridge:5432; the WAL readings have no weight in the failure arm"
  fi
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
  local arm=$1 pattern=$2 rc=0 cleanup_status=0 sample_status=0 output_status=0 final_status=0 database_status=0 log file
  export SKEW_ARM=$arm SKEW_ARM_PRIVATE=$work/$arm SKEW_ARM_EVIDENCE=$evidence/$arm
  export DAEMON_DISPATCH_SKEW_PG_PREFIX="skew-live-${work##*.}-$arm"
  log=$SKEW_ARM_PRIVATE/script.log
  mkdir -p "$SKEW_ARM_EVIDENCE" "$SKEW_ARM_PRIVATE/tmp" "$SKEW_ARM_PRIVATE/out"
  [[ $interrupted == false ]] || fail "$arm arm interrupted before startup"
  PATH="$work/bin:$PATH" TMPDIR="$SKEW_ARM_PRIVATE/tmp" bash "$repo/scripts/e2e/daemon-dispatch-skew.sh" \
    --daemon-ref "$daemon" --dispatch-ref "$dispatch" --run "$pattern" --count 1 --out "$SKEW_ARM_PRIVATE/out" \
    >"$log" 2>&1 &
  child=$!
  if [[ $arm == pass ]]; then sample_database "$child" & sampler=$!; fi
  wait "$child" || rc=$?
  while [[ $interrupted == true ]] && kill -0 "$child" 2>/dev/null; do wait "$child" || rc=$?; done
  child=''
  if [[ -n $sampler ]]; then wait "$sampler" || sample_status=$?; sampler=''; fi

  printf '%s arm: script exited %s\n' "$arm" "$rc" | tee "$SKEW_ARM_EVIDENCE/exit.txt"
  keep_go_output "$log" "$SKEW_ARM_PRIVATE/out/go-test.stderr.log" "$SKEW_ARM_EVIDENCE" "$SKEW_ARM_PRIVATE/out/go-test.json" ||
    output_status=$?
  check_cleanup | tee "$SKEW_ARM_EVIDENCE/cleanup.txt" || cleanup_status=$?
  for file in env-file.txt cleanup-control.txt postgres-limits.txt postgres-final.txt go-failures.txt go-test-stderr.txt; do
    if [[ -s $SKEW_ARM_EVIDENCE/$file ]]; then cat "$SKEW_ARM_EVIDENCE/$file"; fi
  done
  { grep -E '^(postgres .*max_connections [0-9]+|test DSN .+|wal_(lsn_before|lsn_after|bytes_during)_go_test=.*|SUMMARY .+|go test exited [0-9]+|SKEW (PASS|FAIL.*)|skew Docker: .+)$' "$log" ||
    (($? == 1)); } | sanitize_log || arm_error "cannot read the $arm arm's script log"
  [[ $interrupted == false ]] || arm_error "$arm arm interrupted by SIGTERM or the Job deadline"
  ((cleanup_status == 0)) || arm_error "$arm arm cleanup checks failed"
  ((output_status == 0)) || arm_error "$arm arm could not keep its go test output in go-failures.txt and go-test-stderr.txt"
  [[ -s $SKEW_ARM_PRIVATE/container ]] || arm_error "$arm arm did not verify a running Postgres container"
  check_final_evidence "$arm" | tee "$SKEW_ARM_EVIDENCE/final-evidence.txt" || final_status=$?
  check_database "$arm" "$log" | tee "$SKEW_ARM_EVIDENCE/database.txt" || database_status=$?
  if [[ $arm == pass ]]; then
    record_samples "$sample_status" | tee "$SKEW_ARM_EVIDENCE/pg-stat-sampler.txt" ||
      echo 'daemon-dispatch-skew live: could not write pg-stat-sampler.txt' >&2
  fi

  if [[ $arm == failure ]]; then
    if ! { [[ $rc == 1 ]] && grep -Fxq 'go test exited 0' "$log" &&
      grep -Fxq 'SUMMARY UNKNOWN: no test reported a result' "$log" && grep -Fxq 'SKEW FAIL' "$log"; }; then
      arm_error 'failure arm did not reject a selector that matched no Go test'
    fi
  else
    [[ $rc == 0 ]] || arm_error "pass arm exited $rc"
  fi
  ((final_status == 0)) || arm_error "$arm arm has no complete final evidence from before the removal of its Postgres"
  ((database_status == 0)) || arm_error "$arm arm cannot show that its tests used its limited Postgres"
  if [[ $arm == failure ]]; then
    echo 'failure arm: the ^$ selector matched no Go test and the skew script rejected the run' | tee "$SKEW_ARM_EVIDENCE/failure.txt"
    return
  fi
  jq -Rrse --arg name "$name" --arg package "$package" -f "$here/daemon-dispatch-skew-event.jq" "$SKEW_ARM_PRIVATE/out/go-test.json" |
    tee "$SKEW_ARM_EVIDENCE/named-go-test.json" || arm_error "pass arm recorded no single passing terminal event of $name in $package"
}

run_arm pass "^$name\$"
run_arm failure '^$'
