#!/bin/bash
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r5018ff4c-extra
RE='^(TestTesterAttackAnInterestDeleteDuringAHeldFirstRegistrationLandsNoDeletedTopic|TestTesterAttackAnUnsubscribeDuringAHeldChangedRegistrationFencesItsWrite)$'
for c in 5018ff4c 691a4c3c; do
  D=$S/t-$c/packages/envoy; cp $S/tester_held_admin_refresh_attack_test.go $D/cmd/listener/
  echo "command: cd $D && go test -race -count=1 -v -timeout 15m -run '$RE' ./cmd/listener" > $R/held2-$c.log
  (cd $D && go test -race -count=1 -v -timeout 15m -run "$RE" ./cmd/listener) >> $R/held2-$c.log 2>&1; echo "held2-$c exit=$?" >> $R/extra.txt
done
