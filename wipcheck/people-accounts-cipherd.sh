#!/usr/bin/env bash
# people-accounts-cipherd.sh: every test of the login service's command, and the daemon test alone with its whole output.
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy || exit 1
go test -tags testhooks -count=1 -timeout 5m -v -run '^TestADaemonThatIsHeldToItsProjectsIsAdmitted$' ./cmd/cipherd > /tmp/daemon.log 2>&1; a=$?
grep -vE '^=== ' /tmp/daemon.log | cut -c1-600 | tail -n 60
go test -tags testhooks -count=1 -timeout 45m ./cmd/cipherd > /tmp/cipherd.log 2>&1; b=$?
grep -E '^(ok|FAIL|panic|--- FAIL| +--- FAIL)' /tmp/cipherd.log | cut -c1-220
[ $b = 0 ] || { echo FULL-BEGIN; gzip -9c /tmp/cipherd.log | base64 -w 180; echo FULL-END; }
echo "daemon test $a, cipherd $b"
exit $((a + b))
