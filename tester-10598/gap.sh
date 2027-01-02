# gap.sh: builds the store's test with a wider gap between the fired timer and the clock's target, and runs the cancel test
H=$TMPDIR/tester10598; cd $H/head; C=packages/envoy/clock/clocktest/clocktest.go
while pgrep -f store-late.test >/dev/null || [ -e $H/store-late.building ]; do sleep 2; done
git diff --quiet -- packages/envoy/internal/dispatch/store/search_index_compaction.go || cp $H/compaction.keep packages/envoy/internal/dispatch/store/search_index_compaction.go
cp $C $H/clocktest.keep
python3 - $C <<'P'
import sys
p=sys.argv[1]; s=open(p).read()
o="\t\t\tdefault:\n\t\t\t}\n\t\t\tc.mu.Unlock()\n\t\t\tcontinue\n"
assert s.count(o)==1
open(p,'w').write(s.replace(o,"\t\t\tdefault:\n\t\t\t}\n\t\t\tc.mu.Unlock()\n\t\t\ttime.Sleep(20 * time.Millisecond)\n\t\t\tcontinue\n"))
P
export DISPATCH_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55671/postgres?sslmode=disable' GOMAXPROCS=3
go -C packages/envoy test -c -tags testhooks -o $H/store-gap.test ./internal/dispatch/store 2>&1 | tail -3
cp $H/clocktest.keep $C; git status --short | grep -v zz_
cd packages/envoy/internal/dispatch/store
for b in late gap; do for i in 1 2 3; do echo "== $b $i"; $H/store-$b.test -test.v -test.count=1 -test.timeout 3m -test.run '^TestAStepAtItsLimitGetsOneCancelHoweverLongItCleansUp$' 2>&1 | grep -aE -- "^--- |gave up waiting.*Eventually|^panic" | cut -c1-230 | sort -u; done; done
