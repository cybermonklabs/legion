#!/usr/bin/env bash
# people-losscipher-frozenproof.sh: the tests that expect a refusal, with a slow client, without the repair, with a dead server, and with a login that times out
set -uo pipefail; export GOMAXPROCS=12
one() {
  local name=$1 run=$2; shift 2
  env "$@" go -C packages/envoy test -tags testhooks -count=1 -v -timeout 420s -run "$run" ./cmd/cipherd/ >/tmp/one.log 2>&1; echo "PROOF $name EXIT $?"
  echo "PROOF $name failed writes $(grep -ac SCRATCH_FAILED_WRITE /tmp/one.log)"
  grep -aE '^ *--- |^(ok|FAIL|panic)|ended with|timed out waiting|gave up waiting|undefined|\.go:[0-9]+:[0-9]+:' /tmp/one.log | grep -av 'SCRATCH_FAILED' | cut -c1-330 | sort -u | head -50
}
all='^(TestFrozenListChangeUsesExpiryWithoutAFalseProof|TestPresentOrRenewedFirstListBlocksAReplacement|TestRestartedProgramChangesListAfterAbsentLook|TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut)$'
one slow-repaired "$all" SCRATCH_SLOW=1
one dead-server-repaired '^TestFrozenListChangeUsesExpiryWithoutAFalseProof$' SCRATCH_AWAY=1
one timed-out-repaired '^TestScratch' SCRATCH_NONE=1
git apply -R zz_repair.patch; echo "PROOF reverse $?"
one slow-unrepaired "$all" SCRATCH_SLOW=1
one timed-out-unrepaired '^TestScratchATimedOutServiceIsRed$' SCRATCH_NONE=1
