#!/usr/bin/env bash
# people-lostissued-red.sh: the two callers that lost a project, before the rule reads what their token was issued for
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestAnAnswerGoesToTheCredentialThatAskedForIt$' ./internal/dispatch/api/tests/going 2>&1 | grep -aE '^ *--- |_test\.go:[0-9]+: |^(ok|FAIL|panic|#)|\.go:[0-9]+:[0-9]+: ' | grep -av 'cloned from' | cut -c1-900 | head -60; rc=${PIPESTATUS[0]}
echo "ISSUED_WITHOUT_THE_REPAIR_EXIT $rc"; for tag in none testhooks; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./... 2>&1 | tail -30; echo "JOIN_VET_${tag}_EXIT ${PIPESTATUS[0]}"; done
[ "$rc" = 1 ]
