#!/usr/bin/env bash
# people-lost-window.sh BASE TIMES: the window tests of cmd/dispatch on this tree and on BASE, in turn, TIMES each in one pod; for each run its result, how often the test server saw the unexpected read of the pull, and of the first failure of each state what the wait last read
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
base=$1 times=$2; keep=$(mktemp -d); here=$PWD
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q origin "$base" || exit 2
git worktree add -q --detach "$keep/main" "$base" || exit 2
for state in here main; do
  tree=$here; [ $state = here ] || tree=$keep/main
  (cd "$tree/packages/envoy" && timeout 120 go mod download; go test -tags testhooks -c -o "$keep/$state.test" ./cmd/dispatch) || exit 1
done
for turn in $(seq "$times"); do
  for state in here main; do
    tree=$here; [ $state = here ] || tree=$keep/main
    out=$keep/$state-$turn; began=$SECONDS
    (cd "$tree/packages/envoy/cmd/dispatch" && "$keep/$state.test" -test.v -test.run '^TestWindow' -test.timeout 4m) > "$out" 2>&1; rc=$?
    echo "=== turn $turn $state rc=$rc $((SECONDS - began))s: $(grep -c 'unexpected GitHub request GET /repos/acme/window/pulls/7' "$out") unexpected reads; $(grep -aE '^ *--- FAIL' "$out" | tr -s ' ' | tr '\n' ' ' | cut -c1-300)"
    if [ $rc != 0 ] && [ ! -e "$keep/$state.shown" ]; then
      touch "$keep/$state.shown"
      grep -aE 'gave up waiting|pulls/7|read the pull|parent|code owner|unexpected' "$out" | cut -c1-1500 | head -25
    fi
  done
done
