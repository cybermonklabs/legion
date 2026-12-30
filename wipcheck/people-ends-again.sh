#!/usr/bin/env bash
# people-ends-again.sh: vets, whole tests of oauth and api, the live tests of an end, and the sign-in row with the subject's statement taken out
set -uo pipefail
P='./internal/cipher/oauth ./internal/cipher/api ./cmd/cipherd'
go -C packages/envoy vet $P; echo "AGAIN_VET_none $?"; go -C packages/envoy vet -tags testhooks $P; echo "AGAIN_VET_testhooks $?"
bash wipcheck/people-ends-try.sh ./internal/cipher/oauth './internal/cipher/oauth ./internal/cipher/api'; echo "AGAIN_WHOLE $?"
bash wipcheck/people-ends-try.sh ./internal/cipher/oauth ./cmd/cipherd 'TestTheEndRouteAcrossTwoDatabases|TestStoredEndsAcrossCopiesAndRestores|TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut'; echo "AGAIN_LIVE $?"
git apply packages/envoy/internal/cipher/oauth/testdata/mutants/service-end-trade-states-no-subject.patch && bash wipcheck/people-ends-try.sh ./internal/cipher/oauth ./internal/cipher/api 'TestTheOpenAnswerOfATradeAndOfAPaneCallClosesWithItsOrigins/a_persons_sign_in'; echo "AGAIN_ACTOR_ALONE $?"
