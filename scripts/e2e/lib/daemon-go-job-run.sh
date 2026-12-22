#!/usr/bin/env bash
# Run the requested steps inside the build Job. verdict.tsv is uploaded last.
set -euo pipefail


daemon_go_results() {
  local log=$1 names=$2 module=$3 package=${4:-}
  # A step's names can pass the 128 KiB cap on one argument once written as JSON, so jq reads them
  # from a file.
  jq -nr --slurpfile names <(printf '%s' "$names") --arg module "$module" --arg package "$package" '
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
        if $event.Action == "skip" and $wanted[$name] != null then .skipped[$name] += 1 else . end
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
    ([$packages[]] | max // 0) as $rank |
    ($packages | keys | map(package_name) | sort | if length == 0 then "none" else join(",") end) as $where |
    [$name, (["MISSING", "PASS", "SKIP", "FAIL"][$rank]), $where, ($out.skipped[$name] // 0)] | @tsv
  ' "$log"
}

# Captures both statuses: a log write failure must not be reported as a test result.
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

# CI has one EXPECTED_SKIPS table, keyed by import path. Its targets narrow the package's
# allowance to the names they run. Do the same for the Job's selection, which may span targets.
daemon_go_database_skips() {
  local log=$1 pattern=$2 packages=$3 package failed=0
  while IFS= read -r package; do
    echo "database-skips-check: $package"
    # The inventory can exceed the limit on an exec argument. Pass it to a new shell on stdin
    # and use the builtin source to give the tested checker the selection.
    bash -c 'IFS= read -r pattern; source "$0" "$@" "-run=^($pattern)\$"' \
      packages/envoy/scripts/database-skips.sh --report "$log" --package "$package" <<<"$pattern" ||
      failed=1
  done <<<"$packages"
  return "$failed"
}

daemon_go_shared_executable() {
  local copy=$1 path=$2 fields object generation sha256
  fields=$(jq -er '[.object, .generation, .sha256] | if all(.[]; type == "string" and length > 0) then @tsv else error("invalid shared executable copy") end' <<<"$copy") || return 1
  IFS=$'\t' read -r object generation sha256 <<<"$fields"
  bash "$(dirname "${BASH_SOURCE[0]}")/daemon-go-job-shared.sh" "$object" "$generation" "$sha256" "$path.part" &&
    chmod 0555 "$path.part" && mv -f "$path.part" "$path"
}

# daemon_go_nats_server <dir> [<config>]: puts at <dir>/nats-server the nats-server release CI pins.
# Where <config> names a `nats_server` copy and this machine is x86_64, it is that copy: the binary
# the client took out of the pinned release tarball and keeps in the build bucket, held to the
# SHA-256 the client read, so the Job fetches nothing through the cluster's NAT.
# Otherwise it runs the .github/scripts/fetch-ci-tool.sh beside this file: it reads the
# nats-server row of .github/ci-tools.yaml (nats-server-aarch64 on arm64; CI_TOOLS_MANIFEST where
# set), fetches the release tarball from its primary under the row's max_time, falls back to its
# second source, refuses a tarball of another digest, and takes the binary out of it.
# scripts/e2e/daemon-go-job.sh puts that file, ci-tools.sh and the manifest in the Job's tools.tar
# beside this runner, so the fetch is this runner's own and not REF's, which may predate it. It
# runs as a program, not sourced: ci-tools.sh picks its fetch function at run time by a name the
# source scan of lib/start-settings.test.ts cannot read in a file a script of scripts/e2e sources.
# What it says goes to standard output where it succeeds and to standard error where it fails.
daemon_go_nats_server() {
  local dir=$1 config=${2:-} said fetch copy=''
  [ -z "$config" ] || copy=$(jq -c '.nats_server // empty' "$config")
  if [ -n "$copy" ] && [ "$(uname -m)" = x86_64 ]; then
    if ! daemon_go_shared_executable "$copy" "$dir/nats-server"; then
      echo "the nats-server copy is not the binary of sha256 $(jq -r '.sha256' <<<"$copy") that the client read" >&2
      return 1
    fi
    echo "nats-server: the copy at $(jq -r '.object' <<<"$copy")"
    return 0
  fi
  fetch=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/.github/scripts/fetch-ci-tool.sh
  if ! said=$("$fetch" nats-server "$dir/nats-server" 2>&1); then
    printf '%s\n' "$said" >&2
    echo "the nats-server .github/ci-tools.yaml pins could not be fetched (above)" >&2
    return 1
  fi
  printf '%s\n' "$said"
}

# daemon_go_postgres <config> <key> <dsn>: holds the database at <dsn> to the settings the config's
# <key> lists: postgres_settings, the command line every CI Postgres service runs
# (.github/scripts/postgres-service-settings.sh --command), or postgres_pg_stat_settings, those of
# //bazel/postgres:server_pg_stat. As that script's read-back holds a CI service, each `show` must
# print the value the list gives, and the role must be a superuser. It reads the database's locale
# too, which comes from the image, and sets server, the caller's variable, to what it read, for
# run.json. A list that names nothing is refused: a read-back of no setting would pass any server.
# It prints one line of what it read, or an error naming each value that differs and returns 1.
daemon_go_postgres() {
  local config=$1 key=$2 dsn=$3 setting shown identity rolsuper datcollate datctype datlocprovider problems='' i
  local -a settings=() shows=() values=()
  mapfile -t settings < <(jq -r --arg key "$key" '.[$key] // [] | .[]' "$config")
  [ "${#settings[@]}" -gt 0 ] || { echo "invalid PostgreSQL settings: the configuration names no PostgreSQL settings in $key to hold the server to" >&2; return 1; }
  for setting in "${settings[@]}"; do shows+=(-c "show ${setting%%=*}"); done
  shown=$(psql "$dsn" -XAtq -v ON_ERROR_STOP=1 "${shows[@]}") || { echo "invalid PostgreSQL settings: the server at $dsn did not answer them" >&2; return 1; }
  mapfile -t values <<<"$shown"
  identity=$(psql "$dsn" -XAtq -v ON_ERROR_STOP=1 \
    -c 'select rolsuper, datcollate, datctype, datlocprovider from pg_roles, pg_database where rolname = current_user and datname = current_database()') ||
    { echo "invalid PostgreSQL settings: the server at $dsn did not say who it serves" >&2; return 1; }
  IFS='|' read -r rolsuper datcollate datctype datlocprovider <<<"$identity"
  [ "$rolsuper" = t ] || problems+=" rolsuper=$rolsuper, not t;"
  server=$(jq -cn --arg rolsuper "$rolsuper" --arg datcollate "$datcollate" --arg datctype "$datctype" --arg datlocprovider "$datlocprovider" \
    '{rolsuper: ($rolsuper == "t"), settings: {}, datcollate: $datcollate, datctype: $datctype, datlocprovider: $datlocprovider}')
  for i in "${!settings[@]}"; do
    setting=${settings[$i]}
    [ "${values[$i]-}" = "${setting#*=}" ] || problems+=" ${setting%%=*}=${values[$i]-}, not ${setting#*=};"
    server=$(jq -c --arg name "${setting%%=*}" --arg value "${values[$i]-}" '.settings[$name] = $value' <<<"$server")
  done
  [ "${#problems}" -eq 0 ] || { echo "invalid PostgreSQL settings at $dsn:${problems%;}" >&2; return 1; }
  printf 'PostgreSQL at %s: rolsuper=%s %s datcollate=%s datctype=%s datlocprovider=%s\n' "${dsn##*@}" "$rolsuper" "${settings[*]}" "$datcollate" "$datctype" "$datlocprovider"
}

daemon_go_module_downloads() {
  [ -d "$1" ] || return 0
  # Go writes lock files and checksums even when it uses only the tar's files.
  find "$1" -type f -path '*/@v/*' \( -name '*.info' -o -name '*.mod' -o -name '*.zip' \) -printf '%P\n' |
    LC_ALL=C sort
}

daemon_go_main() {
  local config=$1 out=$2 destination=$3 scratch=${4:-/scratch} n=0 step dir packages tests status name result where row port nats_pid='' server postgresql
  local -a verdict_rows=() step_codes=() race=() database=() go_flags=() go_test=()
  local -a database_skip_codes=()
  # shellcheck disable=SC1091
  source "$(dirname "$0")/report-port.sh"
  mkdir -p "$out/artifacts" "$scratch/bin" "$scratch/nats"
  local download_cache=${GOMODCACHE:-$scratch/gomod}/cache/download
  local cache_baseline=$scratch/module-downloads-before
  daemon_go_module_downloads "$download_cache" > "$cache_baseline" || cache_baseline=''
  # The databases are CI's: its Postgres service, at the URL ci.yaml's jobs export, and its pg_stat
  # server, at the variable //bazel/postgres:server_pg_stat's targets read, both run beside this
  # container (daemon-go-job.yaml's postgres and postgres-pg-stat containers).
  local dsn='postgres://postgres:ci@localhost:5432/postgres?sslmode=disable'
  local pg_stat_dsn='postgres://postgres:ci@localhost:5433/postgres?sslmode=disable'
  export DISPATCH_TEST_DATABASE_URL="$dsn" BROKER_TEST_DATABASE_URL="$dsn" LEGION_TEST_PG_DSN="$dsn" LEGION_E2E_PG_DSN="$dsn"
  export DISPATCH_PG_STAT_DATABASE_URL="$pg_stat_dsn"
  export LEGION_GO_JOB_ARTIFACTS="$out/artifacts"
  # The leak guard's push tests record with LEGION_PREPUSH_STRACE: the install-strace build that the
  # client copied into the Job's input. It is set only once the copy has the digest the client read
  # beside that build.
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
  # The jj the tested tree's .github/ci-tools.yaml pins, which the client copied into the bucket,
  # goes first on PATH, as .github/actions/install-jj puts it first on CI's: fixturegit.PinnedJJ
  # tests the jj on PATH whose bytes have that row's digest, and the worker image's own jj can be
  # another release. It is on PATH only once the copy has the digest the client read.
  local jj
  jj=$(jq -c '.jj // empty' "$config")
  if [ -n "$jj" ]; then
    mkdir -p "$scratch/jj"
    if ! daemon_go_shared_executable "$jj" "$scratch/jj/jj"; then
      echo "the jj copy is not the binary of sha256 $(jq -r '.sha256' <<<"$jj") that the client read" >&2
      return 3
    fi
    export PATH="$scratch/jj:$PATH"
    echo "jj: $("$scratch/jj/jj" --version), the copy at $(jq -r '.object' <<<"$jj")"
  fi
  daemon_go_postgres "$config" postgres_settings "$dsn" || return 3
  postgresql=$(jq -c '{postgres: .}' <<<"$server")
  daemon_go_postgres "$config" postgres_pg_stat_settings "$pg_stat_dsn" || return 3
  postgresql=$(jq -c --argjson server "$server" '.postgres_pg_stat = $server' <<<"$postgresql")
  if ! command -v cc >/dev/null; then
    if [ "$(jq -r '.race' "$config")" = true ]; then echo 'no cc for --race' >&2; else echo 'no cc for cgo' >&2; fi
    return 3
  fi
  export CGO_ENABLED=1
  local -a package_parallel=()
  if [ "$(jq -r '.nats' "$config")" = true ]; then
    package_parallel=(-p 1)
    daemon_go_nats_server "$scratch/bin" "$config" || return 3
    # The log exists before the start: the server's own redirect opens it in the background child,
    # which can run after the first grep below, and grep then says on stderr that it has no file.
    : >"$out/nats.log"
    "$scratch/bin/nats-server" -js -a 127.0.0.1 -p -1 -m -1 -sd "$scratch/nats" >>"$out/nats.log" 2>&1 &
    nats_pid=$!
    for _ in {1..120}; do
      # The backgrounded server opens nats.log, so the first iteration may find it absent and must not grep it.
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
    # The tests of a nats-server release itself (testnats.StartContainer) start it through the
    # image helper. This pod has no Docker, so the runner builds the tested tree's helper and names
    # it the release binary above, which the helper then runs as a process: the release tarball's
    # nats-server, the bytes that release's image carries.
    if [ -d packages/envoy/internal/testnats/cmd/natsimage ]; then
      local release
      release=$("$scratch/bin/nats-server" --version)
      release=${release##* v}
      go -C packages/envoy build -o "$scratch/bin/natsimage" ./internal/testnats/cmd/natsimage || return 3
      [[ $release =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "invalid nats-server release: $release" >&2; return 3; }
      export LEGION_TEST_NATS_IMAGE_HELPER="$scratch/bin/natsimage"
      export "TESTNATS_SERVER_${release//./_}=$scratch/bin/nats-server"
      echo "NATS image helper: $scratch/bin/natsimage, running nats-server $release as a process"
    fi
  fi
  local whole actual_steps=$scratch/executed-steps.ndjson actual_skips=$scratch/subtest-skips.tsv subtest_count
  [ "$(jq -r '.race' "$config")" != true ] || race=(-race)
  go_flags=(-count=1 -timeout "$(jq -r '.timeout' "$config")" "${package_parallel[@]}" "${race[@]}")
  : >"$actual_steps"
  : >"$actual_skips"
  while IFS= read -r step; do
    n=$((n + 1))
    dir=$(jq -r '.dir' <<<"$step")
    mapfile -t packages < <(jq -r '.packages[]' <<<"$step")
    local module names pattern logged errors pg_names pg_pattern listing inventory import_path='' step_status check_code
    module=$(go -C "$dir" mod edit -json | jq -er '.Module.Path')
    go_test=(go -C "$dir" test)
    logged=$out/step-$n.log errors=$out/step-$n.stderr.log
    : >"$logged"
    : >"$errors"
    names=$(jq -c '.tests' <<<"$step")
    whole=$(jq -r '.whole_package // false' <<<"$step")
    step_status=0
    if [ "$whole" = true ]; then
      # Ask Go on the Job: the checked-out sources, build flags and cgo must be those of the run.
      if ! listing=$(env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL_FROM \
        "${go_test[@]}" -json -list . "${go_flags[@]}" "${packages[@]}" 2>>"$errors"); then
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
      pg_names=$(jq -c --slurpfile names <(printf '%s' "$names") '
        [.pg_stat_tests[] | select(. as $name | $names[0] | index($name) != null)] | unique' <<<"$step")
      pg_pattern=$(jq -r 'join("|")' <<<"$pg_names")
      # A large package can have too many names for one -run argument. Exclude only the pg_stat
      # names from the ordinary server, then run those names together on their own server.
      if [ "$(jq length <<<"$pg_names")" -lt "$(jq length <<<"$names")" ]; then
        local -a skip=()
        [ -z "$pg_pattern" ] || skip=(-skip "^($pg_pattern)\$")
        daemon_go_run_tests "$logged" "$errors" env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL_FROM \
          "${go_test[@]}" -json "${go_flags[@]}" "${skip[@]}" "${packages[@]}" || return 3
        step_status=$status
      fi
      if [ -n "$pg_pattern" ]; then
        daemon_go_run_tests "$logged" "$errors" env -u OUTPUT -u INPUT \
          DISPATCH_TEST_DATABASE_URL_FROM=DISPATCH_PG_STAT_DATABASE_URL \
          "${go_test[@]}" -json "${go_flags[@]}" -run "^($pg_pattern)\$" "${packages[@]}" || return 3
        [ "$status" -eq 0 ] || step_status=$status
      fi
    else
      mapfile -t tests < <(jq -r '.tests[]' <<<"$step")
      pattern=$(IFS='|'; echo "${tests[*]}")
      database=()
      case $(jq -r '.database // "postgres"' <<<"$step") in
        postgres) ;;
        pg_stat) database=(DISPATCH_TEST_DATABASE_URL_FROM=DISPATCH_PG_STAT_DATABASE_URL) ;;
        *) echo "step $n names a database the Job does not run: $(jq -c '.database' <<<"$step")" >&2; return 3 ;;
      esac
      daemon_go_run_tests "$logged" "$errors" env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL_FROM \
        "${database[@]}" "${go_test[@]}" -json "${go_flags[@]}" -run "^($pattern)\$" "${packages[@]}" || return 3
      step_status=$status
    fi
    check_code=null
    if [ "$dir" = packages/envoy ] && [ "$step_status" -eq 0 ]; then
      local checked_packages
      if [ "$whole" = true ]; then
        checked_packages=$import_path
        # The two runs with -skip and -run select complementary sets of this build's inventory.
        pattern=$(jq -r 'join("|")' <<<"$names")
      else
        # A named step can select tests from several packages. Go also reports packages where
        # the selection matched nothing; those did not give us a report of any test to check.
        checked_packages=$(jq -r 'select(.Test != null) | .Package // empty' "$logged" | sort -u) || return 3
      fi
      check_code=0
      daemon_go_database_skips "$logged" "$pattern" "$checked_packages" >>"$errors" 2>&1 || check_code=1
    fi
    database_skip_codes+=("$check_code")
    jq -c --slurpfile names <(printf '%s' "$names") '.tests = $names[0]' <<<"$step" >>"$actual_steps"
    step_codes+=("$step_status")
    gcloud storage cp "$logged" "$destination/step-$n.log"
    gcloud storage cp "$errors" "$destination/step-$n.stderr.log"
    daemon_go_results "$logged" "$names" "$module" "$import_path" > "$out/step-$n.verdict" || return 3
    while IFS=$'\t' read -r name result where subtest_count; do
      printf -v row '%s\t%s\t%s\t%s' "$n" "$name" "$result" "$where"
      verdict_rows+=("$row")
      if [ "$subtest_count" -gt 0 ]; then
        printf '%s\t%s\t%s\n' "$n" "$name" "$subtest_count" >>"$actual_skips"
      fi
    done < "$out/step-$n.verdict"
  done < <(jq -c '.steps[]' "$config")
  [ -z "$nats_pid" ] || kill "$nats_pid" 2>/dev/null || true
  local status_json
  status_json=$(printf '%s\n' "${step_codes[@]}" | jq -s '.')
  jq --arg job "${JOB_NAME:-}" --argjson postgresql "$postgresql" --argjson statuses "$status_json" \
    --argjson skip_codes "$(printf '%s\n' "${database_skip_codes[@]}" | jq -s '.')" \
    --slurpfile steps "$actual_steps" --rawfile skips "$actual_skips" '
      del(.go_module_cache_misses, .go_module_cache_miss_count) |
      .job = $job | .steps = $steps | .step_exit_codes = $statuses | .postgresql = $postgresql |
      .database_skip_check_exit_codes = $skip_codes |
      .skipped_subtests = [$skips | splits("\n") | select(length > 0) | split("\t") |
        {step:(.[0] | tonumber), test:.[1], count:(.[2] | tonumber)}]
    ' "$config" > "$out/run.json"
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
  printf '%s\n' "${verdict_rows[@]}" > "$out/verdict.tsv"
  gcloud storage cp "$out/verdict.tsv" "$destination/verdict.tsv"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then daemon_go_main "$@"; fi
