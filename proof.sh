set -u; mkdir -p "${TMPDIR:=/tmp}"; D=$(mktemp -d -p $TMPDIR); cd packages/envoy
f() { grep -avE '^go: |"level":|^[0-9]{4}/' | cut -c1-700 | head -${N:-20}; }
echo '== vet'; go vet ./cmd/listener 2>&1 | f; V=${PIPESTATUS[0]}; echo "vet $V"; [ $V = 0 ] || exit 1
R=TestFixedDurableCanBePreparedWhileTheOldNameIsBound
echo '== the operator step, 10 times'; go test -vet=off -count=10 -timeout 280s -run $R ./cmd/listener 2>&1 | f
echo '== with the race detector'; go test -race -vet=off -count=2 -timeout 280s -run $R ./cmd/listener 2>&1 | f
c() { echo "== control: $1"; python3 - "$D" "$PWD/cmd/listener/$2" "$3" "$4" <<'P'
import sys,json
d,p,a,b=sys.argv[1:]; s=open(p).read(); assert s.count(a)==1,(s.count(a),a); open(d+'/x.go','w').write(s.replace(a,b)); json.dump({"Replace":{p:d+'/x.go'}},open(d+'/o.json','w'))
P
GOFLAGS="-overlay=$D/o.json" go test -vet=off -count=1 -timeout 60s -run $R ./cmd/listener 2>&1 | N=8 f; }
c 'the listener leaves the prepared consumer as it is' durable.go '	applyListenerConsumerPolicy(&corrected, subjects)
' '	_ = subjects
'
c 'the step copies headers_only' listener_durable_names_test.go 'AckPolicy: natsgo.AckExplicitPolicy, ReplayPolicy: natsgo.ReplayInstantPolicy,' 'AckPolicy: natsgo.AckExplicitPolicy, ReplayPolicy: natsgo.ReplayInstantPolicy, HeadersOnly: old.Config.HeadersOnly,'
rm -r $D
