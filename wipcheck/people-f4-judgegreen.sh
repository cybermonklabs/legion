#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy vet -tags testhooks ./internal/cipher/natscallout ./internal/cipher/sessionpath ./internal/cipher/config ./internal/cipher/oauth ./cmd/cipherd
rc=$?
printf 'F4_JUDGE_VET_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestEveryMailPathIsJudgedByTheAppliedList|TestALoginThatDependsOnTheContactEndsWithIt|TestTheEndOfADependentLoginIsToldByTheHubsClock|TestAListThatChangedIsJudgedAgainInTheSameSignIn|TestAListThatKeepsChangingEndsWithTheTimeOfOneStore|TestDispatchAccessKeysReadOnlyConfiguredPublicKeys|TestDispatchAccessKeysRefuseOtherKeyFormsWithoutPrintingThem|TestDispatchAccessConfigurationRequiresTheSourceAndAuthService|TestEveryPersonConnectionCarriesItsOwnMemberKind|TestAnUnknownPersonKindStoresNothing|TestAPersonlessSessionHasNoMemberLabel|TestAMemberKindWithoutALabelKeyMakesNoConnectionLabels|TestFirstPathsCannotOutrunTheListThatJudgedThem|TestAListenerRenewsAStoredPathDespiteLostAuthority|TestTheRightOfATokenNamesWhomTheListKnows|TestAKindThatNobodyCanTellRefusesWithItsCause)$' ./internal/cipher/natscallout ./internal/cipher/config ./internal/cipher/sessionpath
rc=$?
printf 'F4_JUDGE_TEST_EXIT %d\n' "$rc"
exit "$rc"
