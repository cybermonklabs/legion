# Runs inside the Job: how long each step of a pass waits beside a writer, at two commits, calm and under load.
set -u
grep -m1 'model name' /proc/cpuinfo
cat > /tmp/log.py <<'PY'
p='internal/dispatch/store/background.go'; s=open(p).read()
a='	step, locked := w.step.step, !w.firstHeld.IsZero()\n'; assert s.count(a)==1
s=s.replace(a,a+'	fmt.Printf("STEPWAIT %s %d rounds=%d number=%t\\n", step.Name, time.Since(w.started).Milliseconds(), w.step.rounds, !w.queue.hasNoNumber(w.turn))\n')
open(p,'w').write(s)
PY
build() {
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || exit 1
	(cd packages/envoy && python3 /tmp/log.py && go test -c -tags testhooks -o "/tmp/$1.test" ./internal/dispatch/docs) || { echo "BUILD FAILED $1"; exit 1; }
	echo "=== built $1 at $2 $(date +%T)"
}
build old "$OLD"; build new "$NEW"
turn=0
for k in old new new old old new; do
	turn=$((turn+1)); load=calm; pids=()
	if [ $turn -gt 2 ]; then load=loaded; for i in $(seq 14); do timeout 900 sh -c 'while :; do :; done' & pids+=($!); done; fi
	echo "=== run $turn $k $load $(date +%T)"; tests=()
	for i in 1 2 3 4; do
		(cd packages/envoy/internal/dispatch/docs && timeout 14m "/tmp/$k.test" -test.count=5 -test.v -test.timeout 13m -test.run '^TestAPassEndsBeside' > "/tmp/w-$turn-$i.out" 2>&1) & tests+=($!)
	done
	wait "${tests[@]}"; [ ${#pids[@]} -gt 0 ] && kill "${pids[@]}" 2>/dev/null
	cat /tmp/w-$turn-*.out > /tmp/w-$turn.all
	echo "$turn $k $load| tests: $(grep -E '^ *--- (PASS|FAIL): TestAPass' /tmp/w-$turn.all | sed -E 's/.*--- (PASS|FAIL): TestAPassEndsBeside(\w+) \(([0-9.]+)s\)/\2 \1 \3/' | sort | awk '{k=$1; if(k!=p){printf "\n   %s:",k; p=k} printf " %s%s",$3,($2=="FAIL"?"(FAIL)":"")}')"
	echo "$turn $k $load| steps: $(grep -h '^STEPWAIT\|STEPWAIT' /tmp/w-$turn.all | grep -oE 'STEPWAIT [a-z-]+ [0-9]+ rounds=[0-9]+ number=(true|false)' | awk '{n[$2]++; s[$2]+=$3; if($3>=4900) l[$2]++; if($3>=1000) m[$2]++; if($3>x[$2]) x[$2]=$3} END {for(k in n) printf "\n   %s: %d steps, mean %d ms, %d over 1 s, %d over 4.9 s, longest %d ms",k,n[k],s[k]/n[k],m[k],l[k],x[k]}')"
	grep -hE 'block_index_batches_test.go:[0-9]+: (the pass|this)' /tmp/w-$turn.all | sort | uniq -c | sort -rn | head -4
	echo "=== run $turn $k ended $(date +%T)"
done
