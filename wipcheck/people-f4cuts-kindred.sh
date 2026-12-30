#!/usr/bin/env bash
# people-f4cuts-kindred.sh: the kind that the list judges, in Check, on the label and in the held list
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -timeout 5m -run '^(TestEffectiveRightsMatchTheSourceRule)$' ./internal/login/people/rights
printf 'KIND_RIGHTS_EXIT %d\n' "$?"
go -C packages/envoy test -tags testhooks -count=1 -timeout 5m -run '^(TestALoginIsRecordedWithTheKindByWhichItWasLetIn|TestEveryMailPathIsJudgedByTheAppliedList)$' ./internal/cipher/natscallout 2>&1 | grep -E '^ *--- |access_test.go|Messages|expected|actual|Error:|^ok|^FAIL|Received' | cut -c1-260
printf 'KIND_CALLOUT_EXIT %d\n' "${PIPESTATUS[0]}"
exit 0
