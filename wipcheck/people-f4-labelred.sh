#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestEveryPersonConnectionCarriesItsOwnMemberKind|TestAnUnknownPersonKindStoresNothing|TestAPersonlessSessionHasNoMemberLabel)$' ./internal/cipher/natscallout
rc=$?
printf 'F4_LABEL_RED_EXIT %d\n' "$rc"
exit "$rc"
