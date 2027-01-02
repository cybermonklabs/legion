# shellcheck shell=bash

skew_live_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)

sanitize_log() {
  LC_ALL=C sed -E 's#(postgres(ql)?://[^/@:]+):[^/@]+@#\1:[redacted]@#g; s/[[:xdigit:]]{32}/[redacted]/g'
}

relay_script_output() {
  local timing=$1 line status=0
  local form='^daemon-dispatch-skew: step ([a-z-]+) ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z|UNKNOWN \(date exited [0-9]+\))$'
  trap '' INT TERM HUP
  while IFS= read -r line || [[ -n $line ]]; do
    printf '%s\n' "$line" || status=1
    [[ $line =~ $form ]] || continue
    printf '%s\n' "$line" >&3 || status=1
    printf '%s\n' "$line" 2>/dev/null >>"$timing" ||
      { echo "daemon-dispatch-skew live: cannot write the step ${BASH_REMATCH[1]} to timing.txt" >&2; status=1; }
  done
  return "$status"
}

memory_events_clean() {
  [[ $1 =~ ^memory\.events=low\ [0-9]+\;\ high\ [0-9]+\;\ max\ [0-9]+\;\ oom\ [0-9]+\;\ oom_kill\ 0\;\ oom_group_kill\ 0(\;\ [a-z_]+\ [0-9]+)*$ ]]
}

