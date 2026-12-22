#!/usr/bin/env bash
# Run the requested steps inside the build Job. verdict.tsv is uploaded last.
set -euo pipefail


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
    (reduce inputs as $event ({};
      if ($event | type) == "object" and
         ($event.Test | type) == "string" and ($event.Package | type) == "string" and
         (["pass", "skip", "fail"] | index($event.Action)) != null and
         ($names | index($event.Test)) != null
      then
        (if $event.Action == "fail" then 3 elif $event.Action == "skip" then 2 else 1 end) as $rank |
        .[$event.Test][$event.Package] = ([.[$event.Test][$event.Package] // 0, $rank] | max)
      else . end)) as $results |
    $names[] as $name |
    ($results[$name] // {}) as $packages |
    ([$packages[]] | max // 0) as $rank |
    ($packages | keys | map(package_name) | sort | if length == 0 then "none" else join(",") end) as $where |
    [$name, (["MISSING", "PASS", "SKIP", "FAIL"][$rank]), $where] | @tsv
  ' "$log"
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
    if ! bash "$(dirname "${BASH_SOURCE[0]}")/daemon-go-job-shared.sh" "$(jq -r '.object' <<<"$copy")" "$(jq -r '.generation' <<<"$copy")" "$(jq -r '.sha256' <<<"$copy")" "$dir/nats-server.part"; then
      echo "the nats-server copy is not the binary of sha256 $(jq -r '.sha256' <<<"$copy") that the client read" >&2
      return 1
    fi
    chmod 0555 "$dir/nats-server.part"
    mv -f "$dir/nats-server.part" "$dir/nats-server"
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

daemon_go_module_downloads() {
  [ -d "$1" ] || return 0
  # Go writes lock files and checksums even when it uses only the tar's files.
  find "$1" -type f -path '*/@v/*' \( -name '*.info' -o -name '*.mod' -o -name '*.zip' \) -printf '%P\n' |
    LC_ALL=C sort
}

daemon_go_main() {
  local config=$1 out=$2 destination=$3 scratch=${4:-/scratch} n=0 step dir packages tests status name result where row port nats_pid=''
  local -a verdict_rows=() step_codes=()
  # shellcheck disable=SC1091
  source "$(dirname "$0")/report-port.sh"
  mkdir -p "$out/artifacts" "$scratch/testpg" "$scratch/bin" "$scratch/nats"
  local download_cache=${GOMODCACHE:-$scratch/gomod}/cache/download
  local cache_baseline=$scratch/module-downloads-before
  daemon_go_module_downloads "$download_cache" > "$cache_baseline" || cache_baseline=''
  export LEGION_TESTPG_DIR="$scratch/testpg"
  export LEGION_TEST_PG_DSN='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable'
  export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
  export BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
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
    if ! bash "$(dirname "${BASH_SOURCE[0]}")/daemon-go-job-shared.sh" "$(jq -r '.object' <<<"$jj")" "$(jq -r '.generation' <<<"$jj")" "$(jq -r '.sha256' <<<"$jj")" "$scratch/jj/jj.part"; then
      echo "the jj copy is not the binary of sha256 $(jq -r '.sha256' <<<"$jj") that the client read" >&2
      return 3
    fi
    chmod 0555 "$scratch/jj/jj.part"
    mv -f "$scratch/jj/jj.part" "$scratch/jj/jj"
    export PATH="$scratch/jj:$PATH"
    echo "jj: $("$scratch/jj/jj" --version), the copy at $(jq -r '.object' <<<"$jj")"
  fi
  legion-testpg ensure
  local pg_bin pg_user rolsuper max_connections max_prepared_transactions
  pg_bin=$(pg_config --bindir)
  pg_user=$(id -un)
  psql -Xq -v ON_ERROR_STOP=1 -h "$LEGION_TESTPG_DIR/sockets" -p 5433 -U "$pg_user" -d postgres \
    -c 'ALTER ROLE legion_test SUPERUSER'
  # CI's servers hold no vector in template1, so the Dispatch migration that creates it runs as the
  # test login, which then owns it, and the store's vector tests read that owner. legion-testpg puts
  # vector in template1 as the cluster's superuser, so this server drops that copy to match CI's.
  psql -Xq -v ON_ERROR_STOP=1 -h "$LEGION_TESTPG_DIR/sockets" -p 5433 -U "$pg_user" -d template1 \
    -c 'DROP EXTENSION vector'
  legion-testpg stop
  # Every setting of CI's Postgres services (.github/scripts/postgres-service-settings.sh --command),
  # and the preload of CI's pg_stat server (bazel/postgres:server_pg_stat), whose tests, such as the
  # Dispatch priorities read's bounds, the Job runs on this one server. lib/daemon-go-job.test.ts
  # holds these options to both.
  "$pg_bin/pg_ctl" --pgdata "$LEGION_TESTPG_DIR/data" --log "$LEGION_TESTPG_DIR/server.log" --wait --timeout 120 \
    --options "-p 5433 -k $LEGION_TESTPG_DIR/sockets -c listen_addresses=127.0.0.1 -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1255 -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off -c shared_buffers=256MB -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c huge_pages=off -c dynamic_shared_memory_type=mmap -c jit=off -c wal_level=minimal -c max_wal_senders=0" start
  rolsuper=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'select rolsuper from pg_roles where rolname = current_user')
  max_connections=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'show max_connections')
  max_prepared_transactions=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'show max_prepared_transactions')
  [[ $rolsuper = t && $max_connections =~ ^[0-9]+$ && $max_prepared_transactions =~ ^[0-9]+$ ]] &&
    [ "$max_connections" -ge 1255 ] && [ "$max_prepared_transactions" -ge 10 ] || {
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
      export LEGION_TEST_NATS_IMAGE_HELPER="$scratch/bin/natsimage"
      export "LEGION_TEST_NATS_SERVER_${release//./_}=$scratch/bin/nats-server"
      echo "NATS image helper: $scratch/bin/natsimage, running nats-server $release as a process"
    fi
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
    # A test can print a framing byte itself; the shared process identity remains trusted.
    set +e
    env -u OUTPUT -u INPUT go -C "$dir" test -json -count=1 -timeout "$(jq -r '.timeout' "$config")" "${package_parallel[@]}" "${race[@]}" -run "^($pattern)\$" "${packages[@]}" 2>"$out/step-$n.stderr.log" | tee "$out/step-$n.log"
    local -a statuses=("${PIPESTATUS[@]}")
    set -e
    [ "${statuses[1]}" -eq 0 ] || { echo "step $n: could not write its log" >&2; return 3; }
    status=${statuses[0]}
    step_codes+=("$status")
    gcloud storage cp "$out/step-$n.log" "$destination/step-$n.log"
    gcloud storage cp "$out/step-$n.stderr.log" "$destination/step-$n.stderr.log"
    daemon_go_results "$out/step-$n.log" "$names" "$module" > "$out/step-$n.verdict" || return 3
    while IFS=$'\t' read -r name result where; do
      printf -v row '%s\t%s\t%s\t%s' "$n" "$name" "$result" "$where"
      verdict_rows+=("$row")
    done < "$out/step-$n.verdict"
  done < <(jq -c '.steps[]' "$config")
  [ -z "$nats_pid" ] || kill "$nats_pid" 2>/dev/null || true
  local status_json
  status_json=$(printf '%s\n' "${step_codes[@]}" | jq -s '.')
  jq --arg job "${JOB_NAME:-}" --argjson connections "$max_connections" --argjson prepared "$max_prepared_transactions" \
    --argjson statuses "$status_json" '
      del(.go_module_cache_misses, .go_module_cache_miss_count) |
      .job = $job | .step_exit_codes = $statuses |
      .postgresql = {rolsuper: true, max_connections: $connections, max_prepared_transactions: $prepared}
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
