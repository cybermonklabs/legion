#!/usr/bin/env bash
# Run the previous and current owning bus clients against one test hub. RT_SECOND_ROOT is the
# previous checkout and LEGION_TEST_NATS_URL is the test hub supplied by legion-remote-test.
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
"$scratch/old" limits "$scratch/old.ready" >"$scratch/old.log" 2>&1 & oldpid=$!
wait_ready "$scratch/old.ready" "$oldpid" || { cat "$scratch/old.log"; exit 1; }
"$scratch/new" limits "$scratch/new.ready" >"$scratch/new.log" 2>&1 & newpid=$!
wait_ready "$scratch/new.ready" "$newpid" || { cat "$scratch/new.log"; exit 1; }
kill -0 "$oldpid" || { echo 'old build stopped before the new build started' >&2; exit 1; }
wait "$oldpid" || { cat "$scratch/old.log"; exit 1; }; oldpid=
wait "$newpid" || { cat "$scratch/new.log"; exit 1; }; newpid=
if grep -q 'envoy nats keeper restored the stream' "$scratch/old.log" "$scratch/new.log"; then
  cat "$scratch/old.log" "$scratch/new.log"
  echo 'a keeper rewrote the stream during the mixed-build run' >&2
  exit 1
fi
cat "$scratch/old.log" "$scratch/new.log"
"$scratch/new" interest "$scratch/interest.ready"
