#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -run '^(TestEveryMailPathIsJudgedByTheAppliedList|TestALoginThatDependsOnTheContactEndsWithIt|TestTheEndOfADependentLoginIsToldByTheHubsClock|TestAListThatChangedIsJudgedAgainInTheSameSignIn|TestAListThatKeepsChangingEndsWithTheTimeOfOneStore|TestDispatchAccessKeysReadOnlyConfiguredPublicKeys|TestDispatchAccessKeysRefuseOtherKeyFormsWithoutPrintingThem|TestDispatchAccessConfigurationRequiresTheSourceAndAuthService)$' ./internal/cipher/natscallout ./internal/cipher/config
rc=$?
printf 'F4_JUDGE_RED_EXIT %d\n' "$rc"
exit "$rc"
