#!/usr/bin/env bash
# people-final-lostcallers.sh: the listener's tests that read a token's named, kept and refused projects, and the packages that take the caller
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
bad=0
run() { p=$1 k=$2; shift 2; go test -tags testhooks -count=1 -timeout 25m -v -run "$k" "$@" "$p" 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- FAIL|\.go:[0-9]+:' | grep -av 'cloned from' | cut -c1-600 | head -300; rc=${PIPESTATUS[0]}; echo "=== $p rc=$rc"; [ "$rc" = 0 ] || bad=1; }
run ./cmd/listener 'AnOpenSocketCloses|HandoverGate|MailAuthorization|OldMail|LostProject|LosesItsProject|RefusedProject|PrivateFrame|TokenProjects|Principal'
run ./internal/session 'Project|Principal'
run ./internal/dispatch/accesslog .
run ./internal/auditreader/audithub .
run ./ciphertoken/... .
exit $bad
