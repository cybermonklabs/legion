#!/usr/bin/env bash
set -euo pipefail


daemon_go_results() {
  local log=$1 names=$2 module=$3 package=${4:-} count_skips=${5:-true}
  local ci_only=${6:-'{}'}
  jq -nr --slurpfile names <(printf '%s' "$names") --arg module "$module" --arg package "$package" \
    --slurpfile ci_only <(printf '%s' "$ci_only") \
    --argjson count_skips "$count_skips" '
    $names[0] as $names |
    INDEX($names[]; .) as $wanted |
    def package_name:
      if . == $module then "."
      elif startswith($module + "/") then "./" + .[(($module | length) + 1):]
      else . end;
    (reduce inputs as $event ({results:{}, skipped:{}};
      if ($event | type) != "object" or ($event.Test | type) != "string" or
         (["pass", "skip", "fail"] | index($event.Action)) == null
      then .
      elif $package != "" and $event.Package != $package
      then error("Go reported a terminal event from the wrong package: \($event.Test) from \($event.Package), expected \($package)")
      elif ($event.Package | type) != "string"
      then .
      elif $event.Test | contains("/")
      then ($event.Test | split("/")[0]) as $name |
        if $count_skips and $event.Action == "skip" and $wanted[$name] != null then .skipped[$name] += 1 else . end
      elif $wanted[$event.Test] == null
      then if $package != "" then error("Go ran tests outside the whole-package inventory: \($event.Test)") else . end
      elif $package != "" and .results[$event.Test] != null
      then error("Go reported a duplicate terminal event: \($event.Test)")
      else
        (if $event.Action == "fail" then 3 elif $event.Action == "skip" then 2 else 1 end) as $rank |
        .results[$event.Test][$event.Package] = ([.results[$event.Test][$event.Package] // 0, $rank] | max)
      end)) as $out |
    $names[] as $name |
    ($out.results[$name] // {}) as $packages |
    ($ci_only[0][$name] // [] | map(.package)) as $blocked |
    ([$packages[]] | max // (if $blocked == [] then 0 else 4 end)) as $rank |
    ($packages | keys | map(package_name)) as $ran |
    (if $rank == 4 then $blocked elif $ran == [] then ["none"] else $ran end | sort | join(",")) as $where |
    [$name, (["MISSING", "PASS", "SKIP", "FAIL", "NOT_RUN"][$rank]), $where, ($out.skipped[$name] // 0)] | @tsv
  ' "$log"
}

daemon_go_run_tests() {
  local log=$1 err=$2
  shift 2
  set +e
  "$@" 2>>"$err" | tee -a "$log"
  local -a statuses=("${PIPESTATUS[@]}")
  set -e
  [ "${statuses[1]}" -eq 0 ] || { echo "step could not write its log: $log" >&2; return 3; }
  status=${statuses[0]}
}

daemon_go_shared_executable() {
  local copy=$1 path=$2 fields object generation sha256
  fields=$(jq -er '[.object, .generation, .sha256] | if all(.[]; type == "string" and length > 0) then @tsv else error("invalid shared executable copy") end' <<<"$copy") || return 1
  IFS=$'\t' read -r object generation sha256 <<<"$fields"
  bash "$(dirname "${BASH_SOURCE[0]}")/daemon-go-job-shared.sh" "$object" "$generation" "$sha256" "$path.part" &&
    chmod 0555 "$path.part" && mv -f "$path.part" "$path"
}

daemon_go_nats_server() {
  local dir=$1 config=${2:-} copy=''
  [ -z "$config" ] || copy=$(jq -c '.nats_server // empty' "$config")
  if [ -n "$copy" ] && [ "$(uname -m)" = x86_64 ]; then
    if ! daemon_go_shared_executable "$copy" "$dir/nats-server"; then
      echo "the nats-server copy is not the binary of sha256 $(jq -r '.sha256' <<<"$copy") that the client read" >&2
      return 1
    fi
    echo "nats-server: the copy at $(jq -r '.object' <<<"$copy")"
    return 0
  fi
  daemon_go_nats_build "$dir"
}

# daemon_go_nats_build <dir>: builds at <dir>/nats-server the nats-server that
# packages/envoy/go.mod of the checkout in the current directory names:
# github.com/nats-io/nats-server/v2 at the module and version its replace gives where it has one,
# else at the version its require gives, raised to the stock release v2.15.4 where that require is
# older or missing. So the Job runs the server REF's own module pins: the nats-server fork whose
# release the nats-hub image (//bazel/images/nats-hub) runs, where REF's go.mod replaces
# nats-server with it, and otherwise the release its require names, or v2.15.4, the daemon
# testnats Release, where that release is older or go.mod requires none: an older unreplaced
# require can be below the oldest server the daemon's testnats pool accepts (oldestServer), and
# with no require `go build -mod=mod` would take whatever release the module proxy calls newest.
# The comparison is semantic versioning's (v2.9.29 and v2.15.4-RC.1 come before v2.15.4), and
# `go mod edit` reads and raises the require, or adds it, with no network. The build reads a copy
# of go.mod and go.sum (-modfile), the raise edits only that copy, and the build may add sums to the
# copy (GOFLAGS=-mod=mod), because the go.sum of a REF whose go.mod does not name nats-server as a
# tool need not hold the sum of every module the server's command imports; the checkout's own
# files stay as they are. GOWORK=off, which -modfile needs, also keeps go.work's other modules out
# of the build. The build uses no cgo (CGO_ENABLED=0), so the binary runs on the worker image
# whatever its C library, and the client's copy and a node's own build are the same build. Where
# the build succeeds, it prints one line: the binary's --version, the module and version
# `go version -m` reads in it, and the require it raised where it raised one. Where it fails, the
# build's output and a line saying so go to standard error.
daemon_go_nats_build() {
  local dir=$1 module=github.com/nats-io/nats-server/v2 stock=v2.15.4 copy older='' said='' status=0 version built from
  case $dir in /*) ;; *) dir=$PWD/$dir ;; esac
  copy=$(mktemp -d) || return 1
  # older: the version go.mod requires nats-server at, or none where it requires none, where no
  # replace names nats-server and that version comes before $stock; otherwise empty. release reads
  # a version as its major, minor and patch, then 0 for a prerelease and 1 for a release, which
  # jq's array order compares as semantic versioning orders them; a build suffix (+...) does not
  # count.
  cp packages/envoy/go.mod "$copy/go.mod" &&
    { [ ! -f packages/envoy/go.sum ] || cp packages/envoy/go.sum "$copy/go.sum"; } &&
    older=$(go mod edit -json "$copy/go.mod" | jq -r --arg module "$module" --arg stock "$stock" '
      def release: capture("^v(?<major>[0-9]+)\\.(?<minor>[0-9]+)\\.(?<patch>[0-9]+)(?<pre>-[^+]+)?")
        | [(.major, .minor, .patch | tonumber), (if .pre == null then 1 else 0 end)];
      select(any(.Replace[]?; .Old.Path == $module) | not)
      | ([.Require[]? | select(.Path == $module) | .Version] | first // "none")
      | select(if . == "none" then true else release < ($stock | release) end)') &&
    { [ -z "$older" ] || go mod edit -require="$module@$stock" "$copy/go.mod"; } &&
    said=$(CGO_ENABLED=0 GOWORK=off GOFLAGS=-mod=mod go -C packages/envoy build -modfile="$copy/go.mod" \
      -o "$dir/nats-server" "$module" 2>&1) ||
    status=$?
  rm -rf "$copy"
  if [ "$status" -ne 0 ]; then
    [ -z "$said" ] || printf '%s\n' "$said" >&2
    echo 'the nats-server packages/envoy/go.mod names could not be built (above)' >&2
    return "$status"
  fi
  # The build information's mod line, the module the server's main package is in, and the
  # replacement on the line after it where there is one.
  if ! version=$("$dir/nats-server" --version) ||
    ! built=$(go version -m "$dir/nats-server" | awk -v module="$module" '
      held && $1 == "=>" { line = line " => " $2 " " $3 }
      { held = 0 }
      $1 == "mod" && $2 == module { line = $2 " " $3; held = 1 }
      END { if (line == "") exit 1; print line }'); then
    echo "the nats-server built at $dir/nats-server names no version or module" >&2
    return 1
  fi
  if [ -n "$older" ]; then
    from=$older
    [ "$older" != none ] || from='no require'
    built="$built, raised from $from to the stock $stock the daemon pool accepts"
  fi
  printf '%s, built from packages/envoy/go.mod: %s\n' "$version" "$built"
}

daemon_go_jj_matches() {
  local file=$1 sha=$2 version=$3 reported
  [ -f "$file" ] && [ -x "$file" ] || return 1
  printf '%s  %s\n' "$sha" "$file" | sha256sum --check --status || return 1
  reported=$(timeout 10s "$file" --version) || return 1
  [ "$reported" != "jj $version" ] || return 0
  [[ $reported = "jj $version-"* && ${reported#"jj $version-"} =~ ^[a-f0-9]{7,40}$ ]]
}

daemon_go_jj() {
  local pin=$1 dest=$2 dir sha version
  local -a path_dirs
  sha=$(jq -er '.sha256' <<<"$pin") || return 1
  version=$(jq -er '.version' <<<"$pin") || return 1
  IFS=: read -r -a path_dirs <<< "$PATH"
  for dir in "${path_dirs[@]}"; do
    if [ -n "$dir" ] && daemon_go_jj_matches "$dir/jj" "$sha" "$version"; then
      cp -- "$dir/jj" "$dest" || return 1
      break
    fi
  done
  if [ ! -f "$dest" ]; then
    daemon_go_shared_executable "$pin" "$dest" || return 1
  fi
  daemon_go_jj_matches "$dest" "$sha" "$version"
}

daemon_go_postgres() {
  local config=$1 key=$2 dsn=$3 setting shown identity rolsuper datcollate datctype datlocprovider problems='' i
  local endpoint=${dsn##*@}
  local -a settings=() shows=() values=()
  mapfile -t settings < <(jq -r --arg key "$key" '.[$key] // [] | .[]' "$config")
  [ "${#settings[@]}" -gt 0 ] || { echo "invalid PostgreSQL settings: the configuration names no PostgreSQL settings in $key to hold the server to" >&2; return 1; }
  for setting in "${settings[@]}"; do shows+=(-c "show ${setting%%=*}"); done
  shown=$(psql "$dsn" -XAtq -v ON_ERROR_STOP=1 "${shows[@]}") || { echo "invalid PostgreSQL settings: the server at $endpoint did not answer them" >&2; return 1; }
  mapfile -t values <<<"$shown"
  identity=$(psql "$dsn" -XAtq -v ON_ERROR_STOP=1 \
    -c 'select rolsuper, datcollate, datctype, datlocprovider from pg_roles, pg_database where rolname = current_user and datname = current_database()') ||
    { echo "invalid PostgreSQL settings: the server at $endpoint did not say who it serves" >&2; return 1; }
  IFS='|' read -r rolsuper datcollate datctype datlocprovider <<<"$identity"
  [ "$rolsuper" = t ] || problems+=" rolsuper=$rolsuper, not t;"
  server=$(jq -cn --arg rolsuper "$rolsuper" --arg datcollate "$datcollate" --arg datctype "$datctype" --arg datlocprovider "$datlocprovider" \
    '{rolsuper: ($rolsuper == "t"), settings: {}, datcollate: $datcollate, datctype: $datctype, datlocprovider: $datlocprovider}')
  for i in "${!settings[@]}"; do
    setting=${settings[$i]}
    [ "${values[$i]-}" = "${setting#*=}" ] || problems+=" ${setting%%=*}=${values[$i]-}, not ${setting#*=};"
    server=$(jq -c --arg name "${setting%%=*}" --arg value "${values[$i]-}" '.settings[$name] = $value' <<<"$server")
  done
  [ "${#problems}" -eq 0 ] || { echo "invalid PostgreSQL settings at $endpoint:${problems%;}" >&2; return 1; }
  LEGION_PG_AUTH_DSN="$dsn" daemon-go-job-auth || return 1
  printf 'PostgreSQL at %s: rolsuper=%s %s datcollate=%s datctype=%s datlocprovider=%s\n' "$endpoint" "$rolsuper" "${settings[*]}" "$datcollate" "$datctype" "$datlocprovider"
}

daemon_go_module_downloads() {
  [ -d "$1" ] || return 0
  find "$1" -type f -path '*/@v/*' \( -name '*.info' -o -name '*.mod' -o -name '*.zip' \) -printf '%P\n' |
    LC_ALL=C sort
}

daemon_go_database_env() {
  local kind=$1 bun_dsn=$2
  local -n assignments=$3
  # shellcheck disable=SC2034
  case "$kind" in
    postgres) assignments=() ;;
    pg_stat) assignments=(DISPATCH_TEST_DATABASE_URL_FROM=DISPATCH_PG_STAT_DATABASE_URL) ;;
    postgres_bun) assignments=(LEGION_TEST_PG_DSN="$bun_dsn" DISPATCH_TEST_DATABASE_URL="$bun_dsn" BROKER_TEST_DATABASE_URL="$bun_dsn") ;;
    *) echo "database the Job does not run: $kind" >&2; return 3 ;;
  esac
}

daemon_go_setup_error() {
  local directory=$1 message=$2
  printf '%s\n' "$message" >&2
  if [ -d "$directory" ]; then
    printf '%s\n' "$message" >"$directory/notice"
    : >"$directory/setup_failed"
  fi
}

daemon_go_comparison() {
  local config=$1 directory=$2 ref base
  if ! ref=$(jq -er '.ref // ""' "$config"); then
    daemon_go_setup_error "$directory" "The Job could not read the tested commit from $config."
    return 3
  fi
  if [ -n "${LEGION_BASE_SHA:-}" ] || [ -z "$ref" ]; then
    if [[ -v LEGION_BASE_SHA ]]; then comparison_env+=("LEGION_BASE_SHA=$LEGION_BASE_SHA"); fi
    if [[ -v CI_COMPARISON_KIND ]]; then comparison_env+=("CI_COMPARISON_KIND=$CI_COMPARISON_KIND"); fi
    return 0
  fi
  if ! base=$(git merge-base "$ref" refs/remotes/origin/main); then
    base=''
    comparison_notice="The Job could not find a merge base with origin/main. Bazel uses no comparison base."
    printf '%s\n' "$comparison_notice" >&2
  fi
  if [ -n "$base" ] && [ "$base" != "$ref" ]; then
    comparison_env=("LEGION_BASE_SHA=$base")
  else
    comparison_env=(CI_COMPARISON_KIND=none)
  fi
}

daemon_go_fixture_snapshot() {
  local builder=$1 log=$2 processes pid arg output_base='' actions
  processes=$(timeout 8s ps -ww -eo pid,ppid,stat,wchan:32,etime,args | awk -v root="$builder" '
    NR == 1 { print; next }
    { pid[NR] = $1; parent[$1] = $2; line[NR] = $0 }
    END {
      for (row = 2; row <= NR; row++) {
        for (p = pid[row]; p > 1 && p in parent; p = parent[p]) {
          if (p == root) { print line[row]; break }
        }
      }
    }') || true
  if [[ -z $processes ]]; then processes='Process table could not be read before the snapshot deadline.'; fi
  printf 'Bazel process snapshot (fixture builder and descendants):\n%s\n' "$processes" >&2
  while read -r pid _; do
    [[ $pid =~ ^[0-9]+$ && -r /proc/$pid/cmdline ]] || continue
    while IFS= read -r -d '' arg; do
      if [[ $arg == --output_base=/* ]]; then
        output_base=${arg#--output_base=}
        break 2
      fi
    done <"/proc/$pid/cmdline"
  done <<<"$processes"
  if [[ -n $output_base && -r $output_base/java.log ]]; then
    printf 'Bazel java.log (%s/java.log):\n' "$output_base" >&2
    timeout 2s tail -n 200 -- "$output_base/java.log" >&2 || true
  else
    printf 'Bazel java.log not available from the active fixture processes.\n' >&2
  fi
  actions=$(timeout 2s grep -E 'actions? running\)' "$log" | tail -n 10) || true
  if [[ -n $actions ]]; then
    printf 'Bazel actions still running (from build progress):\n%s\n' "$actions" >&2
  else
    printf 'Bazel build progress did not list any running actions.\n' >&2
  fi
}

daemon_go_fixture_worker() {
  local log=$1 builder
  shift
  trap '
    daemon_go_fixture_snapshot "$builder" "$log"
    kill -INT "$builder" 2>/dev/null || true
    wait "$builder" || true
    exit 124
  ' USR1
  # The inner timeout owns the builder's process group. Only the supervisor gets USR1.
  timeout --kill-after=10s 0s "$@" <&3 3<&- &
  builder=$!
  wait "$builder"
} 3<&0

daemon_go_fixtures() {
  local directory=$1 config=$2 daemon_helper=$3
  shift 3
  local limit=${DAEMON_GO_FIXTURE_SECONDS:-1260} status=0
  timeout --foreground --signal=USR1 --kill-after=25s "$limit" \
    bash -c 'source "$1"; shift; daemon_go_fixture_worker "$@"' _ \
    "${BASH_SOURCE[0]}" "$directory/stderr" env -u OUTPUT -u INPUT "$@" \
    python3 -u "$(dirname "$0")/scripts/e2e/lib/daemon-go-job-fixtures.py" \
    "$directory" "$config" "$daemon_helper" 2>&1 | tee "$directory/stderr" >&2 || status=$?
  if [ "$status" -ne 0 ]; then
    if [ "$status" -eq 124 ]; then
      daemon_go_setup_error "$directory" "The Job did not run Go tests. Fixture preparation exceeded its $limit-second limit."
    elif [ "$status" -eq 137 ]; then
      daemon_go_setup_error "$directory" "The fixture builder was killed (time or memory limit). The Job did not run Go tests."
    else
      daemon_go_setup_error "$directory" "The fixture builder exited with an error before test selection was ready. See its output above."
    fi
    cat "$directory/notice" >>"$directory/stderr"
    return 3
  fi
  cat "$directory/notice" >>"$directory/stderr"
}

daemon_go_fixture_env() {
  local manifest=$1 env_file=$2 diagnostic env_ready=false
  local -a fixture_env=()
  if [ -f "$env_file" ] && mapfile -d '' -t fixture_env <"$env_file"; then env_ready=true; fi
  if ! diagnostic=$(jq -er --argjson ready "$env_ready" \
    --rawfile produced <(printf '%s\0' "${fixture_env[@]}") --arg path "$env_file" '
    def fixtures:
      (.required | to_entries | map("\(.key) (\(.value | join(", ")))") | join(", ")) as $required |
      if $required == "" then .labels | join(", ") else $required end;
    if (.errors | length) > 0 then
      [fixtures | select(. != "") | "Required Bazel fixtures: \(.)"] + .errors | join("\n")
    elif ($ready | not) then
      fixtures as $fixtures |
      "Could not read fixture environment \($path)\(if $fixtures == "" then "" else " for \($fixtures)" end)."
    else
      ($produced | split("\u0000") | map(
        select(contains("=")) | index("=") as $sep | {key: .[:$sep], value: .[$sep + 1:]}
      ) | from_entries) as $bindings |
      [.required | to_entries[] | select(($bindings[.key] // "") == "") |
       "Fixture environment \($path) lacks a nonempty binding for \(.key) (\(.value | join(", ")))."]
      | join("\n")
    end
  ' "$manifest"); then
    printf 'Could not read fixture preparation at %s.\n' "$manifest" >&2
    return 1
  fi
  if [ -n "$diagnostic" ]; then
    printf '%s\n' "$diagnostic" >&2
    return 1
  fi
  if [ "${#fixture_env[@]}" -ne 0 ]; then
    runfiles+=("${fixture_env[@]}")
    cat "$fixtures_dir/stderr" >>"$errors"
  fi
}

daemon_go_record_setup_error() {
  local message=$1 diagnostic=$2
  {
    printf 'Step %s stopped: %s\n' "$n" "$message"
    cat "$diagnostic"
  } >"$out/artifacts/step-$n.setup_failed"
  setup_failed_steps+=("$n")
  jq -c '.setup_failed = true' <<<"$step" >>"$actual_steps"
  step_codes+=(null)
  echo null >>"$database_checks"
  echo '{}' >>"$actual_ci_only"
}

daemon_go_select_tests() {
  local routes=$1 manifest=$2 names=$3
  env -u OUTPUT -u INPUT python3 "$(dirname "$0")/scripts/e2e/lib/daemon-go-job-fixtures.py" \
    --select "$routes" "$manifest" <<<"$names"
}

daemon_go_report_setup_errors() {
  local out=$1 fixture_notice=$2 n row name result where stopped=''
  for n in "${setup_failed_steps[@]}"; do
    stopped+="${stopped:+, }step $n"
  done
  printf 'The Job has no test verdict. Steps stopped by a setup error: %s.\n' "$stopped" >&2
  for n in "${setup_failed_steps[@]}"; do
    cat "$out/artifacts/step-$n.setup_failed" >&2
  done
  if [ -n "$fixture_notice" ]; then printf '%s\n' "$fixture_notice" >&2; fi
  for row in "${verdict_rows[@]}"; do
    IFS=$'\t' read -r n name result where <<<"$row"
    [ "$result" != NOT_RUN ] || continue
    printf 'Step %s: %s %s in %s\n' "$n" "$name" "$result" "$where" >&2
  done
  jq -r --argjson with_step true -f "$(dirname "${BASH_SOURCE[0]}")/daemon-go-ci-only-report.jq" "$out/run.json" >&2
}

daemon_go_selected_runs() {
  jq -c --argjson selection "$2" '
    (.runs // [.])[] as $run |
    $selection.groups[] |
    {database: ($run.database // "postgres"),
     packages: [.packages[] | select(. as $p | $run.packages | index($p) != null)],
     tests: [.tests[] | select(. as $t | $run.tests | index($t) != null)]} |
    select((.packages | length) > 0 and (.tests | length) > 0)
  ' <<<"$1"
}

daemon_go_main() {
  local config=$1 out=$2 destination=$3 scratch=${4:-/scratch} n=0 step dir packages status name result where row port nats_pid='' server postgresql
  local -a verdict_rows=() step_codes=() race=() database=() go_flags=() go_test=()
  local -a setup_failed_steps=() comparison_env=()
  local fixtures_dir=$scratch/fixtures comparison_notice=''
  local database_checks=$scratch/database-skip-checks.ndjson
  # shellcheck disable=SC1091
  source "$(dirname "$0")/report-port.sh"
  if ! mkdir -p "$out/artifacts" "$scratch/bin" "$scratch/nats" "$fixtures_dir"; then
    daemon_go_setup_error "$fixtures_dir" "The Job could not create its setup directories."
    return 3
  fi
  daemon_go_comparison "$config" "$fixtures_dir" || return 3
  unset LEGION_BASE_SHA CI_COMPARISON_KIND
  local download_cache=${GOMODCACHE:-$scratch/gomod}/cache/download
  local cache_baseline=$scratch/module-downloads-before
  daemon_go_module_downloads "$download_cache" > "$cache_baseline" || cache_baseline=''
  local dsn='postgres://postgres:ci@localhost:5432/postgres?sslmode=disable'
  local pg_stat_dsn='postgres://postgres:ci@localhost:5433/postgres?sslmode=disable'
  local bun_dsn="postgres://postgres_bun:ci@${dsn##*@}"
  export DISPATCH_TEST_DATABASE_URL="$dsn" BROKER_TEST_DATABASE_URL="$dsn" LEGION_TEST_PG_DSN="$dsn" LEGION_E2E_PG_DSN="$dsn"
  export DISPATCH_PG_STAT_DATABASE_URL="$pg_stat_dsn"
  export LEGION_GO_JOB_ARTIFACTS="$out/artifacts"
  local strace
  strace=$(jq -c '.prepush_strace // empty' "$config")
  if [ -n "$strace" ]; then
    gcloud storage cp "$(jq -r '.object + "#" + .generation' <<<"$strace")" "$scratch/bin/prepush-strace"
    if ! printf '%s  %s\n' "$(jq -r '.sha256' <<<"$strace")" "$scratch/bin/prepush-strace" | sha256sum --check --status; then
      echo "the prepush strace recorder is not the build of sha256 $(jq -r '.sha256' <<<"$strace") that the client read" >&2
      return 3
    fi
    chmod 0555 "$scratch/bin/prepush-strace"
    export LEGION_PREPUSH_STRACE="$scratch/bin/prepush-strace"
  fi
  local jj
  jj=$(jq -c '.jj // empty' "$config")
  if [ -n "$jj" ]; then
    daemon_go_jj "$jj" "$scratch/bin/jj" ||
      { echo "could not install the tested tree's CI-pinned Jujutsu executable" >&2; return 3; }
    export PATH="$scratch/bin:$PATH"
  fi
  daemon_go_postgres "$config" postgres_settings "$dsn" || return 3
  postgresql=$(jq -c '{postgres: .}' <<<"$server")
  daemon_go_postgres "$config" postgres_pg_stat_settings "$pg_stat_dsn" || return 3
  postgresql=$(jq -c --argjson server "$server" '.postgres_pg_stat = $server' <<<"$postgresql")
  if jq -e 'any(.steps[] | (.runs // [.])[]; .database == "postgres_bun")' "$config" >/dev/null; then
    if ! psql "$dsn" -Xqw -v ON_ERROR_STOP=1 \
      -c "SET password_encryption = 'scram-sha-256'; SET scram_iterations = 4096; CREATE ROLE postgres_bun WITH LOGIN SUPERUSER PASSWORD 'ci'"; then
      echo "could not create the PostgreSQL login for Bun's SQL client" >&2
      return 3
    fi
  fi
  if ! command -v cc >/dev/null; then
    if [ "$(jq -r '.race' "$config")" = true ]; then echo 'no cc for --race' >&2; else echo 'no cc for cgo' >&2; fi
    return 3
  fi
  export CGO_ENABLED=1
  local -a package_parallel=() runfiles=()
  local daemon_helper='' go_helper=''
  if [ "$(jq -r '.nats' "$config")" = true ]; then
    package_parallel=(-p 1)
    daemon_go_nats_server "$scratch/bin" "$config" || return 3
    if jq -e 'any(.steps[]; .dir == "packages/daemon")' "$config" >/dev/null; then
      daemon_helper="$scratch/bin/natsimage"
      install -m 0755 "$(dirname "$0")/daemon-go-nats-image.py" "$daemon_helper" || return 3
      export JOB_NATS_SERVER="$scratch/bin/nats-server"
    fi
    : >"$out/nats.log"
    "$scratch/bin/nats-server" -js -a 127.0.0.1 -p -1 -m -1 -sd "$scratch/nats" >>"$out/nats.log" 2>&1 &
    nats_pid=$!
    for _ in {1..120}; do
      if [ -f "$out/nats.log" ] && grep -q 'Server is ready' "$out/nats.log"; then break; fi
      kill -0 "$nats_pid" || { cat "$out/nats.log" >&2; return 3; }
      sleep 0.5
    done
    grep -q 'Server is ready' "$out/nats.log" || { cat "$out/nats.log" >&2; return 3; }
    local client_port
    reported_port "$out/nats.log" 'Listening for client connections on [^ ]*:' client_port || { cat "$out/nats.log" >&2; return 3; }
    reported_port "$out/nats.log" 'Starting http monitor on [^ ]*:' port || { cat "$out/nats.log" >&2; return 3; }
    export LEGION_TEST_NATS_URL="nats://127.0.0.1:$client_port"
    export LEGION_TEST_NATS_MONITOR_URL="http://127.0.0.1:$port"
    if [ -f packages/envoy/internal/testnats/cmd/natsimage/process.go ] &&
      jq -e 'any(.steps[]; .dir != "packages/daemon")' "$config" >/dev/null; then
      local release
      release=$("$scratch/bin/nats-server" --version)
      release=${release##* v}
      go_helper="$scratch/bin/natsimage-go"
      go -C packages/envoy build -o "$go_helper" ./internal/testnats/cmd/natsimage || return 3
      [[ $release =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "invalid nats-server release: $release" >&2; return 3; }
      export "TESTNATS_SERVER_${release//./_}=$scratch/bin/nats-server"
      echo "NATS image helper: $go_helper, running nats-server $release as a process"
    fi
  fi
  local whole actual_steps=$scratch/executed-steps.ndjson actual_skips=$scratch/subtest-skips.tsv subtest_count
  local actual_ci_only=$scratch/ci-only.ndjson
  [ "$(jq -r '.race' "$config")" != true ] || race=(-race)
  go_flags=(-count=1 -timeout "$(jq -r '.timeout' "$config")" "${package_parallel[@]}" "${race[@]}")
  : >"$actual_steps"
  : >"$actual_skips"
  : >"$database_checks"
  : >"$actual_ci_only"
  daemon_go_fixtures "$fixtures_dir" "$config" "$daemon_helper" "${comparison_env[@]}" || return 3
  if [ -n "$comparison_notice" ]; then
    printf '%s\n' "$comparison_notice" | tee -a "$fixtures_dir/notice" >>"$fixtures_dir/stderr"
  fi
  while IFS= read -r step; do
    n=$((n + 1))
    dir=$(jq -r '.dir' <<<"$step")
    runfiles=()
    if [ "$dir" = packages/daemon ] && [ -n "$daemon_helper" ]; then
      runfiles=("RUNFILES_DIR=${daemon_helper%/*}" "LEGION_TEST_NATS_IMAGE_HELPER=${daemon_helper##*/}")
    elif [ "$dir" != packages/daemon ] && [ -n "$go_helper" ]; then
      runfiles=("LEGION_TEST_NATS_IMAGE_HELPER=$go_helper")
    fi
    mapfile -t packages < <(jq -r '.packages[]' <<<"$step")
    local module names pattern logged errors pg_names pg_pattern listing inventory import_path='' step_status count_skips=true check_mode=named
    local setup_error=$scratch/step-setup.stderr
    logged=$out/step-$n.log errors=$out/step-$n.stderr.log
    : >"$logged"
    local selection ci_only runnable_names skip_pattern
    local -a group_packages=()
    : >"$errors"
    if ! daemon_go_fixture_env "$fixtures_dir/$n.fixtures.json" "$fixtures_dir/$n.env" 2>"$setup_error"; then
      daemon_go_record_setup_error "the Job could not supply the required fixtures." "$setup_error"
      continue
    fi
    module=$(go -C "$dir" mod edit -json | jq -er '.Module.Path')
    go_test=(go -C "$dir" test)
    names=$(jq -c '.tests' <<<"$step")
    daemon_go_database_env "$(jq -r '.database // "postgres"' <<<"$step")" "$bun_dsn" database || return 3
    whole=$(jq -r '.whole_package // false' <<<"$step")
    step_status=0
    if [ "$whole" = true ]; then
      if ! listing=$(env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL_FROM \
        "${database[@]}" "${runfiles[@]}" "${go_test[@]}" -json -list . "${go_flags[@]}" "${packages[@]}" 2>>"$errors"); then
        printf 'step %s: Go could not list %s tests\n%s\n' "$n" "${packages[0]}" "$listing" >&2
        cat "$errors" >&2
        return 3
      fi
      if ! inventory=$(jq -ces '
        [.[] | select(.Action == "start") | .Package] as $packages |
        [.[] | select(.Action == "output" and (.Output | type) == "string")
          | {package: .Package, name: (.Output | rtrimstr("\n"))}
          | select(.name | test("^(Test|Fuzz|Example)[\\p{L}\\p{Nd}_]*$"))] as $listed |
        ($listed | map(.name)) as $names |
        if ($names | length) == 0 then error("Go listed no tests")
        elif ($packages | length) != 1 or ($packages[0] | type) != "string" or $packages[0] == "" or
             any($listed[]; .package != $packages[0]) then error("Go did not list tests for exactly one package")
        elif ($names | length) != ($names | unique | length) then error("Go listed duplicate test names")
        else {package: $packages[0], names: ($names | sort)} end' <<<"$listing"); then
        echo "step $n: invalid Go test inventory for ${packages[0]}" >&2
        return 3
      fi
      import_path=$(jq -r '.package' <<<"$inventory")
      names=$(jq -c '.names' <<<"$inventory")
    fi
    local route=$fixtures_dir/$n.routes
    if ! selection=$(daemon_go_select_tests "$route" "$fixtures_dir/$n.fixtures.json" "$names" 2>"$setup_error"); then
      daemon_go_record_setup_error "the Job could not use the test selection at $route." "$setup_error"
      continue
    fi
    ci_only=$(jq -c '.ci_only' <<<"$selection")
    printf '%s\n' "$ci_only" >>"$actual_ci_only"
    runnable_names=$(jq -c '[.groups[].tests[]] | unique' <<<"$selection")
    if [ "$whole" = true ]; then
      pg_names=$(jq -c --slurpfile names <(printf '%s' "$runnable_names") '
        [.pg_stat_tests[] | select(. as $name | $names[0] | index($name) != null)] | unique' <<<"$step")
      pg_pattern=$(jq -r 'join("|")' <<<"$pg_names")
      if [ "$(jq length <<<"$pg_names")" -lt "$(jq length <<<"$runnable_names")" ]; then
        local -a skip=()
        skip_pattern=$(jq -r --slurpfile ci_only <(printf '%s' "$ci_only") '. + ($ci_only[0] | keys) | join("|")' <<<"$pg_names")
        [ -z "$skip_pattern" ] || skip=(-skip "^($skip_pattern)\$")
        daemon_go_run_tests "$logged" "$errors" env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL_FROM \
          "${database[@]}" "${runfiles[@]}" "${go_test[@]}" -json "${go_flags[@]}" "${skip[@]}" "${packages[@]}" || return 3
        step_status=$status
      fi
      if [ -n "$pg_pattern" ]; then
        daemon_go_run_tests "$logged" "$errors" env -u OUTPUT -u INPUT \
          DISPATCH_TEST_DATABASE_URL_FROM=DISPATCH_PG_STAT_DATABASE_URL \
          "${runfiles[@]}" "${go_test[@]}" -json "${go_flags[@]}" -run "^($pg_pattern)\$" "${packages[@]}" || return 3
        [ "$status" -eq 0 ] || step_status=$status
      fi
    else
      local invocation invocations
      invocations=$(daemon_go_selected_runs "$step" "$selection") || return 3
      while IFS= read -r invocation; do
        [ -n "$invocation" ] || continue
        pattern=$(jq -r '.tests | join("|")' <<<"$invocation")
        mapfile -t group_packages < <(jq -r '.packages[]' <<<"$invocation")
        daemon_go_database_env "$(jq -r '.database' <<<"$invocation")" "$bun_dsn" database || return 3
        daemon_go_run_tests "$logged" "$errors" env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL_FROM \
          "${database[@]}" "${runfiles[@]}" "${go_test[@]}" -json "${go_flags[@]}" -run "^($pattern)\$" "${group_packages[@]}" || return 3
        [ "$status" -eq 0 ] || step_status=$status
      done <<<"$invocations"
    fi
    if [[ $dir == packages/envoy &&
      ( -e packages/envoy/scripts/database-skips.sh || -L packages/envoy/scripts/database-skips.sh ) ]]; then
      count_skips=false
      if [ "$whole" = true ]; then check_mode=whole; fi
      env "${comparison_env[@]}" python3 "$(dirname "$0")/scripts/e2e/lib/daemon-go-job-envoy.py" "$logged" "$module" "$check_mode" \
        <<<"$runnable_names" >>"$database_checks" 2>>"$errors" || { cat "$errors" >&2; return 3; }
    else
      echo null >>"$database_checks"
    fi
    jq -c --slurpfile names <(printf '%s' "$names") '.tests = $names[0]' <<<"$step" >>"$actual_steps"
    step_codes+=("$step_status")
    gcloud storage cp "$logged" "$destination/step-$n.log"
    gcloud storage cp "$errors" "$destination/step-$n.stderr.log"
    daemon_go_results "$logged" "$names" "$module" "$import_path" "$count_skips" "$ci_only" > "$out/step-$n.verdict" || return 3
    while IFS=$'\t' read -r name result where subtest_count; do
      printf -v row '%s\t%s\t%s\t%s' "$n" "$name" "$result" "$where"
      verdict_rows+=("$row")
      if [ "$subtest_count" -gt 0 ]; then
        printf '%s\t%s\t%s\n' "$n" "$name" "$subtest_count" >>"$actual_skips"
      fi
    done < "$out/step-$n.verdict"
  done < <(jq -c '.steps[]' "$config")
  [ -z "$nats_pid" ] || kill "$nats_pid" 2>/dev/null || true
  local status_json fixture_notice=''
  status_json=$(printf '%s\n' "${step_codes[@]}" | jq -s '.')
  [ ! -f "$fixtures_dir/notice" ] || fixture_notice=$(<"$fixtures_dir/notice")
  jq --arg job "${JOB_NAME:-}" --argjson postgresql "$postgresql" --argjson statuses "$status_json" \
    --arg fixture_notice "$fixture_notice" \
    --slurpfile checks "$database_checks" \
    --slurpfile steps "$actual_steps" --rawfile skips "$actual_skips" \
    --slurpfile ci_only "$actual_ci_only" '
      del(.go_module_cache_misses, .go_module_cache_miss_count) |
      .job = $job | .steps = $steps | .step_exit_codes = $statuses | .postgresql = $postgresql |
      .database_skip_checks = $checks |
      .ci_only = [$ci_only | to_entries[] | .key as $index | .value | to_entries[] | .key as $test | .value[] |
        {step:($index + 1), test:$test, package, targets}] |
      (if $fixture_notice == "" then . else .fixture_notice = $fixture_notice end) |
      .skipped_subtests = (
        [$skips | splits("\n") | select(length > 0) | split("\t") |
          {step:(.[0] | tonumber), test:.[1], count:(.[2] | tonumber)}] +
        [$checks | to_entries[] | .key as $index |
          INDEX($steps[$index].tests[]; .) as $wanted |
          [.value.tests[]? | select(.disposition != "opt-in" and (.test | contains("/"))) |
            .test | split("/")[0] | select($wanted[.] != null)] |
          group_by(.)[] | {step:($index + 1), test:.[0], count:length}]
      )
    ' "$config" > "$out/run.json"
  if [ "${#setup_failed_steps[@]}" -ne 0 ]; then
    daemon_go_report_setup_errors "$out" "$fixture_notice"
  fi
  if ! { [ -n "$cache_baseline" ] &&
    daemon_go_module_downloads "$download_cache" > "$scratch/module-downloads-after" &&
    LC_ALL=C comm -13 "$cache_baseline" "$scratch/module-downloads-after" > "$scratch/module-downloads-added" &&
    jq --rawfile downloads "$scratch/module-downloads-added" '
      ([$downloads | splits("\n") | capture("^(?<path>.+)/@v/(?<version>[^/]+)\\.(info|mod|zip)$")
        | "\(.path)@\(.version)" | gsub("!(?<letter>[a-z])"; .letter | ascii_upcase)] | unique) as $misses |
      .go_module_cache_misses = $misses | .go_module_cache_miss_count = ($misses | length)
    ' "$out/run.json" > "$out/run-with-cache.json" &&
    mv -f "$out/run-with-cache.json" "$out/run.json"; }; then
    echo 'warning: Go module cache misses not reported' >&2
  fi
  gcloud storage cp "$out/run.json" "$destination/run.json"
  if [ -n "$(find "$out/artifacts" -type f -print -quit)" ]; then
    gcloud storage cp --recursive "$out/artifacts" "$destination/"
  fi
  tar -C "$out" -cf "$out/artifacts.tar" artifacts
  gcloud storage cp "$out/artifacts.tar" "$destination/artifacts.tar"
  [ "${#setup_failed_steps[@]}" -eq 0 ] || return 3
  printf '%s\n' "${verdict_rows[@]}" > "$out/verdict.tsv"
  gcloud storage cp "$out/verdict.tsv" "$destination/verdict.tsv"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then daemon_go_main "$@"; fi
