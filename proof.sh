#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
MAIN=2a3f8fc0893ceea8555c0f2df62631bfb787d92f
for a in "./..." "-tags e2e ./internal/daemon ./internal/intake"; do echo "== vet $a"; (cd packages/daemon && go vet $a 2>&1) | grep -vE '^#|downloading' | cut -c1-240 | head -30; echo "exit ${PIPESTATUS[0]}"; done
r() { (cd "$1/packages/daemon" && go test -vet=off -count=1 -timeout 1500s $2 2>&1) | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300; }
echo "== H1 intake"; r . ./internal/intake | head -30
echo "== H1 admit"; r . ./internal/admit
W=$(mktemp -d); git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $MAIN && mkdir -p $W/main && git archive $MAIN | tar -x -C $W/main || echo "no main tree"
echo "== main admit"; r $W/main ./internal/admit
echo "== H1 daemon"; (cd packages/daemon && go test -vet=off -count=1 -timeout 1200s ./internal/daemon -run '^(TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect|TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken|TestADispatch.*|TestAStoredNotice.*|TestAReconcile.*|TestThePoll.*|TestPollHold.*|TestTheReconcile.*|TestALevelRead.*)$' 2>&1) | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300 | head -40
echo "== end"
