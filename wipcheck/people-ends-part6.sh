#!/usr/bin/env bash
# people-ends-part6.sh: the refusal reference's diff, vet of the changed packages, their whole tests, and the live tests of an end
set -uo pipefail
T=packages/envoy/cmd/cipher-refgen/testdata/refusals.json N=$(mktemp)
go -C packages/envoy run ./cmd/cipher-refgen --refusals ../.. > "$N"; echo "REFUSALS_EXIT $?"
echo REFUSALS_BEGIN; diff -u "$T" "$N"; echo REFUSALS_END; [ -s "$N" ] && cp "$N" "$T"
P='./internal/cipher/api ./internal/cipher/oauth ./internal/cipher/requests ./cmd/cipher-refgen'
bash wipcheck/people-ends-try.sh "$P ./cmd/cipherd" "$P"; a=$?
bash wipcheck/people-ends-try.sh ./cmd/cipher-refgen ./cmd/cipherd 'TestTheEndRouteAcrossTwoDatabases|TestStoredEndsAcrossCopiesAndRestores|TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut'; b=$?
echo "PART6 packages $a live $b"; exit $((a|b))
