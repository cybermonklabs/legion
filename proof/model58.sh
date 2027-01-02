set -u
echo "$KINDS" | base64 -d | gzip -d > /tmp/kinds58.py; echo "$STATE" | base64 -d | gzip -d > /tmp/state56.py
echo "$QUEUE" | base64 -d | gzip -d > /tmp/queue.go; echo "$MODEL" | base64 -d | gzip -d > /tmp/model_test.go; echo "$OLDMODEL" | base64 -d | gzip -d > /tmp/oldmodel_test.go
S=packages/envoy/internal/dispatch/store
build() { (cd packages/envoy && go test -c -tags testhooks -o /tmp/$1.test ./internal/dispatch/store) > /tmp/build.out 2>&1 || tail -8 /tmp/build.out; echo "=== built $1 $(date +%T)"; }
both() { git checkout -qf .; cp /tmp/queue.go $S/turn_queue.go; cp /tmp/model_test.go $S/turn_order_test.go; }
both; build plain
python3 -I /tmp/kinds58.py; build kinds
both; python3 -I - <<'E'
S='packages/envoy/internal/dispatch/store/turn_order_test.go'; s=open(S).read()
a=' && !slices.ContainsFunc(p.turns, func(other *playTurn) bool { return other.state == turnTrying })'; assert s.count(a)==1; open(S,'w').write(s.replace(a,''))
E
python3 -I /tmp/kinds58.py; build kinds-trying
both; sed -i 's/^\tif wanted \&\& !t.waiting() {$/\tif wanted {/' $S/turn_queue.go; python3 -I - <<'E'
S='packages/envoy/internal/dispatch/store/turn_order_test.go'; s=open(S).read()
a=' && !slices.ContainsFunc(p.turns, func(other *playTurn) bool { return other.state == turnTrying })'; assert s.count(a)==1; open(S,'w').write(s.replace(a,''))
E
python3 -I /tmp/kinds58.py; build kinds-always
both; sed -i 's/^\tif wanted \&\& !t.waiting() {$/\tif false {/' $S/turn_queue.go; git diff --stat -- $S/turn_queue.go | cat; build no-wake
both; sed -i 's/(turn.step || !other.step) \&\& other.number/!other.step \&\& other.number/' $S/turn_order_test.go; build old-hold
both; sed -i 's/mode == turnShared \&\& (t.found\[lock\] || step.known\[lock\] == turnShared)/mode == turnShared \&\& (t.step \&\& t.found[lock] || step.known[lock] == turnShared)/' $S/turn_order.go; git diff --stat -- $S/turn_order.go | cat; build pass-found; python3 -I /tmp/kinds58.py; build kinds-pass-found
git checkout -qf .; cd $S
T='^(TestAWriteOfAFreeLockWaitsForOneTryOfAStepAtMost|TestEachTurnGoesInAnyOrderOfWritesAndSteps|TestTheNextClaimOfATurnInLineWakesTheOneBehindWhoItHoldsUp|TestAWriteThatLoads.*)$'
for k in plain no-wake old-hold pass-found; do timeout 10m /tmp/$k.test -test.v -test.run "$T" > /tmp/$k.out 2>&1; echo "=== $k exit $?"; grep -E '^ *--- FAIL|_test.go:[0-9]+: ' /tmp/$k.out | cut -c1-260 | head -12; done
run() { for n in 0 1 2 3 4 5 6 7; do (FROM=$((n * 20000)) timeout 40m /tmp/$1.test -test.v -test.timeout 39m -test.run '^TestEachTurnGoesInAnyOrderOfWritesAndSteps$' > /tmp/$1.$n.out 2>&1) & done; wait
echo "##### $1, 160,000 plays $(date +%T)"; grep -hE 'KIND|^panic|^--- ' /tmp/$1.*.out | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | cut -c1-260; grep -hE 'PLAY' /tmp/$1.*.out | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | cut -c1-170 | head -${2:-80}; }
run kinds 160; run kinds-pass-found 60; run kinds-trying 60; run kinds-always 60
echo "=== all ran $(date +%T)"