link_skew_repo() {
  local repo=$1 objects=$2 shallow=$3 record=$4 sources=$9 kind commit tree found
  local -a lines
  mapfile -t lines 2>/dev/null <"$record" || fail "cannot read $record, the record of the skew repository"
  ((${#lines[@]} == 3)) || fail "$record holds ${#lines[@]} lines, not the 3 of a record of the skew repository"
  [[ ${lines[0]} == 'skew repo' ]] || fail "$record is no record of the skew repository: ${lines[0]}"
  [[ ${lines[1]} =~ ^daemon\ commit\ $5\ tree\ $6\ files\ [1-9][0-9]*$ ]] ||
    fail "the daemon tree was checked out from '${lines[1]}', not from commit $5 tree $6"
  [[ ${lines[2]} =~ ^dispatch\ commit\ $7\ tree\ $8\ files\ [1-9][0-9]*$ ]] ||
    fail "the Dispatch tree was checked out from '${lines[2]}', not from commit $7 tree $8"
  objects=$(realpath -e -- "$objects") && [[ -d $objects/pack ]] || fail "$2 is no objects directory with a pack directory"
  mkdir -p "$repo/.git/objects/info" || fail "cannot make the objects/info directory of $repo"
  printf '%s\n' "$objects" >"$repo/.git/objects/info/alternates" || fail "cannot point $repo at the objects $objects"
  cp --no-preserve=mode -- "$shallow" "$repo/.git/shallow" || fail "cannot copy $shallow into $repo"
  for kind in daemon dispatch; do
    if [[ $kind == daemon ]]; then commit=$5 tree=$6; else commit=$7 tree=$8; fi
    found=$(git -C "$repo" rev-parse --verify --quiet "$commit^{tree}") || found=none
    [[ $found == "$tree" ]] || fail "the skew repository gives the $kind commit $commit the root tree $found, not $tree"
  done
  { printf 'skew repo: the scratch repository borrows the objects that its build action imported:\n' && printf '  %s\n' "${lines[@]}"; } |
    tee -a "$sources" || fail "cannot keep the record of the skew repository in $sources"
}

check_build_record() {
  local kind=$1 binary=$2 record=$3 commit=$4 tree=$5 sources=$6 sum want
  local -a lines
  [[ $kind == daemon || $kind == dispatch ]] || fail "no build is named $kind-build"
  mapfile -t lines 2>/dev/null <"$record" || fail "cannot read $record, the build record of the $kind binary"
  ((${#lines[@]} >= 7)) || fail "$record holds ${#lines[@]} lines, too few for a build record of the $kind binary"
  [[ ${lines[0]} == "skew build $kind" ]] || fail "$record is no build record of the $kind binary: ${lines[0]}"
  [[ ${lines[1]} == "commit $commit tree $tree" ]] || fail "the $kind binary was built from '${lines[1]}', not from commit $commit tree $tree"
  [[ ${lines[5]} == 'sums unchanged' ]] || fail "the build record of the $kind binary says no 'sums unchanged': ${lines[5]}"
  [[ ${lines[-1]} =~ ^sha256\ [0-9a-f]{64}$ ]] || fail "the build record of the $kind binary ends with no sha256 line: ${lines[-1]}"
  want=${lines[-1]#sha256 }
  sum=$(sha256sum <"$binary") || fail "cannot hash $binary, the $kind binary"
  [[ ${sum%% *} == "$want" ]] || fail "the $kind binary $binary has sha256 ${sum%% *}, not the $want of its build record"
  if [[ $kind == dispatch ]]; then
    local text
    text=$(printf '%s\n' "${lines[@]}")
    grep -Eqx 'build -tags=([^,]*,)*testhooks(,[^,]*)*' <<<"$text" ||
      fail 'the build record of the dispatch binary names no build tag testhooks'
    grep -Fqx "build vcs.revision=$commit" <<<"$text" ||
      fail "the build record of the dispatch binary names no vcs.revision=$commit"
  fi
  { printf 'skew build: the %s binary matches the sha256 of its build record:\n' "$kind" && printf '  %s\n' "${lines[@]}"; } |
    tee -a "$sources" || fail "cannot keep the build record of the $kind binary in $sources"
}

keep_go_output() {
  local log=$1 stderr=$2 kept=$3 events=$4 status_file=$5 package=$6 status
  if ! read -r status 2>/dev/null <"$status_file" || [[ ! $status =~ ^[0-9]+$ ]]; then status=UNKNOWN; fi
  printf '%s\n' "$status" >"$kept/test-binary.exit" || return 1
  # The record starts with one line for each failure, so it keeps its first 400 lines.
  bash "$skew_live_dir/daemon-dispatch-skew-go-failures.sh" --status "$status" --package "$package" "$log" "$events" |
    sanitize_log | cut -b 1-1000 |
    awk 'NR <= 400 {print} END {if (NR > 400) print "… " NR - 400 " more lines of the failure record left out"}' \
      >"$kept/go-failures.txt" || return 1
  if [[ -e $stderr ]]; then
    { grep -v '^go: downloading ' "$stderr" || (($? == 1)); } |
      sanitize_log | cut -b 1-1000 | tail -n 200 >"$kept/test-binary-stderr.txt" || return 1
  elif [[ -e $status_file ]]; then
    echo "daemon-dispatch-skew live: the run wrote $status_file, and its standard error file $stderr is missing" >&2
    return 1
  fi
}

failure_arm_rejected() {
  local rc=$1 out=$2 package=$3 name=${4:-go-test} status what='go test'
  [[ $name == go-test ]] || what='the test binary'
  [[ $rc == 1 ]] || { echo "failure arm: FAILED: the skew script exited $rc, not 1"; return 1; }
  if ! read -r status 2>/dev/null <"$out/$name.exit"; then
    echo "failure arm: FAILED: $name.exit is UNKNOWN (cannot read $out/$name.exit)"
    return 1
  fi
  [[ $status == 0 ]] || { echo "failure arm: FAILED: $what exited ${status:-with no status}, not 0"; return 1; }
  [[ -f $out/verdict.tsv ]] || { echo 'failure arm: FAILED: the skew script wrote no verdict.tsv'; return 1; }
  [[ ! -s $out/verdict.tsv ]] || { echo "failure arm: FAILED: verdict.tsv names a test: $(head -n 1 "$out/verdict.tsv")"; return 1; }
  if ! jq -Rse --arg package "$package" '
    [splits("\n") | select(length > 0) | fromjson] as $events
    | ($events | all(type == "object"))
      and ($events | all(.Test == null or (.Action != "pass" and .Action != "fail" and .Action != "skip")))
      and ($events | map(select(.Test == null and .Package != null and (.Action == "pass" or .Action == "fail" or .Action == "skip"))
        | {Package, Action}) == [{Package: $package, Action: "pass"}])
  ' "$out/$name.json" >/dev/null 2>&1; then
    echo "failure arm: FAILED: $name.json is not JSON events with no test result and one terminal event of $package, pass"
    return 1
  fi
  echo "failure arm: the skew script exited 1; $name.exit is 0; verdict.tsv is empty; $name.json holds no test result and one terminal event of $package, pass"
}

wal_ceiling_bytes=1048576
wal_floor_bytes=$((10 * wal_ceiling_bytes))

wal_floor() {
  local pass=$1
  if [[ ! $pass =~ ^(0|[1-9][0-9]*)$ ]]; then
    echo "WAL floor: FAILED: the pass arm's bytes '$pass' are no count"
    return 1
  fi
  if ((pass < wal_floor_bytes)); then
    echo "WAL floor: FAILED: the pass arm wrote $pass bytes of WAL, under $wal_floor_bytes, ten times the $wal_ceiling_bytes that the failure arm may write"
    return 1
  fi
  echo "WAL floor: the pass arm wrote $pass bytes of WAL, at least $wal_floor_bytes, ten times the $wal_ceiling_bytes that the failure arm may write"
}

wal_ceiling() {
  local failure=$1
  if [[ ! $failure =~ ^(0|[1-9][0-9]*)$ ]]; then
    echo "WAL ceiling: FAILED: the failure arm's bytes '$failure' are no count"
    return 1
  fi
  if ((failure > wal_ceiling_bytes)); then
    echo "WAL ceiling: FAILED: the failure arm wrote $failure bytes of WAL, over $wal_ceiling_bytes"
    return 1
  fi
  echo "WAL ceiling: the failure arm wrote $failure bytes of WAL, at most $wal_ceiling_bytes"
}

census_settled() {
  local work=$1 group=$2 signalled=$3 arm intended verified
  if [[ -n $signalled ]]; then
    echo 'census: a signal stopped the run, so it lists again every second until its deadline'
    return 1
  fi
  if [[ -n $group ]] && kill -0 -- "-$group" 2>/dev/null; then
    echo "census: the test's process group $group still runs, so it lists again every second until its deadline"
    return 1
  fi
  for arm in pass failure; do
    [[ -e $work/$arm/intended-container ]] || continue
    intended='' verified=''
    IFS= read -r intended 2>/dev/null <"$work/$arm/intended-container" || true
    IFS= read -r verified 2>/dev/null <"$work/$arm/container" || true
    if [[ -z $intended || $verified != "$intended" ]]; then
      echo "census: the $arm arm's start recorded no verified container ${intended:-(no readable name)}, so a create may still be in flight and it lists again every second until its deadline"
      return 1
    fi
  done
  echo "census: each start recorded its verified container and the test's process group has ended, so no create is in flight and one listing covers the census"
}

sample_rows() {
  local bridge password rows
  bridge=$(sed -n 's/^bridge_address=\([0-9a-f.:][0-9a-f.:]*\)$/\1/p' "$SKEW_ARM_EVIDENCE/postgres-limits.txt" 2>/dev/null) &&
    [[ -n $bridge && $bridge != *$'\n'* ]] || return 1
  { IFS= read -r password <"$SKEW_ARM_PRIVATE/password"; } 2>/dev/null && [[ $password =~ ^[0-9a-f]{32}$ ]] || return 1
  rows=$(PGPASSWORD=$password PGCONNECT_TIMEOUT=3 timeout --foreground -k 0.2 5 psql "postgres://postgres@$bridge:5432/postgres?sslmode=disable" \
    -XAtq -F $'\t' -c 'select datname, numbackends, xact_commit, tup_inserted, tup_returned from pg_stat_database where datname is not null order by datname' \
    2>/dev/null) && [[ -n $rows ]] || return 1
  printf 'sample_utc\t%s\ndatname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\n%s\n' "$(date -u +%FT%TZ)" "$rows"
}

list_arm_containers() {
  DOCKER_HOST=$LEGION_TEST_DOCKER_HOST timeout --foreground -k 1 5 "$SKEW_DOCKER" ps -a \
    --filter "name=^/$DAEMON_DISPATCH_SKEW_PG_PREFIX-" --format '{{.Names}}'
}
