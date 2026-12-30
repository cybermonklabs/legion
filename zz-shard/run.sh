#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root/packages/envoy" || exit 1
out=/work/out/shard-pair; mkdir -p "$out"; bad=0
P=./internal/dispatch/api/tests/documents
echo "HEAD $(git rev-parse HEAD)"; grep -m1 'model name' /proc/cpuinfo; nproc
go test -race -tags testhooks -c -o "$out/../row.test" "$P" || { echo "BAD: build row"; exit 1; }
git -C "$root" apply --whitespace=nowarn "$root/zz-shard/to-adds.patch" || { echo "BAD: patch"; exit 1; }
echo "files changed back: $(git -C "$root" status --porcelain | wc -l)"
go test -race -tags testhooks -c -o "$out/../adds.test" "$P" || { echo "BAD: build adds"; exit 1; }
git -C "$root" apply -R --whitespace=nowarn "$root/zz-shard/to-adds.patch"
run=$(cat "$root/zz-shard/run.txt")
export GOMAXPROCS=4 GIT_CONFIG_NOSYSTEM=1
n=0
for arm in adds row row adds; do
	n=$((n + 1)); log="$out/$n-$arm.log"
	[[ $arm == adds ]] && git -C "$root" apply --whitespace=nowarn "$root/zz-shard/to-adds.patch"
	begin=$(date +%s.%N)
	(cd "$P" && /usr/bin/env time -f 'cpu %U user %S sys %e wall' "$out/../$arm.test" -test.run "$run" -test.v -test.timeout 1200s </dev/null) >"$log" 2>&1; code=$?
	[[ $code == 127 ]] && { (cd "$P" && TIMEFORMAT='cpu %U user %S sys %R wall'; time "$out/../$arm.test" -test.run "$run" -test.v -test.timeout 1200s </dev/null) >"$log" 2>&1; code=$?; }
	end=$(date +%s.%N)
	[[ $arm == adds ]] && git -C "$root" apply -R --whitespace=nowarn "$root/zz-shard/to-adds.patch"
	echo "ARM $n $arm exit=$code wall=$(echo "$end - $begin" | bc 2>/dev/null || python3 -c "print($end-$begin)") $(grep -aE '^cpu ' "$log" | tail -n 1) passed=$(grep -acE '^--- PASS' "$log") failed=$(grep -acE '^--- FAIL' "$log") clones=$(grep -aoE 'cloned from .* in [0-9]+ms' "$log" | sed -E 's/.* in ([0-9]+)ms/\1/' | sort -n | awk '{a[NR]=$1} END{print a[int(NR/2)+1]}')"
	grep -aE '^--- FAIL' "$log" | cut -c1-160 | sed -n '1,8p'
	[[ $code == 0 ]] || bad=1
done
rm -f "$out"/../row.test "$out"/../adds.test
echo "SHARD PAIR done, bad=$bad"
exit $bad
