#!/usr/bin/env bash
# people-lostsix-timer.sh BASE: the moved own test with its fault on this change, then the test of each access read's timer on this change and on its base in one pod, twice each, in turn
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
own=$(git rev-parse HEAD); base=$1; git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$base" || exit 9
bash wipcheck/people-lostsix-moved.sh
side() {
  git checkout -q -f --detach "$2" || { echo "SIDE $1 no checkout"; exit 9; }; echo "SIDE $1 $(git rev-parse 'HEAD^{tree}') $(date -u +%T)"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run '^TestEachAccessReadOfARequestIsOnItsOpenTimer$' ./internal/dispatch/api/tests/access 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- |auth_gates_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+: ' | grep -av 'cloned from' | cut -c1-420 | head -40; echo "SIDE $1 EXIT ${PIPESTATUS[0]} $(date -u +%T)"
}
side change "$own"; side base "$base"; side change "$own"; side base "$base"
