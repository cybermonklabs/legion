# shellcheck shell=bash
# The Go side of daemon-dispatch-skew-live.sh: each pack's module tree, the Go environment that reads
# them, and the record of what go test failed. The launcher sources this file, and so does
# //scripts:daemon_dispatch_skew_packs_test. Each function calls fail, which the sourcing file defines.

skew_live_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
declare -gA pack_proxy=()

sanitize_log() {
  LC_ALL=C sed -E 's#(postgres(ql)?://[^/@:]+):[^/@]+@#\1:[redacted]@#g; s/[[:xdigit:]]{32}/[redacted]/g'
}

# add_pack_proxy <daemon|dispatch> <repo> <pack> <commit> <tree> <modules> <made> <sources>
# Imports <pack> into <repo> at its pinned <commit> and <tree>, checks that <made> holds "<commit>
# <tree>", the commit that the module tree <modules> came from, and that <modules> holds a module zip,
# and keeps <modules> as the pack's file:// URL for export_go_env.
add_pack_proxy() {
  local source=$1 repo=$2 pack=$3 commit=$4 tree=$5 modules=$6 made=$7 sources=$8 from='' zips
  [[ $source == daemon || $source == dispatch ]] || fail "no pack is named $source-pack"
  bash "$skew_live_dir/import-daemon-dispatch-skew-pack.sh" "$repo" "$pack" "$commit" "$tree" | tee -a "$sources" ||
    fail "cannot import $source-pack at commit $commit tree $tree"
  read -r from 2>/dev/null <"$made" || fail "cannot read $made, the commit of the $source pack's Go modules"
  [[ $from == "$commit $tree" ]] || fail "the Go modules of $source-pack come from '$from', not from commit $commit tree $tree"
  [[ -d $modules && $modules != *[,\|#?%[:space:]]* ]] ||
    fail "$modules, the Go modules of $source-pack, is no directory, or its path holds a character that a GOPROXY file URL would split or decode: , | # ? % or a space"
  # -L: the runfiles tree may hold the directory, and each file in it, as a link.
  zips=$(find -L "$modules" -type f -name '*.zip' | wc -l) || fail "cannot count the module zips in $modules"
  ((zips > 0)) || fail "$modules, the Go modules of $source-pack, holds no module zip"
  printf 'skew pack: %s module zips for commit %s, from its own go.work, go.work.sum, go.mod and go.sum files, in %s\n' \
    "$zips" "$commit" "$modules" | tee -a "$sources"
  pack_proxy[$source]=file://$modules
}

# export_go_env <go-directory> <sources>
# The daemon's go test and the Dispatch build that its tests run share one environment: go test puts
# GOROOT/bin first on the tests' PATH and passes its own environment on. So GOPROXY holds both packs'
# trees, the daemon's first, and no other. go checks each module it reads against the go.sum and
# go.work.sum files of the build that reads it, and daemon-dispatch-skew.sh fails the run when go test
# changed a sums file, which go does for a module that no sums file of the build pins. This is the whole
# Go environment, offline: the target takes the Go SDK alone (go_sdk). The caches are under
# <go-directory>, which is under TEST_TMPDIR, as with-tools.sh puts them for the go tool.
export_go_env() {
  local dirs=$1 sources=$2
  [[ -n ${pack_proxy[daemon]:-} && -n ${pack_proxy[dispatch]:-} ]] ||
    fail "the Go environment needs the module trees of daemon-pack and dispatch-pack, and has: ${!pack_proxy[*]}"
  mkdir -p "$dirs/modcache" "$dirs/cache" "$dirs/path" || fail "cannot make the Go directories under $dirs"
  export GOPROXY="${pack_proxy[daemon]},${pack_proxy[dispatch]}" GOFLAGS='-modcacherw -mod=readonly' GOSUMDB=off \
    GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE='' GOENV=off GOWORK='' GOTOOLCHAIN=local \
    GOMODCACHE=$dirs/modcache GOCACHE=$dirs/cache GOPATH=$dirs/path
  printf 'skew pack: GOPROXY is the daemon pack'\''s modules, then the Dispatch pack'\''s; GOFLAGS=%s\n' "$GOFLAGS" |
    tee -a "$sources"
}

# keep_go_output <script-log> <go-test-stderr> <evidence-directory> <go-test.json> <go-test.exit> <package>
keep_go_output() {
  local log=$1 stderr=$2 kept=$3 events=$4 status_file=$5 package=$6 status
  if ! read -r status 2>/dev/null <"$status_file" || [[ ! $status =~ ^[0-9]+$ ]]; then status=UNKNOWN; fi
  printf '%s\n' "$status" >"$kept/go-test.exit" || return 1
  # The record starts with one line for each failure, so it keeps its first 400 lines.
  bash "$skew_live_dir/daemon-dispatch-skew-go-failures.sh" --status "$status" --package "$package" "$log" "$events" |
    sanitize_log | cut -b 1-1000 |
    awk 'NR <= 400 {print} END {if (NR > 400) print "… " NR - 400 " more lines of the failure record left out"}' \
      >"$kept/go-failures.txt" || return 1
  if [[ -e $stderr ]]; then
    { grep -v '^go: downloading ' "$stderr" || (($? == 1)); } |
      sanitize_log | cut -b 1-1000 | tail -n 200 >"$kept/go-test-stderr.txt" || return 1
  elif [[ -e $status_file ]]; then
    echo "daemon-dispatch-skew live: go test ran, and its standard error file $stderr is missing" >&2
    return 1
  fi
}

failure_arm_rejected() {
  local rc=$1 out=$2 package=$3 status
  [[ $rc == 1 ]] || { echo "failure arm: FAILED: the skew script exited $rc, not 1"; return 1; }
  if ! read -r status 2>/dev/null <"$out/go-test.exit"; then
    echo "failure arm: FAILED: go-test.exit is UNKNOWN (cannot read $out/go-test.exit)"
    return 1
  fi
  [[ $status == 0 ]] || { echo "failure arm: FAILED: go test exited ${status:-with no status}, not 0"; return 1; }
  [[ -f $out/verdict.tsv ]] || { echo 'failure arm: FAILED: the skew script wrote no verdict.tsv'; return 1; }
  [[ ! -s $out/verdict.tsv ]] || { echo "failure arm: FAILED: verdict.tsv names a test: $(head -n 1 "$out/verdict.tsv")"; return 1; }
  if ! jq -Rse --arg package "$package" '
    [splits("\n") | select(length > 0) | fromjson] as $events
    | ($events | all(type == "object"))
      and ($events | all(.Test == null or (.Action != "pass" and .Action != "fail" and .Action != "skip")))
      and ($events | map(select(.Test == null and .Package != null and (.Action == "pass" or .Action == "fail" or .Action == "skip"))
        | {Package, Action}) == [{Package: $package, Action: "pass"}])
  ' "$out/go-test.json" >/dev/null 2>&1; then
    echo "failure arm: FAILED: go-test.json is not JSON events with no test result and one terminal event of $package, pass"
    return 1
  fi
  echo "failure arm: the skew script exited 1; go-test.exit is 0; verdict.tsv is empty; go-test.json holds no test result and one terminal event of $package, pass"
}

wal_comparison() {
  local pass=$1 failure=$2
  if [[ ! $pass =~ ^(0|[1-9][0-9]*)$ || ! $failure =~ ^(0|[1-9][0-9]*)$ ]]; then
    echo "WAL comparison: FAILED: the pass arm's bytes '$pass' or the failure arm's bytes '$failure' are no count"
    return 1
  fi
  if ((pass < 1048576 || pass < 10 * failure)); then
    echo "WAL comparison: FAILED: the pass arm wrote $pass bytes of WAL, the failure arm $failure; the pass arm needs at least 1048576 and at least 10 times the failure arm's"
    return 1
  fi
  echo "WAL comparison: the pass arm wrote $pass bytes of WAL, the failure arm $failure: at least 1048576 and at least 10 times the failure arm's"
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
