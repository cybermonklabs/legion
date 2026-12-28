#!/usr/bin/env bash
# run-n.sh: at the new head, in the pod: the store's sweep, reap and key tests with the tester's edge cases, the bus's key tests and its ten stream cases, the session reaper's; then three faults on the edge and key tests.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); C=$W/pa/n/packages/envoy; O=$W/n-out; mkdir -p $O; export DISPATCH_TEST_DATABASE_URL=${LEGION_TEST_PG_DSN:-}
names() { (cd $C/$1; shift; grep -hoE '^func Test\w+' "$@" | sed 's/func //' | sort -u | paste -sd'|'); }
t() { local n=$1 bin=$2 dir=$3 re=$4; (cd $C/$dir; timeout 300 $bin -test.v -test.parallel 4 -test.timeout 280s -test.run "^($re)\$" > $O/$n.txt 2>&1); echo "$n exit $? pass $(grep -cE '^--- PASS' $O/$n.txt) fail $(grep -cE '^--- FAIL' $O/$n.txt) skip $(grep -cE '^--- SKIP' $O/$n.txt) wanted $(tr '|' '\n' <<<"$re" | wc -l) $(grep -E '^--- FAIL' $O/$n.txt | awk '{print $3}' | tr '\n' ' ')"; }
STORE=$(names internal/store reaper_test.go reaper_context_test.go legacy_keys_test.go role_claim_sweep_test.go role_claim_sweep_bounds_test.go role_claim_sweep_ownership_test.go role_claim_sweep_unreadable_test.go heartbeat_reap_test.go role_claim_no_process_test.go read_test.go stopped_interest_test.go replicated_conflict_test.go callers_loss_recovery_test.go)
BUS=$(cd $C/internal/bus; grep -lE 'RefusesRead|RefusesWrite|LegacyKeys|RawOnlyKey|watchOverhead|getOverhead|putOverhead' *_test.go | tr '\n' ' '); KEYS=$(names internal/bus $BUS $(cd $C/internal/bus; ls kv*_test.go))
STREAM=$(python3 -c "import json;print('|'.join(json.load(open('$W/jobs/80176d9f/plan-rest.json'))['positive'][0]['roots']))")
SESS=$(names internal/session reaper_test.go reaper_forms_test.go reap_last_seen_test.go expiry_test.go change_test.go replicated_conflict_test.go callers_loss_recovery_test.go)
EDGE='TestZZAnEdgeSweepKeepsEachLiveClaimTheHubCouldWrite|TestZZALongKeyReadByDirectGetOnALongPrefixKeepsTheConnection'
date -u +%T
t edge $W/n-store.test internal/store "$EDGE"; t theirs-store $W/n-store.test internal/store TestAnEdgeReadsTheClaimOfTheLongestRoleASharedListenerWrites; t theirs-bus $W/n-bus.test internal/bus TestAnEdgesKeyBoundsAreThoseOfTheRequestsItSends
t stream $W/n-bus.test internal/bus "$STREAM"; t store $W/n-store.test internal/store "$STORE"; t keys $W/n-bus.test internal/bus "$KEYS"; t session $W/n-session.test internal/session "$SESS"
date -u +%T; cd $C; export GOWORK=off CGO_ENABLED=0 GOFLAGS=-p=3
for k in q1 q2 q3; do for p in store bus; do go test -c -overlay $W/overlay-$k.json -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -o $W/$k-$p.test ./internal/$p 2>&1 | grep -v downloading | head -5; done
 t $k-edge $W/$k-store.test internal/store "$EDGE"; t $k-theirs-store $W/$k-store.test internal/store "$STORE"; t $k-theirs-bus $W/$k-bus.test internal/bus "$KEYS"; done; date -u +%T
