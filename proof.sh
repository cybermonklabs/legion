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
R='TestTheListenersStop|TestListenerReady|TestTheListenersEnd|TestTheKeepers|TestEachReportEnds|TestAReportOfAnEnded|TestAReportNATSRefuses|TestADropClears'
echo '== each report ends once, 40 times, and 10 times with the race detector'; go test -vet=off -count=40 -timeout 280s -run TestEachReportEndsOnce ./$L 2>&1 | f; go test -race -vet=off -count=10 -timeout 280s -run TestEachReportEndsOnce ./$L 2>&1 | f
c() { echo "== $1"; GOFLAGS="-overlay=$2" go test -vet=off -count=${4:-1} -timeout 60s -run "$3" ./$L 2>&1 | f; }
K=$L/kept_reports.go
c 'control: a report is counted a millisecond after the lock' "$(ov count $K '	k.dropped.Inc([2]string{"kind", report.kind}, [2]string{"cause", cause})
	level' '	go func() { time.Sleep(time.Millisecond); k.dropped.Inc([2]string{"kind", report.kind}, [2]string{"cause", cause}) }()
	level')" TestEachReportEndsOnce 5
rm -r $D
