#!/usr/bin/env bash
# Run the requested steps inside the build Job. verdict.tsv is uploaded last.
set -euo pipefail


# daemon_go_results <log> <names> <module>: a name, its result and its packages for each of names
# (a JSON array of top-level tests), from the step's go test -json log. A name's result in a package
# is its own, but that a test whose every subtest skipped is a skip: Go reports it passed, though
# nothing in it was verified. Subtests count the same way at every depth, so a subtest that passed
# with every subtest of its own skipped is a skipped subtest of its parent. Over packages the result
# is the worst: fail, then skip, then pass; a name with no result is missing.
daemon_go_results() {
  local log=$1 names=$2 module=$3
  # A step's names can pass the 128 KiB cap on one argument once written as JSON, so jq reads them
  # from a file.
  jq -nr --slurpfile names <(printf '%s' "$names") --arg module "$module" '
    $names[0] as $names |
    def package_name:
      if . == $module then "."
      elif startswith($module + "/") then "./" + .[(($module | length) + 1):]
      else . end;
    # effective($tests; $name): the result of $name, where $tests is every result of one top-level
    # test and its subtests in one package, by name (1 pass, 2 skip, 3 fail). Deepest first, each
    # test tells the nearest test above it that it ran, and whether it skipped.
    def effective($tests; $name):
      (reduce ($tests | keys | sort_by(-(split("/") | length)))[] as $test ({result: {}, ran: {}, skipped: {}};
        (if $tests[$test] == 1 and (.ran[$test] // 0) > 0 and .skipped[$test] == .ran[$test] then 2 else $tests[$test] end) as $result |
        .result[$test] = $result |
        ($test | split("/")) as $parts |
        (first(range(($parts | length) - 1; 0; -1) as $i | $parts[:$i] | join("/") | select($tests[.] != null)) // null) as $parent |
        if $parent == null then .
        else .ran[$parent] += 1 | if $result == 2 then .skipped[$parent] += 1 else . end
        end)).result[$name];
    (reduce inputs as $event ({};
      if ($event | type) == "object" and
         ($event.Test | type) == "string" and ($event.Package | type) == "string" and
         (["pass", "skip", "fail"] | index($event.Action)) != null and
         ($names | index($event.Test | split("/")[0])) != null
      then
        (if $event.Action == "fail" then 3 elif $event.Action == "skip" then 2 else 1 end) as $rank |
        ($event.Test | split("/")[0]) as $top |
        .[$top][$event.Package][$event.Test] = ([.[$top][$event.Package][$event.Test] // 0, $rank] | max)
      else . end)) as $results |
    $names[] as $name |
    # Only a package where the test itself emitted a result holds it: a subtest alone is no result.
    ($results[$name] // {} | with_entries(select(.value[$name] != null))) as $packages |
    ([$packages[] | effective(.; $name)] | max // 0) as $rank |
    ($packages | keys | map(package_name) | sort | if length == 0 then "none" else join(",") end) as $where |
    [$name, (["MISSING", "PASS", "SKIP", "FAIL"][$rank]), $where] | @tsv
  ' "$log"
}

# daemon_go_nats_server <dir>: puts at <dir>/nats-server the nats-server release CI pins for this
# machine's architecture, with the .github/scripts/fetch-ci-tool.sh beside this file: it reads the
# nats-server row of .github/ci-tools.yaml (nats-server-aarch64 on arm64; CI_TOOLS_MANIFEST where
# set), fetches the release tarball from its primary under the row's max_time, falls back to its
# second source, refuses a tarball of another digest, and takes the binary out of it.
# scripts/e2e/daemon-go-job.sh puts that file, ci-tools.sh and the manifest in the Job's tools.tar
# beside this runner, so the fetch is this runner's own and not REF's, which may predate it. It
# runs as a program, not sourced: ci-tools.sh picks its fetch function at run time by a name the
# source scan of lib/start-settings.test.ts cannot read in a file a script of scripts/e2e sources.
# What it says goes to standard output where it succeeds and to standard error where it fails.
daemon_go_nats_server() {
  local dir=$1 said fetch
  fetch=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/.github/scripts/fetch-ci-tool.sh
  if ! said=$("$fetch" nats-server "$dir/nats-server" 2>&1); then
    printf '%s\n' "$said" >&2
    echo "the nats-server .github/ci-tools.yaml pins could not be fetched (above)" >&2
    return 1
  fi
  printf '%s\n' "$said"
}

# daemon_go_helper_tests <dir> <names> <module> <package>...: each of names (a JSON array) that is a
# top-level test of the packages that needs the NATS image helper, as the step's module reads its
# own tests (internal/testnats/cmd/imagehelpertests, whose doc says how), with the packages that
# hold it, named as daemon_go_results names them: a name and its packages apart by a tab, a line
# each. The helper runs nats-server containers through Docker, which a build Job has none of. A line
# the command prints that is not a name and an import path fails it, as the command does.
daemon_go_helper_tests() {
  local dir=$1 names=$2 module=$3 listed
  shift 3
  listed=$(go -C "$dir" run ./internal/testnats/cmd/imagehelpertests "$@") || return 3
  printf '%s' "$listed" | jq -Rnr --slurpfile names <(printf '%s' "$names") --arg module "$module" '
    def package_name:
      if . == $module then "."
      elif startswith($module + "/") then "./" + .[(($module | length) + 1):]
      else . end;
    ([inputs | select(length > 0) | split("\t") |
      if length == 2 and (.[0] | test("^Test[A-Za-z0-9_]*$")) and (.[1] | length > 0) then {name: .[0], package: .[1]}
      else error("imagehelpertests printed a line that is not a test and its package: \(join("\t"))") end]
     | group_by(.name) | map({key: .[0].name, value: (map(.package | package_name) | unique | join(","))}) | from_entries) as $found |
    $names[0] | unique[] | select($found[.] != null) | [., $found[.]] | @tsv
  '
}

daemon_go_main() {
  local config=$1 out=$2 destination=$3 scratch=${4:-/scratch} n=0 step dir packages tests status name result where row port nats_pid=''
  local -a verdict_rows=() step_codes=()
  # shellcheck disable=SC1091
  source "$(dirname "$0")/report-port.sh"
  mkdir -p "$out/artifacts" "$scratch/testpg" "$scratch/bin" "$scratch/nats"
  export LEGION_TESTPG_DIR="$scratch/testpg"
  export LEGION_TEST_PG_DSN='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable'
  export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
  export BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
  export LEGION_GO_JOB_ARTIFACTS="$out/artifacts"
  legion-testpg ensure
  local pg_bin pg_user rolsuper max_connections max_prepared_transactions
  pg_bin=$(pg_config --bindir)
  pg_user=$(id -un)
  psql -Xq -v ON_ERROR_STOP=1 -h "$LEGION_TESTPG_DIR/sockets" -p 5433 -U "$pg_user" -d postgres \
    -c 'ALTER ROLE legion_test SUPERUSER'
  legion-testpg stop
  "$pg_bin/pg_ctl" --pgdata "$LEGION_TESTPG_DIR/data" --log "$LEGION_TESTPG_DIR/server.log" --wait --timeout 120 \
    --options "-p 5433 -k $LEGION_TESTPG_DIR/sockets -c listen_addresses=127.0.0.1 -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1055 -c max_prepared_transactions=10 -c shared_buffers=256MB -c shared_preload_libraries=pg_textsearch -c huge_pages=off -c dynamic_shared_memory_type=mmap -c jit=off -c wal_level=minimal -c max_wal_senders=0" start
  rolsuper=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'select rolsuper from pg_roles where rolname = current_user')
  max_connections=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'show max_connections')
  max_prepared_transactions=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'show max_prepared_transactions')
  [[ $rolsuper = t && $max_connections =~ ^[0-9]+$ && $max_prepared_transactions =~ ^[0-9]+$ ]] &&
    [ "$max_connections" -ge 1055 ] && [ "$max_prepared_transactions" -ge 10 ] || {
      echo "invalid PostgreSQL settings: rolsuper=$rolsuper max_connections=$max_connections max_prepared_transactions=$max_prepared_transactions" >&2
      return 3
    }
  printf 'PostgreSQL: rolsuper=%s max_connections=%s max_prepared_transactions=%s\n' "$rolsuper" "$max_connections" "$max_prepared_transactions"
  if ! command -v cc >/dev/null; then
    if [ "$(jq -r '.race' "$config")" = true ]; then echo 'no cc for --race' >&2; else echo 'no cc for cgo' >&2; fi
    return 3
  fi
  export CGO_ENABLED=1
  local -a package_parallel=()
  if [ "$(jq -r '.nats' "$config")" = true ]; then
    package_parallel=(-p 1)
    daemon_go_nats_server "$scratch/bin" || return 3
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
  fi
  while IFS= read -r step; do
    n=$((n + 1))
    dir=$(jq -r '.dir' <<<"$step")
    mapfile -t packages < <(jq -r '.packages[]' <<<"$step")
    mapfile -t tests < <(jq -r '.tests[]' <<<"$step")
    local module names
    module=$(go -C "$dir" mod edit -json | jq -er '.Module.Path')
    names=$(jq -c '.tests' <<<"$step")
    local pattern
    local -a race=()
    pattern=$(IFS='|'; echo "${tests[*]}")
    [ "$(jq -r '.race' "$config")" != true ] || race=(-race)
    # A test that reaches the NATS image helper starts a nats-server container through Docker. With
    # no helper named, the step runs without those tests, and each is UNKNOWN: not run here, where
    # it could only fail for want of the helper. A REF from before the module's reading of its tests
    # (daemon_go_helper_tests) holds no command for it, and runs every requested test.
    local helper='' skipped helper_name helper_where
    local -a skip=()
    local -A unknown=()
    if [ -z "${LEGION_TEST_NATS_IMAGE_HELPER:-}" ] && [ -d "$dir/internal/testnats/cmd/imagehelpertests" ]; then
      helper=$(daemon_go_helper_tests "$dir" "$names" "$module" "${packages[@]}") || {
        echo "step $n: could not read which tests need the NATS image helper" >&2
        return 3
      }
    fi
    while IFS=$'\t' read -r helper_name helper_where; do
      [ -n "$helper_name" ] || continue
      unknown[$helper_name]=$helper_where
      printf '%s not run here: needs the Docker image helper; CI runs it\n' "$helper_name"
    done <<<"$helper"
    if [ "${#unknown[@]}" -gt 0 ]; then
      skipped=$(cut -f 1 <<<"$helper" | paste -sd '|')
      skip=(-skip "^($skipped)\$")
    fi
    # A test can print a framing byte itself; the shared process identity remains trusted.
    set +e
    env -u OUTPUT -u INPUT go -C "$dir" test -json -count=1 -timeout "$(jq -r '.timeout' "$config")" "${package_parallel[@]}" "${race[@]}" -run "^($pattern)\$" "${skip[@]}" "${packages[@]}" 2>"$out/step-$n.stderr.log" | tee "$out/step-$n.log"
    local -a statuses=("${PIPESTATUS[@]}")
    set -e
    [ "${statuses[1]}" -eq 0 ] || { echo "step $n: could not write its log" >&2; return 3; }
    status=${statuses[0]}
    step_codes+=("$status")
    gcloud storage cp "$out/step-$n.log" "$destination/step-$n.log"
    gcloud storage cp "$out/step-$n.stderr.log" "$destination/step-$n.stderr.log"
    daemon_go_results "$out/step-$n.log" "$names" "$module" > "$out/step-$n.verdict" || return 3
    while IFS=$'\t' read -r name result where; do
      if [ -n "${unknown[$name]+set}" ]; then result=UNKNOWN where=${unknown[$name]}; fi
      printf -v row '%s\t%s\t%s\t%s' "$n" "$name" "$result" "$where"
      verdict_rows+=("$row")
    done < "$out/step-$n.verdict"
  done < <(jq -c '.steps[]' "$config")
  [ -z "$nats_pid" ] || kill "$nats_pid" 2>/dev/null || true
  local status_json
  status_json=$(printf '%s\n' "${step_codes[@]}" | jq -s '.')
  jq --arg job "${JOB_NAME:-}" --argjson connections "$max_connections" --argjson prepared "$max_prepared_transactions" --argjson statuses "$status_json" \
    '.job = $job | .step_exit_codes = $statuses | .postgresql = {rolsuper: true, max_connections: $connections, max_prepared_transactions: $prepared}' "$config" > "$out/run.json"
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
