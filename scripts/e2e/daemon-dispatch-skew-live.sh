#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'daemon-dispatch-skew live: %s\n' "$*" >&2; exit 1; }
runfiles=${TEST_SRCDIR:?}
pack_state=$runfiles/${SKEW_PACK_STATE:?}
missing=$(<"$pack_state")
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
  local pid=$1 until=$((SECONDS + 20))
  kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
  while kill -0 -- "-$pid" 2>/dev/null && ((SECONDS < until)); do sleep 0.2 || true; done
  if kill -0 -- "-$pid" 2>/dev/null; then
    echo 'skew process group still running after 20 s; sent SIGKILL' | tee -a "$evidence/interrupted.txt" || true
    kill -KILL -- "-$pid" 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || true
}

interrupt_group() {
  interrupted=true
  [[ -n $group ]] || return 0
  trap '' INT TERM HUP
  echo 'skew run interrupted; sent SIGTERM to the test process group' | tee "$evidence/interrupted.txt" || true
  stop_group "$group"
  exit 1
}

final_census() {
  local cli prefix=skew-live-${work##*.}- listed name status=0
  if [[ ! -s $work/docker-cli ]]; then
    if [[ -d $work/pass || -d $work/failure ]]; then
      echo "final container census of $prefix*: UNKNOWN (the run recorded no Docker CLI)"
      return 1
    fi
    echo "final container census of $prefix*: not taken, since no arm started"
    return 0
  fi
  cli=$(<"$work/docker-cli")
  listed=$(DOCKER_HOST=$LEGION_TEST_DOCKER_HOST timeout -k 1 2 "$cli" ps -a --filter "name=^/$prefix" --format '{{.Names}}') || status=$?
  if ((status != 0)); then
    echo "final container census of $prefix*: UNKNOWN (docker ps exited $status)"
    return 1
  fi
  echo "final container census of $prefix*: ${listed:-none}"
  [[ -n $listed ]] || return 0
  while IFS= read -r name; do
    if [[ $name =~ ^$prefix(pass|failure)-[0-9a-f]{8}$ ]] &&
      DOCKER_HOST=$LEGION_TEST_DOCKER_HOST timeout -k 1 3 "$cli" rm --force --volumes -- "$name" >/dev/null; then
      echo "removed leftover container $name"
    else
      echo "could not remove leftover container $name"
    fi
  done <<<"$listed"
  return 1
}

password_scan() {
  local arm value patterns=$work/password-patterns status=0 matched found=0
  local -a files
  for arm in pass failure; do
    [[ -d $work/$arm ]] || continue
    if IFS= read -r value 2>/dev/null <"$work/$arm/password" && [[ $value =~ ^[0-9a-f]{32}$ ]]; then
      printf '%s\n' "$value" >>"$patterns" || { echo 'password scan: UNKNOWN (cannot write the private pattern file)'; return 1; }
    else
      echo "password scan: UNKNOWN (the $arm arm kept no readable password)"
      return 1
    fi
  done
  [[ -s $patterns ]] || { echo 'password scan: UNKNOWN (no arm kept a password)'; return 1; }
  find "$evidence" -type f -print0 >"$work/evidence-files" || { echo "password scan: UNKNOWN (find exited $? under $evidence)"; return 1; }
  mapfile -d '' files <"$work/evidence-files"
  ((${#files[@]} > 0)) || { echo "password scan: UNKNOWN (found no evidence file under $evidence)"; return 1; }
  matched=$(grep -lF -f "$patterns" -- "${files[@]}") || status=$?
  ((status <= 1)) || { echo "password scan: UNKNOWN (grep exited $status over ${#files[@]} files)"; return 1; }
  [[ -z $matched ]] || found=$(grep -c . <<<"$matched")
  echo "password scan: ${#files[@]} files, $found matches"
  [[ -z $matched ]] || { printf 'password found in %s\n' "${matched//$'\n'/ }"; return 1; }
}

finish() {
  local rc=$?
  trap - EXIT
  trap '' INT TERM HUP
  if [[ -n $guard ]]; then kill "$guard" 2>/dev/null || true; wait "$guard" 2>/dev/null || true; fi
  if [[ -s $evidence/memory-guard.txt ]]; then rc=1; cat "$evidence/memory-guard.txt" || true; fi
  final_census | tee "$evidence/final-census.txt" || rc=1
  parent_limits | tee "$evidence/cgroups-final.txt" || rc=1
  password_scan | tee "$evidence/password-scan.txt" || rc=1
  rm -rf -- "$work" || rc=1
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
  guard='' group='' interrupted=false rc=0
  trap finish EXIT
  trap interrupt_group INT TERM HUP
  resolved_work=$(realpath "$work") || fail 'cannot resolve the scratch directory'
  work=$resolved_work
  export SKEW_WORK=$work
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

version=$("$SKEW_DOCKER" version --format '{{.Server.Version}}')
[[ -n $version ]] || fail 'cannot read the Docker server version'
printf 'Docker server %s\n' "$version" | tee "$evidence/docker-version.txt"
daemon=a8d1243215896292303a83ca01ebe3213e20485f
dispatch=05cdb479489f0cb6fca2362c549173e3d85161d2
git init -q --template= --object-format=sha1 "$repo"
for source in daemon dispatch; do
  case $source in
    daemon) commit=$daemon tree=e1bb7969bac5f60267fcc32de148782c909a5b50 ;;
    dispatch) commit=$dispatch tree=96936e289b64c565941acc076dff9ca18bae9ab4 ;;
  esac
  "$here/import-daemon-dispatch-skew-pack.sh" "$repo" "${pack_state%/*}/$source-pack" "$commit" "$tree" |
    tee -a "$evidence/sources.txt"
done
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
  tail -n 80 "$SKEW_ARM_PRIVATE/script.log" | sanitize_log |
    cut -b 1-1000 >"$SKEW_ARM_EVIDENCE/unexpected.log" || true
  fail "$*"
}

keep_go_output() {
  local log=$1 stderr=$2 kept=$3
  awk '/^=== output of failed / {on = 1} on || /^RESULT / {print} /^=== end of / {on = 0}' "$log" |
    sanitize_log | cut -b 1-1000 | tail -n 400 >"$kept/go-failures.txt" || true
  if [[ -f $stderr ]]; then
    grep -v '^go: downloading ' "$stderr" | sanitize_log | cut -b 1-1000 | tail -n 200 >"$kept/go-test-stderr.txt" || true
  fi
}

name=TestTheDaemonReadsNoVersionThatStoresNoMarkdownAsEmptyAgainstScratchDispatch
run_arm() {
  local arm=$1 pattern=$2 rc=0 cleanup_status=0 sample_status=0 log file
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
  keep_go_output "$log" "$SKEW_ARM_PRIVATE/out/go-test.stderr.log" "$SKEW_ARM_EVIDENCE"
  check_cleanup | tee "$SKEW_ARM_EVIDENCE/cleanup.txt" || cleanup_status=$?
  for file in env-file.txt cleanup-control.txt postgres-limits.txt postgres-final.txt go-failures.txt go-test-stderr.txt; do
    if [[ -s $SKEW_ARM_EVIDENCE/$file ]]; then cat "$SKEW_ARM_EVIDENCE/$file"; fi
  done
  grep -E '^(postgres .*max_connections [0-9]+|SUMMARY .+|go test exited [0-9]+|SKEW (PASS|FAIL.*)|skew Docker: .+)$' "$log" |
    sanitize_log || true
  [[ $interrupted == false ]] || arm_error "$arm arm interrupted by SIGTERM or the Job deadline"
  ((cleanup_status == 0)) || arm_error "$arm arm cleanup checks failed"
  ((sample_status == 0)) || arm_error "$arm arm could not record periodic PostgreSQL samples (exit $sample_status)"
  [[ -s $SKEW_ARM_PRIVATE/container ]] || arm_error "$arm arm did not verify a running Postgres container"

  if [[ $arm == failure ]]; then
    if ! { [[ $rc == 1 ]] && grep -Fxq 'go test exited 0' "$log" &&
      grep -Fxq 'SUMMARY UNKNOWN: no test reported a result' "$log" && grep -Fxq 'SKEW FAIL' "$log"; }; then
      arm_error 'failure arm did not reject a selector that matched no Go test'
    fi
    echo 'failure arm: the ^$ selector matched no Go test and the skew script rejected the run' | tee "$SKEW_ARM_EVIDENCE/failure.txt"
    return
  fi

  [[ $rc == 0 ]] || arm_error "pass arm exited $rc"
  if [[ -s $SKEW_ARM_EVIDENCE/pg-stat-final.tsv ]]; then
    cp "$SKEW_ARM_EVIDENCE/pg-stat-final.tsv" "$SKEW_ARM_EVIDENCE/pg-stat-last.tsv"
  fi
  [[ -s $SKEW_ARM_EVIDENCE/pg-stat-last.tsv ]] || arm_error 'pass arm captured no pg_stat_database rows'
  cat "$SKEW_ARM_EVIDENCE/pg-stat-last.tsv"
  [[ -s $SKEW_ARM_EVIDENCE/pg-stat-samples.tsv ]] || arm_error 'pass arm captured no periodic pg_stat_database samples'
  awk -F '\t' '
    $1 == "sample_utc" {time = $2}
    $1 ~ /^dispatch_scratch_test_/ && $4 ~ /^[0-9]+$/ && $4 > 0 {
      printf "scratch Dispatch database work sample at %s: %s\n", time, $0
      found = 1
    }
    END {exit !found}
  ' "$SKEW_ARM_EVIDENCE/pg-stat-samples.tsv" | tee "$SKEW_ARM_EVIDENCE/pg-stat-work.txt" ||
    arm_error 'no pg_stat_database sample recorded inserts in a scratch Dispatch database'
  jq -Rrse --arg name "$name" -f "$here/daemon-dispatch-skew-event.jq" "$SKEW_ARM_PRIVATE/out/go-test.json" |
    tee "$SKEW_ARM_EVIDENCE/named-go-test.json" || arm_error "pass arm recorded no single passing terminal event of $name"
}

run_arm pass "^$name\$"
run_arm failure '^$'
