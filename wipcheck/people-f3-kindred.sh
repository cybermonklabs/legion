#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestEachConnectionCarriesItsOwnMemberKind|TestUnknownListUsesCurrentMemberAndProjectRights|TestALostContactAndAFirstListReachTheOldPathByThePersonAlone|TestAPersonLabelIsRecognisedWithoutItsIdentity)$' ./internal/login/people ./internal/cipher/natscallout
rc=$?
printf 'F3_KIND_POLICY_RED_EXIT %d\n' "$rc"
exit "$rc"
