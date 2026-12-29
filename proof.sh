set -u; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; mkdir -p "${TMPDIR:=/tmp}"; D=$(mktemp -d -p $TMPDIR); cd packages/daemon; L=internal/intake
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
R='TestAStoppedReader|TestAConsumerDeletedDuringItsOwn|TestARestartOfTheServerEnds|TestAReaderStoppedWhile|TestADeletedConsumerEnds|TestAReaderOfAClosed|TestALookupWithNo|TestTheIntakeLeaves|TestAForeignSequence'
echo '== the reader rows, 5 times and 2 times with the race detector'; go test -vet=off -count=5 -timeout 280s -run "$R" ./$L 2>&1 | f; go test -race -vet=off -count=2 -timeout 280s -run "$R" ./$L 2>&1 | f
echo '== control: the channel is taken after the stop, as before, 5 times'
O=$(ov late $L/consume.go '				<-closed
				return' '				<-consuming.Closed()
				return'); GOFLAGS="-overlay=$O" go test -vet=off -count=5 -timeout 60s -run TestAStoppedReaderWaits ./$L 2>&1 | f
cd ../envoy
echo '== vet envoy'; go vet ./cipheraddr ./internal/cipherclient ./cmd/cipher ./testnatscallout ./cmd/intake-receiver 2>&1 | f; echo "vet ${PIPESTATUS[0]}"
echo '== the credentials rows and the packages'; go test -vet=off -count=1 -timeout 280s ./cipheraddr ./internal/cipherclient 2>&1 | f; go test -vet=off -count=1 -timeout 280s -run 'Localhost|Loopback|Broker|Credential|TwoCuts|Reconnect' ./cmd/cipher ./cmd/intake-receiver 2>&1 | f; (cd ../daemon && go test -vet=off -count=1 -timeout 280s ./internal/natsauth 2>&1 | f)
echo '== control: the path of any key is printed'
O=$(ov keys internal/cipherclient/detect.go '	return otherCredentialField
}' '	return "its " + field
}'); GOFLAGS="-overlay=$O" go test -vet=off -count=1 -timeout 60s -run TestACredentialsFileHoldsNoAddress ./internal/cipherclient 2>&1 | f
rm -r $D
