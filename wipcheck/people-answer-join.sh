#!/usr/bin/env bash
# people-answer-join.sh: the change on the head of #16813: vet, the packages at the sign-in, the stop, and the apply check over all planted faults
cd packages/envoy || exit 1
bad=0
for tags in none testhooks; do
  if [ "$tags" = none ]; then f=(); else f=(-tags "$tags"); fi
  go vet "${f[@]}" ./internal/cipher/{projectaccess,natscallout,oauth,hold,api,enroll,requests,proxy}/ ./cmd/cipherd/
  rc=$?; echo "JOIN_VET_${tags}_EXIT $rc"; [ "$rc" = 0 ] || bad=1
done
go test -tags testhooks -count=1 -timeout 20m ./internal/cipher/projectaccess/... ./internal/cipher/natscallout/ ./internal/cipher/oauth/ ./internal/cipher/hold/
rc=$?; echo "JOIN_PACKAGES_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=20 -timeout 20m -run '^(TestASignInAtTheHubIsAnsweredFromTheKeptKindWhicheverItIs|TestAnAnswerNoWriteKeptStandsOverTheKeptOneAtTheHub)$' -v ./internal/cipher/projectaccess/ | grep -E '^(--- |ok|FAIL|PASS)' | sort | uniq -c
go test -tags testhooks -count=1 -timeout 10m -run '^(TestStop|TestTheEdgeDrains|TestARowFromBeforeTheIssuerColumnKeepsItsFirstIssuer$)' ./cmd/cipherd/
rc=$?; echo "JOIN_STOP_EXIT $rc"; [ "$rc" = 0 ] || bad=1
bash scripts/airlock-mutants.sh --apply-only | grep -vE '^APPLIES'
rc=${PIPESTATUS[0]}; echo "JOIN_APPLY_EXIT $rc"
exit $bad
