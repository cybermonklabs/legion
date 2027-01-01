#!/usr/bin/env bash
# people-ln9-rest.sh BASE TEST: one test of api/tests/rest at this head, then at BASE (main), each twice, with what it says
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
run() { echo "== $2 $(git -C "$1" rev-parse 'HEAD^{tree}')"; go -C "$1/packages/envoy" test -tags testhooks -count=2 -timeout 15m -v -run "$test" ./internal/dispatch/api/tests/rest >/tmp/rest.out 2>&1; echo "REST_$2_EXIT $?"; grep -aE '^ *--- |^(ok|FAIL|panic|#)|\.go:[0-9]+:' /tmp/rest.out | grep -v 'cloned from' | cut -c1-900 | head -40; }
test=$2; run . HEAD
git fetch -q --no-tags --depth 1 origin "$1"; git worktree add -q --detach /tmp/base "$1" && run /tmp/base MAIN
