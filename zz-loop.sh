set -u
rm -f zz-loop.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
(cd packages/contracts && bun run gen:api 2>&1 | tail -1)
run() { d=$1; shift; (cd packages/$d && bun test --timeout=60000 "$@" > /tmp/r.out 2>&1; echo "== $d $* exit $?"; grep -aE '^\(fail' /tmp/r.out | sort -u | cut -c1-240 | head -20; grep -aE '^ +[0-9]+ (pass|fail|error)' /tmp/r.out); }
run pi-envoy src/host-records-conformance.test.ts
(cd packages/pi-envoy && bun run typecheck > /tmp/p.out 2>&1; echo "== tsc pi-envoy exit $?"; grep error /tmp/p.out | head -5)
bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/pi-envoy/src/host-records.ts packages/envoy-client/src/host > /tmp/b.out 2>&1; echo "== biome exit $?"
for f in $(cd packages/pi-envoy && ls src/host-records-*.test.ts src/unwritten-frames*.test.ts src/*record*.test.ts src/*card*.test.ts src/*missed*.test.ts src/*late*.test.ts 2>/dev/null | sort -u | grep -v conformance); do run pi-envoy $f; done
echo ENDPI2
