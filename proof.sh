set -u; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; mkdir -p "${TMPDIR:=/tmp}"; D=$(mktemp -d -p $TMPDIR); cd packages/envoy; L=internal/bus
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
echo '== vet'; go vet ./$L ./cmd/listener ./internal/dispatch/delivery 2>&1 | f; V=${PIPESTATUS[0]}; echo "vet $V"; [ $V = 0 ] || exit 1
echo '== the reader rows, 10 times and 3 times with the race detector'; go test -vet=off -count=10 -timeout 280s -run TestAnAddressedReader ./$L 2>&1 | f; go test -race -vet=off -count=3 -timeout 280s -run TestAnAddressedReader ./$L 2>&1 | f
c() { echo "== $1"; GOFLAGS="-overlay=$2" go test -vet=off -count=1 -timeout 60s -run "$3" ./$L 2>&1 | f; }
c 'control: the domain is not compared' "$(ov dom $L/addressed.go ' && tokens[0] == domain' '')" TestAnAddressedReaderAnswersNo
c 'control: the longer form is not known' "$(ov long $L/addressed.go 'len(tokens) == 5' 'len(tokens) == 99')" TestAnAddressedReaderAnswersNo
c 'control: no bound on the length' "$(ov size $L/addressed.go ' || len(subject) > flowControlSubjectMax' '')" TestAnAddressedReaderAnswersNo
echo '== the listener durable and the push intakes'; go test -vet=off -count=1 -timeout 280s -run 'TestTheListenerDurableHandlesStoredHeaders' ./cmd/listener 2>&1 | f; go test -vet=off -count=1 -timeout 280s -run 'TestThePushIntakesHandleStoredHeaders' ./internal/dispatch/delivery 2>&1 | f
rm -r $D
