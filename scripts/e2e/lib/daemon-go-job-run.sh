#!/usr/bin/env bash
# Run the requested steps inside the build Job. verdict.tsv is uploaded last.
set -euo pipefail


daemon_go_results() {
  local log=$1 names=$2 module=$3
  jq -nr --argjson names "$names" --arg module "$module" '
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

# daemon_go_nats_server <dir>: puts at <dir>/nats-server the nats-server release CI pins for this
# machine's architecture: the row of .github/ci-tools.yaml (CI_TOOLS_MANIFEST where set) names the
# release tarball (primary) and its sha256 (digest), and a tarball of another digest is refused.
# The row is read here rather than through .github/scripts/ci-tools.sh, which picks its fetch
# function at run time by a name the source scan of lib/start-settings.test.ts cannot read in a file
# a script of scripts/e2e sources. Run from the checkout's root.
daemon_go_nats_server() {
  local dir=$1 row arch url digest version
  case $(uname -m) in
    x86_64) row=nats-server arch=amd64 ;;
    aarch64) row=nats-server-aarch64 arch=arm64 ;;
    *) echo "no nats-server row of .github/ci-tools.yaml is built for $(uname -m)" >&2; return 1 ;;
  esac
  { read -r url && read -r digest && read -r version; } < <(
    python3 - "${CI_TOOLS_MANIFEST:-.github/ci-tools.yaml}" "$row" <<'EOF'
import sys
import yaml

with open(sys.argv[1]) as manifest:
    row = next(row for row in yaml.safe_load(manifest)["tools"] if row["name"] == sys.argv[2])
for field in ("primary", "digest", "version"):
    print(row[field])
EOF
  ) && [ -n "$url" ] && [ -n "$digest" ] && [ -n "$version" ] ||
    { echo "the $row row of .github/ci-tools.yaml could not be read" >&2; return 1; }
  curl -fsSL --retry 3 -o "$dir/nats-server.tar.gz" "$url" || { echo "the pinned nats-server could not be fetched from $url" >&2; return 1; }
  echo "$digest  $dir/nats-server.tar.gz" | sha256sum -c --status - ||
    { echo "$url is not the nats-server .github/ci-tools.yaml pins (sha256 $digest)" >&2; return 1; }
  echo "nats-server $version: $url, sha256 $digest"
  tar -xzf "$dir/nats-server.tar.gz" -C "$dir" --strip-components=1 "nats-server-v$version-linux-$arch/nats-server" || return 1
  rm -f "$dir/nats-server.tar.gz"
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
    --options "-p 5433 -k $LEGION_TESTPG_DIR/sockets -c listen_addresses=127.0.0.1 -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1038 -c max_prepared_transactions=10 -c shared_buffers=256MB -c shared_preload_libraries=pg_textsearch -c huge_pages=off -c dynamic_shared_memory_type=mmap -c jit=off -c wal_level=minimal -c max_wal_senders=0" start
  rolsuper=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'select rolsuper from pg_roles where rolname = current_user')
  max_connections=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'show max_connections')
  max_prepared_transactions=$(psql "$LEGION_TEST_PG_DSN" -XAtq -v ON_ERROR_STOP=1 -c 'show max_prepared_transactions')
  [[ $rolsuper = t && $max_connections =~ ^[0-9]+$ && $max_prepared_transactions =~ ^[0-9]+$ ]] &&
    [ "$max_connections" -ge 1038 ] && [ "$max_prepared_transactions" -ge 10 ] || {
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
    # A test can print a framing byte itself; the shared process identity remains trusted.
    set +e
    env -u OUTPUT -u INPUT -u CONFIG go -C "$dir" test -json -count=1 -timeout "$(jq -r '.timeout' "$config")" "${package_parallel[@]}" "${race[@]}" -run "^($pattern)\$" "${packages[@]}" 2>"$out/step-$n.stderr.log" | tee "$out/step-$n.log"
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
