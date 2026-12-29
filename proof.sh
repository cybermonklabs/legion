set -u; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"
mkdir -p "${TMPDIR:=/tmp}"; D=$(mktemp -d -p $TMPDIR); cd packages/envoy; L=cmd/listener
f() { grep -avE '^go: |^=== |"level":|^[0-9]{4}/|^testdb|^storetest|^$|^	' | cut -c1-420 | head -${N:-24}; }
ov() { python3 - "$D" "$PWD" "$@" <<'P'
import sys,json
d,root,name,file,*pairs=sys.argv[1:]
s=open(root+'/'+file).read()
for a,b in zip(pairs[::2],pairs[1::2]):
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
open(d+'/'+name+'.go','w').write(s); json.dump({"Replace":{root+'/'+file:d+'/'+name+'.go'}},open(d+'/'+name+'.json','w')); print(d+'/'+name+'.json')
P
}
H=TestTheKeepersBytesCover; R="TestTheListenersStopWaits|TestTheReadyLoop|TestTheListenersStopSends|TestAPassHolds|$H|TestTheKeepersEnd|TestTheKeepersBytesHold"
echo '== vet'; go vet ./$L > $D/vet 2>&1 || { f < $D/vet; echo 'STOP: it does not build'; exit 1; }
echo '== the rows, 15 times'; go test -vet=off -count=15 -timeout 280s -run "$R" ./$L 2>&1 | f
echo '== what each kind holds'; go test -vet=off -count=1 -v -run $H ./$L 2>&1 | grep -E 'reports hold|^ok|FAIL' | f
echo '== the same with the race detector'; go test -race -vet=off -count=2 -timeout 280s -run "$R" ./$L 2>&1 | f
c() { echo "== control: $1"; O=$2; GOFLAGS="-overlay=$O" go test -vet=off -count=1 -timeout 90s -run "$3" ./$L 2>&1 | grep -avE '^	' | f; }
c 'the stop does not wait for a delivery' "$(ov join $L/kept_reports.go 'return k.raising.wait(ctx) && forwards' 'return forwards')" TestTheListenersStopWaits
c 'a delivery may begin after the stop' "$(ov admit $L/kept_reports.go '	k.raising.CloseAdmission()
' '')" 'TestTheListenersStopWaitsForADelivery|TestTheReadyLoop'
c 'the stop does not wait for a late forward' "$(ov fwd $L/kept_reports.go '&& forwards.wait(ctx) &&' '&&')" TestTheListenersStopWaits
c 'the ready loop goes on after the stop' "$(ov ready $L/wake.go 'for keeper.raising.TryAdd() {' 'for {' '			keeper.raising.Done()
' '')" TestTheReadyLoop
c 'a late report is not waited for' "$(ov late $L/kept_reports.go 'forwards.wait(ctx) && k.unsent.wait(ctx)' 'forwards.wait(ctx)')" TestTheListenersStopWaits
echo '== every report, wake, stop and delivery row'; go test -vet=off -count=1 -timeout 280s -run 'Report|Wake|Keeper|Monitor|Exception|Drop|Stop|Shutdown|Attempt|Refus|Deliver|Forward' ./$L 2>&1 | f
rm -r $D
