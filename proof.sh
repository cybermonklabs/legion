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
H=TestTheKeepersBytesCover; R="TestTheListenersStopWaits|TestAPassHolds|$H|TestTheKeepersEnd|TestTheKeepersBytesHold"
echo '== vet'; go vet ./$L > $D/vet 2>&1 || { f < $D/vet; echo 'STOP: it does not build'; exit 1; }
echo '== the rows, 15 times'; go test -vet=off -count=15 -timeout 280s -run "$R" ./$L 2>&1 | f
echo '== what each kind holds'; go test -vet=off -count=1 -v -run $H ./$L 2>&1 | grep -E 'reports hold|^ok|FAIL' | f
echo '== the same with the race detector'; go test -race -vet=off -count=2 -timeout 280s -run "$R" ./$L 2>&1 | f
echo '== every report, wake, stop and delivery row'; go test -vet=off -count=1 -timeout 280s -run 'Report|Wake|Keeper|Monitor|Exception|Drop|Stop|Shutdown|Attempt|Refus|Deliver|Forward' ./$L 2>&1 | f
rm -r $D
