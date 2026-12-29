set -u; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; mkdir -p "${TMPDIR:=/tmp}"; D=$(mktemp -d -p $TMPDIR); cd packages/envoy; L=cmd/listener
f() { grep -avE '^go: |^=== |"level":|^[0-9]{4}/|^testdb|^storetest' | cut -c1-420 | head -${N:-24}; }
ov() { python3 - "$D" "$PWD" "$@" <<'P'
import sys,json
d,root,name,file,*pairs=sys.argv[1:]
s=open(root+'/'+file).read()
for a,b in zip(pairs[::2],pairs[1::2]):
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
open(d+'/'+name+'.go','w').write(s); json.dump({"Replace":{root+'/'+file:d+'/'+name+'.go'}},open(d+'/'+name+'.json','w')); print(d+'/'+name+'.json')
P
}
echo '== vet'; go vet ./$L 2>&1 | f; V=${PIPESTATUS[0]}; echo "vet $V"; [ $V = 0 ] || exit 1
R='TestTheListenersStop|TestTheReadyLoop|TestTheKeepersEnd'
echo '== the stop rows, 15 times'; go test -vet=off -count=15 -timeout 280s -run "$R" ./$L 2>&1 | f
echo '== the same with the race detector'; go test -race -vet=off -count=3 -timeout 280s -run "$R" ./$L 2>&1 | f
c() { echo "== control: $1"; GOFLAGS="-overlay=$2" go test -vet=off -count=1 -timeout 60s -run "$3" ./$L 2>&1 | f; }
c 'the last wait has the time limit of the steps before the drain' "$(ov old $L/main.go 'parts.reports.await(clientCtx,' 'parts.reports.await(shutdownCtx,' '	defer endClient()' '	defer endClient(); _ = clientCtx')" TestTheListenersStopWaitsForADelivery
c 'the last wait has no time limit' "$(ov none $L/main.go 'parts.reports.await(clientCtx,' 'parts.reports.await(context.Background(),' '	defer endClient()' '	defer endClient(); _ = clientCtx')" TestTheListenersStopWaitsForADelivery
echo '== every report, wake, stop and delivery row'; go test -vet=off -count=1 -timeout 280s -run 'Report|Wake|Keeper|Monitor|Exception|Drop|Stop|Shutdown|Attempt|Refus|Deliver|Forward' ./$L 2>&1 | f
rm -r $D
