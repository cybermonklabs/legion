set -u
rm -f zz-loop.sh
W=$PWD; F=packages/envoy/cmd/listener/unplaceable_private_item_test.go; T=TestARecordOnAPrivateSubjectGoesToNoDaemonWithOrWithoutAList
echo "parent $(git rev-parse HEAD^), test file $(git rev-parse HEAD:$F)"
cd packages/envoy; go vet -tags testhooks ./cmd/listener; echo "vet $?"; echo "gofmt names: $(gofmt -l cmd/listener/unplaceable_private_item_test.go)"
go test -c -tags testhooks -o /tmp/a2f6.test ./cmd/listener; echo "build $?"
cd $W; sed -i "/^func $T/,/^}/s/^\(\t*\)cfg.private = nil\$/\1time.Sleep(31 * time.Second)\n&/" $F; git diff -U0 -- $F | grep '^[+-]'
(cd packages/envoy; go test -v -count=1 -tags testhooks -timeout 5m -run "^$T\$" ./cmd/listener > /tmp/a 2>&1; echo "wait of 31 s: exit $?"; grep -aE '^ *--- (PASS|FAIL)|_test.go:[0-9]+: the |^ok|^FAIL' /tmp/a | cut -c1-230)
git checkout -q -- $F; git diff --quiet -- $F; echo "edit taken back $?"
cd packages/envoy/cmd/listener
for n in 1 2 3 4 5; do s=$SECONDS; timeout 200 /tmp/a2f6.test -test.v -test.run 'Private|Unplaceable|Record|Legion|HandOff|Handoff|Stored' -test.skip 'TestTheCensus|TestACensus|TestEveryCensus|TestTheGapFiles|TestTheListenerWrites|TestPublishOrder' -test.count=1 -test.timeout 3m > /tmp/y-$n 2>&1; echo "run $n: exit $? in $((SECONDS-s)) s; $(grep -aE "^ *--- (PASS|FAIL): $T" /tmp/y-$n | sed 's/^ *--- //; s/: [^ ]*//' | tr '\n' ' '); other top-level: $(grep -acE '^--- PASS' /tmp/y-$n) pass, $(grep -acE '^--- FAIL' /tmp/y-$n) fail; $(grep -aE '^(PASS|FAIL|panic)' /tmp/y-$n | tr '\n' ' ' | cut -c1-120)"; grep -aE '^--- FAIL' /tmp/y-$n | head -5; done
echo ENDA2F6
