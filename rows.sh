set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
T=tests/claude-native-roles.test.ts; S=src/envoy-channel-server.ts; cd packages/claude-envoy; cp $S /work/tmp/plain.ts; cp $T /work/tmp/new.ts; cp old.ts.txt /work/tmp/old.ts
row() { w=$1; for i in 1 2 3 4 5; do timeout -k 2 25 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $T -t 'asked for just before a kill' > /work/tmp/o 2>&1; echo "CTL $w run $i exit $? $(grep -cE '^\(pass\)' /work/tmp/o) pass"; done; }
cp forced.ts.txt $S
cp /work/tmp/old.ts $T; row "forced order, old row"
cp /work/tmp/new.ts $T; row "forced order, new row"
timeout 100 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $T > /work/tmp/o 2>&1; echo "CTL forced order, whole file, new row exit $? $(grep -cE '^\(pass\)' /work/tmp/o) pass"
cp /work/tmp/plain.ts $S
one() { timeout -k 2 55 bun test --parallel=4 --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-roles.test.ts > /work/tmp/h.$1 2>&1; echo "RUN $1 exit $? $(grep -cE '^\(pass\)' /work/tmp/h.$1)"; }
export -f one; seq 1 400 | timeout 2400 xargs -P 10 -I{} bash -c 'one {}' > /work/tmp/runs; echo "CTL plain program, new row, 400 runs: $(awk '{print $3,$4,$5}' /work/tmp/runs | sort | uniq -c | tr '\n' ';')"
cp /work/tmp/old.ts $T; seq 401 800 | timeout 2400 xargs -P 10 -I{} bash -c 'one {}' > /work/tmp/runs; echo "CTL plain program, old row, 400 runs: $(awk '{print $3,$4,$5}' /work/tmp/runs | sort | uniq -c | tr '\n' ';')"
cp /work/tmp/new.ts $T; bunx biome check --diagnostic-level=warn $T; echo "CTL biome exit $?"
