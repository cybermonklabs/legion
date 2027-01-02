set -u
echo "$PROBE" | base64 -d | gzip -d > /tmp/probe53.py; true
D=packages/envoy/internal/dispatch/docs; S=packages/envoy/internal/dispatch/store
build() { python3 -I /tmp/probe53.py batches && (cd packages/envoy && go test -c -tags testhooks -o /tmp/$1.test ./internal/dispatch/docs) > /tmp/build.out 2>&1 || tail -5 /tmp/build.out; git diff --stat | cat; git checkout -qf .; echo "=== built $1 $(date +%T)"; }
echo "$EDITS" | base64 -d | gzip -d | git apply --whitespace=nowarn - || exit 9; git status --short | head -20
(cd packages/envoy && go vet -tags testhooks ./internal/dispatch/docs ./internal/dispatch/api/usecases ./cmd/dispatch; echo "=== vet exit $?"; go test -c -tags testhooks -o /tmp/plain.test ./internal/dispatch/docs)
cp $D/block_index_pass.go /tmp/grow.go; cp $D/block_index_batches_test.go /tmp/grow_test.go
M='^(TestTwoMigrateRunsAtOnceRepairEachParentOnce|TestMigrateReopensAParentWhoseRowWasHeldPastTheLimitOfTheStep|TestMigrateRecordsNoParentStatusReceiptWhenAReopenFails)$'
(cd packages/envoy; U=internal/dispatch/api/usecases/parent_status_repair.go
for n in 1 2 3; do go test -count=1 -tags testhooks -timeout 15m -run "$M" ./cmd/dispatch > /tmp/m.out 2>&1; echo "--- migrate $n exit $?: $(grep -E '^(ok|FAIL|---)|_test.go:[0-9]+: ' /tmp/m.out | grep -v 'cloned from' | head -4 | cut -c1-300)"; done
cp $U /tmp/u.go; sed -i 's/^\tif _, stopped := errors.AsType.*$/\tif stopped := false; stopped {/' $U; cmp -s $U /tmp/u.go && echo "NO CHANGE"
go test -count=1 -tags testhooks -timeout 15m -run "$M" ./cmd/dispatch > /tmp/m.out 2>&1; echo "--- control a stopped step is the end, exit $?: $(grep -E '^(ok|FAIL|---)|_test.go:[0-9]+: ' /tmp/m.out | grep -v 'cloned from' | head -4 | cut -c1-300)"; cp /tmp/u.go $U)
cd $D
echo "=== the tests of the batches $(date +%T)"
timeout 40m /tmp/plain.test -test.count=1 -test.v -test.timeout 39m -test.run 'Batch|APass|Pass|BlockIndex|Halve|Locked|Overtaken|Index' > /tmp/plain.out 2>&1; echo "=== exit $? $(date +%T)"; grep -cE '^ *--- PASS' /tmp/plain.out; grep -E -B12 '^ *--- FAIL|^panic' /tmp/plain.out | grep -vE 'level=|"severity"' | cut -c1-260 | head -60
timeout 20m /tmp/plain.test -test.count=4 -test.v -test.timeout 19m -test.run "^TestAPassEndsBesideA" > /tmp/four.out 2>&1; echo "=== four times exit $?"; grep -hE "^--- |ended beside" /tmp/four.out | cut -c1-200
echo "=== controls of the new test $(date +%T)"
cp /tmp/grow_test.go block_index_batches_test.go
control() { # name sed
	cp /tmp/grow.go block_index_pass.go; sed -i "$2" block_index_pass.go; cmp -s /tmp/grow.go block_index_pass.go && echo "NO CHANGE $1"
	go test -count=1 -tags testhooks -timeout 10m -run '^TestABatchUnderTheLockGrowsWhileItIsShort$' . > /tmp/c.out 2>&1; echo "--- control $1 exit $?: $(grep -E '_test.go:[0-9]+: ' /tmp/c.out | grep -v 'cloned from' | head -2 | cut -c1-260)"
}
control none 's/^package docs$/package docs \/\/ x/'
control never-grows 's/return 2 \* now$/return size/'
control grows-when-long 's/if batch.held >= lockedBatchTime\/4 || /if /'
control grows-when-nearly-empty 's/ || 2\*batch.writes < now {/ {/'
control held-is-not-measured 's/^\t\t\tresult.held = time.Since(began)$/\t\t\t_ = began/'
control growth-counts-as-stopped 's/^\t\t\t\tstate.size = s.sizeAfterLockedBatch(state.size, result)$/&; state.stopped = true/'
control no-line-in-the-log 's/if now.timesOvertaken%manyTimesOvertaken == 0 {/if false {/'
echo "=== all ran $(date +%T)"
