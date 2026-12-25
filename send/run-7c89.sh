#!/bin/bash
# run-7c89.sh: #12513 at 7c891f37 against c9e37145 (run-12513-next.sh: every tester attack, the
# earlier and changed rows, the bus rows), then the main-adapted store rows on main 9a9789d8.
set -u
S=/legion/scratch/tmp/infra9352-tester/send
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
bash $S/run-12513-next.sh 7c891f37c4308cc6ee08fdc395dc797a77badb3b c9e37145a597fc6f4617bc6a03ade553a1c636a8 e92bdeeb8a4a7305e547234f4a2423f98b10b34c
R=$S/r7c891f37
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2
M=$S/t-main-9a9789d8
[ -d "$M/packages/envoy" ] || { mkdir -p "$M"; git -C "$REPO" archive 9a9789d87c packages/envoy go.work go.work.sum packages/daemon tools | tar -x -C "$M"; }
cp $S/main-only/tester_damaged_key_attack_main_test.go $S/main-only/tester_departure2_main_test.go $S/main-only/tester_two_removals_main_test.go $M/packages/envoy/internal/session/
(cd $M/packages/envoy && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run '^(TestTesterObserveAnInterestWriteOverADamagedKeyedRecord|TestTesterObserveAnInterestChangeWithNoRowOverAnEmptyRecordBeforeAHeldRegistration|TestTesterAttackTwoRemovalsDoNotLetAHeldRegistrationRestoreADeletedTopic)$' ./internal/session) > $R/session-main.log 2>&1
echo "session-main exit=$? $(date -u +%T)" >> $R/results.txt
echo "run-7c89 ended $(date -u +%T)" >> $R/results.txt
