# Runs inside the Job: the test of the repair on the old code, with the repair and without its second rule.
set -u
grep -m1 'model name' /proc/cpuinfo; echo "head $(git rev-parse HEAD)"; rc=0
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$OLD" || exit 1
P=packages/envoy/internal/dispatch/docs; NEWTEST='^TestAPassThatWritesLittleOutsideTheLockReadsUnderItMoreOften$'
one() { # name want
	echo "=== $1 (want $2) $(date +%T)"
	(cd packages/envoy && go test -count=5 -tags testhooks -timeout 6m -v -run "$NEWTEST" ./internal/dispatch/docs) > "/tmp/$1.out" 2>&1; code=$?
	grep -hE '^ *--- |block_index_batches_test.go:[0-9]+: (read|once|the first)|^(FAIL|ok|panic)|^#|\.go:[0-9]+:[0-9]+:' "/tmp/$1.out" | cut -c1-300 | sort | uniq -c | head -24
	[ $code = 0 ] && got=pass || got=fail; echo "=== $1 $got, wanted $2"; [ $got = "$2" ] || rc=1
}
git show "$OLD:$P/block_index_pass.go" > /tmp/old.go; cp $P/block_index_pass.go /tmp/new.go
cp /tmp/old.go $P/block_index_pass.go; one on-the-old-code fail
cp /tmp/new.go $P/block_index_pass.go; one with-the-repair pass
python3 - <<'PY'
p='packages/envoy/internal/dispatch/docs/block_index_pass.go'; s=open(p).read()
a='func(state *blockPassState) { state.lockedReads = 0 }'; assert s.count(a)==1
open(p,'w').write(s.replace(a,'func(*blockPassState) {}'))
PY
one without-starting-again fail
cp /tmp/new.go $P/block_index_pass.go; git diff --quiet || { echo "NOT CLEAN"; exit 1; }
echo "=== ended rc=$rc $(date +%T)"; exit $rc
