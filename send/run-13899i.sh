#!/bin/bash
# run-13899i.sh: #13899 at b7a7386f, the reviewer's scan-fallback order
# (TestTesterAttack13899TheScanFallbackJudgesALaneTheFirstReadMissed) at the head, at 64c3e1af, on
# main 00940de7, and at the head with the scan's judged roles not added to the weighed roles (an
# overlay of role_release.go: the mutant control); the PR's new row at the head and at 64c3e1af (its
# negative control); the reviewer's folded-twin order (PUB.lead superseded, PRIV.lead released) with
# the scan rows. Logs in send/r13899-i/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=b7a7386f96c4bf26c01001d19c248e9b95e16534; R=$S/r13899-i; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
H=$S/t-b7a7386f/packages/envoy; P=$S/t-64c3e1af/packages/envoy; M=$S/t-00940de7/packages/envoy
run() {
  local label=$1 dir=$2 pkg=$3 re=$4; shift 4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 15m $* -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m "$@" -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for x in $H $P $M; do cp $S/tester_13899_attack_test.go $x/internal/store/; done
SCAN='^(TestTesterAttack13899TheScanFallbackJudgesALaneTheFirstReadMissed|TestTesterAttack13899TheReleasedTwinOfASupersededLaneLeavesItStanding|TestTesterAttack13899AnUnweighedLaneWhereTheFirstReadHoldsNoSupersededLane)$'
run scan-head $H ./internal/store "$SCAN"
run scan-64c3 $P ./internal/store "$SCAN"
run scan-main $M ./internal/store "$SCAN"
mkdir -p $R/mut; python3 - $H/internal/store/role_release.go $R/mut/role_release.go <<'PY'
import sys
s=open(sys.argv[1]).read(); o='\t\tweighed = append(weighed, judged...)\n'
assert s.count(o)==1; s=s.replace(o,'\t\t_ = judged\n'); open(sys.argv[2],'w').write(s)
PY
printf '{"Replace":{"%s":"%s"}}\n' "$H/internal/store/role_release.go" "$R/mut/role_release.go" > $R/mut/overlay.json
diff $H/internal/store/role_release.go $R/mut/role_release.go > $R/mut/diff.txt
run scan-mut $H ./internal/store "$SCAN" -overlay=$R/mut/overlay.json
NEW='^TestADeregistrationKeepsTheLaneOfARoleItsReleaseNeverWeighed$'
run prnew-head $H ./internal/store "$NEW"
cp $P/internal/store/role_release_interest_test.go $R/role_release_interest_test.go.64c3
git -C $REPO show $N:packages/envoy/internal/store/role_release_interest_test.go > $P/internal/store/role_release_interest_test.go
run prnew-64c3 $P ./internal/store "$NEW"
cp $R/role_release_interest_test.go.64c3 $P/internal/store/role_release_interest_test.go
echo "ended $(date -u +%T)" >> $R/results.txt
