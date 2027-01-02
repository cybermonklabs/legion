# Runs inside the Job: the repair of the pass beside a quick writer. Its test on the old code, on the new code and without its second rule, then the pass beside writers, often.
set -u
grep -m1 'model name' /proc/cpuinfo; echo "head $(git rev-parse HEAD)"; rc=0
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$OLD" || exit 1
P=packages/envoy/internal/dispatch/docs; NEWTEST='^TestAPassThatWritesLittleOutsideTheLockReadsUnderItMoreOften$'
one() { # name want
	echo "=== $1 (want $2) $(date +%T)"
	(cd packages/envoy && go test -count=1 -tags testhooks -timeout 6m -v -run "$NEWTEST" ./internal/dispatch/docs) > "/tmp/$1.out" 2>&1; code=$?
	grep -hE '^ *--- |block_index_batches_test.go:[0-9]+: (read|once)|^(FAIL|ok|panic)|^#|\.go:[0-9]+:[0-9]+:' "/tmp/$1.out" | cut -c1-300 | head -20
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
(cd packages/envoy && go test -c -tags testhooks -o /tmp/new.test ./internal/dispatch/docs) || exit 1
for load in calm calm loaded loaded; do
	pids=(); tests=(); turn=$((${turn:-0}+1)); echo "=== repeat $turn $load $(date +%T)"
	[ $load = loaded ] && for i in $(seq 14); do timeout 900 sh -c 'while :; do :; done' & pids+=($!); done
	for i in 1 2 3 4; do
		(cd $P && timeout 14m /tmp/new.test -test.count=5 -test.v -test.timeout 13m -test.run '^TestAPassEndsBeside' > "/tmp/w-$turn-$i.out" 2>&1) & tests+=($!)
	done
	wait "${tests[@]}"; [ ${#pids[@]} -gt 0 ] && kill "${pids[@]}" 2>/dev/null
	echo "$turn $load| $(cat /tmp/w-$turn-*.out | grep -E '^ *--- (PASS|FAIL): TestAPass' | sed -E 's/.*--- (PASS|FAIL): TestAPassEndsBeside(\w+) \(([0-9.]+)s\)/\2 \1 \3/' | sort | awk '{k=$1; if(k!=p){printf "\n   %s:",k; p=k} printf " %s%s",$3,($2=="FAIL"?"(FAIL)":"")}')"
	grep -q -- '--- FAIL' /tmp/w-$turn-*.out && { rc=1; grep -hE '_test.go:[0-9]+: ' /tmp/w-$turn-*.out | grep -v storetest: | grep -v 'the pass ended beside' | sort | uniq -c | head -5; }
done
echo "=== the whole package $(date +%T)"
echo "$FILTER" | base64 -d > /tmp/filter.py
(cd packages/envoy && go test -json -count=1 -tags testhooks -timeout 40m ./internal/dispatch/docs > /tmp/docs.json 2>&1) || rc=1
python3 /tmp/filter.py /tmp/docs.json; echo "=== ended rc=$rc $(date +%T)"; exit $rc
