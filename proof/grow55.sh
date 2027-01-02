set -u
echo "$PROBE" | base64 -d | gzip -d > /tmp/probe53.py; echo "$GROW" | base64 -d | gzip -d > /tmp/grow.go
D=packages/envoy/internal/dispatch/docs; S=packages/envoy/internal/dispatch/store
build() { python3 -I /tmp/probe53.py batches && (cd packages/envoy && go test -c -tags testhooks -o /tmp/$1.test ./internal/dispatch/docs) > /tmp/build.out 2>&1 || tail -5 /tmp/build.out; git diff --stat | cat; git checkout -qf .; echo "=== built $1 $(date +%T)"; }
build as-is
sed -i 's/if w.step != nil \&\& w.step.again != (turnLock{}) \&\& w.queue.hasNoNumber(w.turn) {/if false {/' $S/turn.go; build one-look
cp /tmp/grow.go $D/block_index_pass.go; build grows
echo "$GTEST" | base64 -d | gzip -d > /tmp/grow_test.go; (cd packages/envoy && cp /tmp/grow.go internal/dispatch/docs/block_index_pass.go && cp /tmp/grow_test.go internal/dispatch/docs/block_index_batches_test.go && go vet -tags testhooks ./internal/dispatch/docs; go test -c -tags testhooks -o /tmp/plain.test ./internal/dispatch/docs); git checkout -qf .
cd $D
for n in 1 2 3; do for k in grows one-look as-is; do [ $k = as-is ] && [ $n -gt 1 ] && continue
	for t in TestAPassEndsBesideAPersonWhoTypesOnAfterEachPause TestAPassEndsBesideAWriterThatNeverPauses; do
		timeout 5m /tmp/$k.test -test.v -test.count=1 -test.run "^$t\$" > /tmp/$k-$n-$t.out 2>&1
		echo "--- $k $n: $(grep -c ^BATCH /tmp/$k-$n-$t.out) batches, $(grep -E '^BATCH' /tmp/$k-$n-$t.out | awk '{w+=$3; if($3>m)m=$3; if($6>h)h=$6} END{printf "mean wait %d ms, longest wait %d, longest hold %d", w/NR, m, h}'), $(grep -E '^ *--- |edits' /tmp/$k-$n-$t.out | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | tr '\n' ' ' | cut -c1-200)"
	done
done; done
echo "=== one pass of grows"; grep ^BATCH /tmp/grows-1-TestAPassEndsBesideAPersonWhoTypesOnAfterEachPause.out | head -40
echo "=== the tests of the batches $(date +%T)"
timeout 40m /tmp/plain.test -test.count=1 -test.v -test.timeout 39m -test.run 'Batch|APass|Pass|BlockIndex|Halve|Locked|Overtaken|Index' > /tmp/plain.out 2>&1; echo "=== exit $? $(date +%T)"; grep -cE '^ *--- PASS' /tmp/plain.out; grep -E -B12 '^ *--- FAIL|^panic' /tmp/plain.out | grep -vE 'level=|"severity"' | cut -c1-260 | head -60
echo "=== controls of the new test $(date +%T)"
cp /tmp/grow_test.go block_index_batches_test.go
control() { # name sed
	cp /tmp/grow.go block_index_pass.go; sed -i "$2" block_index_pass.go; cmp -s /tmp/grow.go block_index_pass.go && echo "NO CHANGE $1"
	go test -count=1 -tags testhooks -timeout 10m -run '^TestABatchUnderTheLockGrowsWhileItIsShort$' . > /tmp/c.out 2>&1; echo "--- control $1 exit $?: $(grep -E '_test.go:[0-9]+: ' /tmp/c.out | grep -v 'cloned from' | head -2 | cut -c1-260)"
}
control none 's/^package docs$/package docs \/\/ x/'
control never-grows 's/return 2 \* cmp.Or(size, s.blockBatchSize)/return size/'
control grows-when-long 's/if held >= lockedBatchTime\/4 {/if held < 0 {/'
control held-is-not-measured 's/^\t\t\tresult.held = time.Since(began)$/\t\t\t_ = began/'
control growth-counts-as-stopped 's/^\t\t\t\tstate.size = s.sizeAfterLockedBatch(state.size, result.held)$/&; state.stopped = true/'
control no-line-in-the-log 's/if now.timesOvertaken%manyTimesOvertaken == 0 {/if false {/'
echo "=== all ran $(date +%T)"
