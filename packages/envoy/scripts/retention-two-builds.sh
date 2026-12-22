#!/usr/bin/env bash
# Run the previous and current owning bus clients against one test hub, each with its keeper
# passing every 200 ms: first both at limits retention, then the current build switching the stream
# to interest retention with the previous build beside it. The run deletes the stream first. In each
# phase the build that starts first runs 8 seconds and the second 4, and the first must still run
# when the second ends, so the two overlap for the second's whole run, some 20 keeper passes of
# each. Each client checks the stream's retention every 100 ms and fails at the first other value;
# the run fails too when either logged a keeper's rewrite of the stream or a retention step's
# failure. Run it with agent-infra's legion-remote-test (legion/remote-test): --script with
# --second-ref <previous commit>, which sets RT_SECOND_ROOT to that checkout and
# LEGION_TEST_NATS_URL to the test hub.
set -euo pipefail
: "${RT_SECOND_ROOT:?the previous checkout is required}"
: "${LEGION_TEST_NATS_URL:?the test hub is required}"
root=$(git rev-parse --show-toplevel)
fixture="$root/packages/envoy/internal/bus/testdata/retention-roll"
scratch=$(mktemp -d)
oldsrc=$(mktemp -d "$RT_SECOND_ROOT/packages/envoy/internal/bus/retention-roll.XXXXXX")
newsrc=$(mktemp -d "$root/packages/envoy/internal/bus/retention-roll.XXXXXX")
oldpid= newpid=
cleanup() {
  for pid in "$oldpid" "$newpid"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then kill "$pid"; wait "$pid" || true; fi
  done
  rm -rf -- "$scratch" "$oldsrc" "$newsrc"
}
trap cleanup EXIT
cp "$fixture/main.go" "$oldsrc/main.go"
cp "$fixture/old.go.txt" "$oldsrc/option.go"
cp "$fixture/main.go" "$newsrc/main.go"
cp "$fixture/new.go.txt" "$newsrc/option.go"
(cd "$RT_SECOND_ROOT/packages/envoy" && go build -o "$scratch/old" "$oldsrc/main.go" "$oldsrc/option.go")
(cd "$root/packages/envoy" && go build -o "$scratch/new" "$newsrc/main.go" "$newsrc/option.go")
wait_ready() {
  local file=$1 pid=$2
  for _ in {1..300}; do
    [[ -f "$file" ]] && return 0
    kill -0 "$pid" 2>/dev/null || return 1
    sleep 0.1
  done
  return 1
}
"$scratch/new" reset
"$scratch/old" limits "$scratch/old.ready" 8s >"$scratch/old.log" 2>&1 & oldpid=$!
wait_ready "$scratch/old.ready" "$oldpid" || { cat "$scratch/old.log"; exit 1; }
"$scratch/new" limits "$scratch/new.ready" 4s >"$scratch/new.log" 2>&1 & newpid=$!
wait_ready "$scratch/new.ready" "$newpid" || { cat "$scratch/new.log"; exit 1; }
wait "$newpid" || { cat "$scratch/new.log"; exit 1; }; newpid=
kill -0 "$oldpid" || { cat "$scratch/old.log"; echo 'the previous build ended before the new one did: the two did not overlap' >&2; exit 1; }
wait "$oldpid" || { cat "$scratch/old.log"; exit 1; }; oldpid=
mixed_run_rewrote() {
  if grep -E -q 'envoy nats keeper restored the stream|retention not switched|retention durable differs|retention durable not created' "$@"; then
    cat "$@"
    echo 'a keeper rewrote the stream, or a retention step failed, during the mixed-build run' >&2
    exit 1
  fi
  cat "$@"
}
mixed_run_rewrote "$scratch/old.log" "$scratch/new.log"
rm -f -- "$scratch/old.ready" "$scratch/new.ready"
"$scratch/new" interest "$scratch/new.ready" 8s >"$scratch/new.log" 2>&1 & newpid=$!
wait_ready "$scratch/new.ready" "$newpid" || { cat "$scratch/new.log"; exit 1; }
"$scratch/old" interest "$scratch/old.ready" 4s >"$scratch/old.log" 2>&1 & oldpid=$!
wait_ready "$scratch/old.ready" "$oldpid" || { cat "$scratch/old.log"; exit 1; }
wait "$oldpid" || { cat "$scratch/old.log"; exit 1; }; oldpid=
kill -0 "$newpid" || { cat "$scratch/new.log"; echo 'the new build ended before the previous one did: the two did not overlap' >&2; exit 1; }
wait "$newpid" || { cat "$scratch/new.log"; exit 1; }; newpid=
mixed_run_rewrote "$scratch/old.log" "$scratch/new.log"
