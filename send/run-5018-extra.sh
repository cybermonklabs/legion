#!/bin/bash
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r5018ff4c-extra; mkdir -p $R
LRE='^(TestTesterAttackAnInterestDeleteDuringAHeldFirstRegistrationLandsNoDeletedTopic|TestTesterAttackAnUnsubscribeDuringAHeldChangedRegistrationFencesItsWrite|TestTesterAttackAnInterestChangeRewritesADamagedChunkedRecordFromTheEntry|TestTesterAttackADeletedChunkOfACachedRecordEndsItsCount)$'
for c in 5018ff4c 691a4c3c; do
  D=$S/t-$c/packages/envoy
  cp $S/tester_held_admin_refresh_attack_test.go $S/tester_chunk_count_attack_test.go $D/cmd/listener/
  echo "command: cd $D && go test -race -count=1 -v -timeout 15m -run '$LRE' ./cmd/listener" > $R/new-$c.log
  (cd $D && go test -race -count=1 -v -timeout 15m -run "$LRE" ./cmd/listener) >> $R/new-$c.log 2>&1; echo "new-$c exit=$?" >> $R/extra.txt
  cp $S/tester_damaged_key_attack_test.go $D/internal/session/
  echo "command: cd $D && go test -race -count=1 -v -run '^TestTesterObserveAnInterestWriteOverADamagedKeyedRecord$' ./internal/session" > $R/key-$c.log
  (cd $D && go test -race -count=1 -v -timeout 10m -run '^TestTesterObserveAnInterestWriteOverADamagedKeyedRecord$' ./internal/session) >> $R/key-$c.log 2>&1; echo "key-$c exit=$?" >> $R/extra.txt
  rm -f $D/internal/session/tester_damaged_key_attack_test.go
done
D=$S/t-main-a1e28d8b/packages/envoy
cp $S/main-only/tester_damaged_key_attack_main_test.go $D/internal/session/
echo "command: cd $D && go test -race -count=1 -v -run '^TestTesterObserveAnInterestWriteOverADamagedKeyedRecord$' ./internal/session" > $R/key-main.log
(cd $D && go test -race -count=1 -v -timeout 10m -run '^TestTesterObserveAnInterestWriteOverADamagedKeyedRecord$' ./internal/session) >> $R/key-main.log 2>&1; echo "key-main exit=$?" >> $R/extra.txt
rm -f $D/internal/session/tester_damaged_key_attack_main_test.go
echo ended >> $R/extra.txt
