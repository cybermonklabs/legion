set -u
echo "=== head $(git rev-parse HEAD) $(date +%T)"; git log -1 --format=%P > /tmp/parent; git fetch -q --depth 1 origin $(cat /tmp/parent)
cd packages/envoy; D=./internal/dispatch
show() { grep -vE 'INFO|storetest:' "$1" | cut -c1-320 | head -${2:-130}; }
go vet -tags testhooks $D/store > /tmp/vet.out 2>&1; echo "=== vet exit $?"; tail -20 /tmp/vet.out | cut -c1-300
go test -count=1 -v -tags testhooks -timeout 15m -run TestProbeTheOrderOfWritesAndSteps $D/store > /tmp/a.out 2>&1; echo "=== probe, each batch gives way anew, exit $? $(date +%T)"; show /tmp/a.out
cp $D/store/background.go /tmp/background.go; git show $(cat /tmp/parent):packages/envoy/internal/dispatch/store/background.go > $D/store/background.go
go test -count=1 -v -tags testhooks -timeout 15m -run TestProbeTheOrderOfWritesAndSteps $D/store > /tmp/b.out 2>&1; echo "=== probe, one time for the pass, exit $? $(date +%T)"; show /tmp/b.out
cp /tmp/background.go $D/store/background.go
go test -count=1 -tags testhooks -timeout 40m $D/store > /tmp/c.out 2>&1; echo "=== store with the prototype exit $? $(date +%T)"; grep -E '^ *--- FAIL|_test.go:|^ok|^FAIL' /tmp/c.out | grep -v storetest: | cut -c1-300 | head -40
echo "=== all groups ran $(date +%T)"
