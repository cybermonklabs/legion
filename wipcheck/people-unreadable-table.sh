#!/usr/bin/env bash
# people-unreadable-table.sh: vet of oauthstore, the test on a table that cannot be read once and four times, and its fault
set -uo pipefail
bad=0
report() { printf 'UNREAD_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
go -C packages/envoy vet ./internal/cipher/oauthstore/; report VET_none $?
go -C packages/envoy vet -tags testhooks ./internal/cipher/oauthstore/; report VET_testhooks $?
go -C packages/envoy test -count=1 -v -run '^TestATableOfARightThatCannotBeReadIsNotAbsent$' ./internal/cipher/oauthstore/; report FIRST $?
go -C packages/envoy test -count=4 -run '^TestATableOfARightThatCannotBeReadIsNotAbsent$' ./internal/cipher/oauthstore/; report FOUR $?
bash wipcheck/people-restore-why.sh service-end-restored-skips-a-table-that-it-cannot-read; report FAULT $?
printf 'UNREAD_EXIT %d\n' "$bad"; exit "$bad"
