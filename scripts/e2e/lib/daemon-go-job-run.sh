#!/usr/bin/env bash
# Run the requested steps inside the build Job. verdict.tsv is uploaded last.
set -euo pipefail

# A top-level result only; an indented subtest cannot satisfy its parent.
daemon_go_result() {
  local log=$1 name=$2
  if go_tests_passed "$log" "$name" >/dev/null; then printf 'PASS'; return; fi
  if grep -Fq -- "--- FAIL: $name (" < <(grep '^--- FAIL: ' "$log"); then printf 'FAIL'; return; fi
  if grep -Fq -- "--- SKIP: $name (" < <(grep '^--- SKIP: ' "$log"); then printf 'SKIP'; return; fi
  printf 'MISSING'
}

daemon_go_main() {
  local config=$1 out=$2 destination=$3 scratch=${4:-/scratch} n=0 step dir packages tests status name result port nats_pid=''
  # The Job uploads the helper beside this script.
  # shellcheck disable=SC1091
  source "$(dirname "$0")/go-tests-passed.sh"
  # shellcheck disable=SC1091
  source "$(dirname "$0")/report-port.sh"
  eval "$(jq -r '.env | to_entries[] | "export " + .key + "=" + (.value | @sh)' "$config")"
  mkdir -p "$out/artifacts" "$scratch/testpg" "$scratch/bin" "$scratch/nats"
  export LEGION_TESTPG_DIR="$scratch/testpg"
  export LEGION_TEST_PG_DSN='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable'
  export LEGION_GO_JOB_ARTIFACTS="$out/artifacts"
  legion-testpg ensure
  if ! command -v cc >/dev/null; then
    if [ "$(jq -r '.race' "$config")" = true ]; then echo 'no cc for --race' >&2; else echo 'no cc for cgo' >&2; fi
    return 3
  fi
  export CGO_ENABLED=1
  local -a package_parallel=()
  if [ "$(jq -r '.nats' "$config")" = true ]; then
    package_parallel=(-p 1)
    GOBIN="$scratch/bin" go install github.com/nats-io/nats-server/v2@v2.15.3
    "$scratch/bin/nats-server" -js -a 127.0.0.1 -p -1 -m -1 -sd "$scratch/nats" >"$out/nats.log" 2>&1 &
    nats_pid=$!
    for _ in {1..120}; do
      if grep -q 'Server is ready' "$out/nats.log"; then break; fi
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
  : > "$out/verdict.pending"
  while IFS= read -r step; do
    n=$((n + 1))
    dir=$(jq -r '.dir' <<<"$step")
    mapfile -t packages < <(jq -r '.packages[]' <<<"$step")
    mapfile -t tests < <(jq -r '.tests[]' <<<"$step")
    local pattern
    local -a race=()
    pattern=$(IFS='|'; echo "${tests[*]}")
    [ "$(jq -r '.race' "$config")" != true ] || race=(-race)
    set +e
    go -C "$dir" test -v -count=1 -timeout "$(jq -r '.timeout' "$config")" "${package_parallel[@]}" "${race[@]}" -run "^($pattern)\$" "${packages[@]}" 2>&1 | tee "$out/step-$n.log"
    local -a statuses=("${PIPESTATUS[@]}")
    set -e
    [ "${statuses[1]}" -eq 0 ] || { echo "step $n: could not write its log" >&2; return 3; }
    status=${statuses[0]}
    gcloud storage cp "$out/step-$n.log" "$destination/step-$n.log"
    for name in "${tests[@]}"; do
      result=$(daemon_go_result "$out/step-$n.log" "$name")
      if [ "$status" -ne 0 ] && [ "$result" = PASS ]; then result=FAIL; fi
      printf '%s\t%s\t%s\n' "$n" "$name" "$result" >> "$out/verdict.pending"
    done
  done < <(jq -c '.steps[]' "$config")
  [ -z "$nats_pid" ] || kill "$nats_pid" 2>/dev/null || true
  jq --arg job "${JOB_NAME:-}" '.job = $job' "$config" > "$out/run.json"
  gcloud storage cp "$out/run.json" "$destination/run.json"
  if [ -n "$(find "$out/artifacts" -type f -print -quit)" ]; then
    gcloud storage cp --recursive "$out/artifacts" "$destination/"
  fi
  tar -C "$out" -cf "$out/artifacts.tar" artifacts
  gcloud storage cp "$out/artifacts.tar" "$destination/artifacts.tar"
  mv "$out/verdict.pending" "$out/verdict.tsv"
  gcloud storage cp "$out/verdict.tsv" "$destination/verdict.tsv"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then daemon_go_main "$@"; fi
