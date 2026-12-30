#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"; cd packages/daemon
for a in "./internal/daemon ./internal/intake ./internal/admit ./internal/natsauth ./internal/record" "-tags e2e ./internal/daemon"; do echo "== vet $a"; go vet $a 2>&1 | grep -vE '^#|downloading' | cut -c1-240 | head -30; echo "exit ${PIPESTATUS[0]}"; done
echo "== tests"; go test -vet=off -count=1 -timeout 1200s ./internal/intake 2>&1 | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300 | head -40
go test -vet=off -count=1 -timeout 1200s ./internal/daemon -run '^(TestNoDaemonHearsAReportOfAFailedRoleMessage|TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect|TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken|TestHeldWork.*|TestADispatchReader.*|TestAStoredNotice.*)$' 2>&1 | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300 | head -40
echo "== end"
