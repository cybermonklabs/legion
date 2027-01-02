set -u
echo "=== head $(git rev-parse HEAD) $(date +%T)"; grep -m1 'model name' /proc/cpuinfo
cd packages/envoy; D=./internal/dispatch
run() { go test -count=1 -v -tags testhooks -timeout 30m -run TestProbeHowManyWaitingWritesGoAfterTheNextBatch $D/store > /tmp/$1.out 2>&1; echo "=== $1 exit $? $(date +%T)"; grep -E 'RESULT|^ *--- |_test.go:|^ok|^FAIL|\.go:[0-9]+:[0-9]+' /tmp/$1.out | grep -vE 'storetest:|INFO' | cut -c1-260; }
run each-batch-anew
cp $D/store/background.go /tmp/background.go
sed -i 's/if last := p.last.Swap(key); last == key \&\& step.Subject != "" {/if last := p.last.Swap(key); last == key \&\& false {/' $D/store/background.go; git diff --stat | cat
run once-for-the-pass
cp /tmp/background.go $D/store/background.go
run each-batch-anew-2
echo "=== all groups ran $(date +%T)"
