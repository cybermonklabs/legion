#!/bin/bash
# run-13899b.sh: #13899 follow-up at d54e7a9d and main 00940de7: the lag test with the X-in-the-row,
# Y-after-the-first-read row; the three chunk tests that call removeInterestTopics directly; the old-form
# role test with its contracts fixture in place. Logs in send/r13899-b/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r13899-b; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=d54e7a9d808cedd6a0bbea98958a8fcc7a1a92c9; M=00940de753
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
H=$S/t-${N:0:8}/packages/envoy; P=$S/t-${M:0:8}/packages/envoy
mkdir -p $S/t-${N:0:8}/packages/contracts/fixtures
git -C $REPO show $N:packages/contracts/fixtures/subject-project.json > $S/t-${N:0:8}/packages/contracts/fixtures/subject-project.json
cp $S/tester_13899_attack_test.go $H/internal/store/; cp $S/tester_13899_attack_test.go $P/internal/store/
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 15m -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
run lag-head $H ./internal/store '^TestTesterAttack13899ALaggingCopy'
run lag-main $P ./internal/store '^TestTesterAttack13899ALaggingCopy'
run direct-head $H ./internal/store '^(TestARewriteThatShrinksOrGrowsARecordLeavesNoStaleChunk|TestAReaderDuringRewritesGetsOneWholeRecord|TestTheChunkCopysFenceStaysBoundedAcrossRewrites|TestEachOldFormRoleIsReadAsItsNameAndCounted)$'
echo "ended $(date -u +%T)" >> $R/results.txt
