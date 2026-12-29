#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; W=$(mktemp -d -p "$TMPDIR"); trap 'kill $(jobs -p) 2>/dev/null' EXIT; cd packages/daemon
go build -o "$W/nats-server" github.com/nats-io/nats-server/v2 || exit 2
u= m=; for i in $(seq 0 7); do "$W/nats-server" -a 127.0.0.1 -p $((24000+i)) -m $((26000+i)) -js -sd "$W/js/$i" > "$W/nats-$i.log" 2>&1 & u=$u,nats://127.0.0.1:$((24000+i)); m=$m,http://127.0.0.1:$((26000+i)); done
for i in $(seq 0 7); do for t in $(seq 60); do curl -sf -o /dev/null "http://127.0.0.1:$((26000+i))/healthz" && break; sleep 0.5; done; done
export LEGION_TEST_NATS_URLS=${u#,} LEGION_TEST_NATS_MONITOR_URLS=${m#,} DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
f() { tr -d '\026' | grep -aE '^(ok|FAIL|PASS|panic)|^\s*--- FAIL|^\s+\S+_test\.go:[0-9]+: |^# |^vet:|\.go:[0-9]+:[0-9]+: ' | grep -vE 'level=|answered /healthz|.s log|sqlcheck|testnats: waiting|storetest|testdb' | cut -c1-360 | head -${N:-40}; }
ov() { python3 - "$W" "$PWD" "$@" <<'P'
import sys,json
d,root,name,file,*pairs=sys.argv[1:]
s=open(root+'/'+file).read()
for a,b in zip(pairs[::2],pairs[1::2]):
    assert s.count(a)==1,(name,s.count(a),a); s=s.replace(a,b)
open(d+'/'+name+'.go','w').write(s); json.dump({"Replace":{root+'/'+file:d+'/'+name+'.go'}},open(d+'/'+name+'.json','w')); print(d+'/'+name+'.json')
P
}
echo '== vet'; go vet ./internal/intake ./internal/admit ./internal/workflow ./internal/blockers ./internal/daemon 2>&1 | f; V=${PIPESTATUS[0]}; echo "vet $V"; [ $V = 0 ] || exit 1
NI='TestOnlyAChangeOfTheRankProjects|TestADispatchReader|TestWorkHeldBehind|TestATargetOfAnEarlier|TestAReadThatSees|TestAMessageTheDispatch|TestAnOpenEventOnNone|TestDispatchPosition|TestSharedDispatchReads'
ND='TestAFailedChangeOfTheRank|TestDeliveryRank|TestADeliveryRank|TestADispatchWithNoDeliveryRank|TestAHoldIsReleasedWhile|TestAHoldBehindAnEarlier|TestAListingHeldWhile|TestADispatchReaderMade|TestPollHoldRelease'
echo '== the rows, 3 times'; for p in "intake $NI" "daemon $ND"; do set -- $p; go test ./internal/$1 -vet=off -count=3 -timeout 400s -run "$2" 2>&1 | f; done
echo '== the same with the race detector, once'; for p in "intake $NI" "daemon $ND"; do set -- $p; go test -race ./internal/$1 -vet=off -count=1 -timeout 500s -run "$2" 2>&1 | f; done
c() { echo "== control: $1"; shift; O=$1; shift; while [ $# -gt 0 ]; do GOFLAGS="-overlay=$O" go test ./internal/$1 -vet=off -count=1 -timeout 60s -run "$2" 2>&1 | N=16 f; shift 2; done; }
C=internal/intake/consume.go; B=internal/intake/recovery_barrier.go; R=internal/daemon/delivery_rank.go
c 'the count of attempts in the identity' "$(ov attempt $B 'selection: c.selections.Load()' 'selection: attempt')" intake TestOnlyAChange daemon TestAHoldIsReleasedWhile
c 'a selection that took effect is not counted' "$(ov count $C '		c.selections.Add(1)' '		_ = topics')" intake TestOnlyAChange
c 'a failed open is not remembered' "$(ov forget $C '		c.openFailed = true' '')" intake TestADispatchReaderMadeAgainWithout
c 'a second failure forgets the first' "$(ov twice $C '		c.openFailed = true' '		c.openFailed = !c.openFailed')" intake TestADispatchReaderMadeAgainWithout
c 'an equal decision ends the retry' "$(ov equal $R '!heard.unknown && slices.Equal' 'slices.Equal' '		if heard.unknown && retryFilters.IsZero() {' '		if false {' 'return found && !h.unknown' 'return found')" daemon TestAFailedChangeOfTheRank
c 'projects count as heard after a failed change' "$(ov has $R 'return found && !h.unknown' 'return found')" daemon TestAFailedChangeOfTheRank
c 'no retry is owed after a failed change' "$(ov owed $R '		if heard.unknown && retryFilters.IsZero() {' '		if false {')" daemon TestAFailedChangeOfTheRank
echo '== the whole of intake'; go test ./internal/intake -vet=off -count=1 -timeout 1200s > "$W/intake.log" 2>&1; grep -aE '^\s*--- FAIL' "$W/intake.log" | head -40; tail -1 "$W/intake.log"
