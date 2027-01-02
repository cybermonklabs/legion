set -u
rm -f zz-loop.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
(cd packages/contracts && bun run gen:api 2>&1 | tail -1)
(cd packages/dispatch && bun run typecheck > /tmp/ty.out 2>&1; echo "types exit $?"; grep -a error /tmp/ty.out | cut -c1-220 | head -20)
bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/dispatch/web/src > /tmp/bi.out 2>&1; echo "biome exit $?"; tail -4 /tmp/bi.out | cut -c1-200
cd packages/dispatch
one() { bun test --timeout=60000 "$1" > "/tmp/w/$(echo $1 | tr / _).$2" 2>&1 || echo "$1"; }
export -f one; rm -rf /tmp/w; mkdir -p /tmp/w
ls web/src/features/{conversation,writes,agents,agents/agent-view,inbox,issue,issue-page,issue-page/threads,issue-page/slots,issue-threads,margin,refs}/*.test.ts* web/src/__tests__/*.test.ts* web/src/api/*.test.ts* 2>/dev/null > /tmp/files; wc -l < /tmp/files
xargs -a /tmp/files -P 8 -I{} bash -c 'one {} new' > /tmp/red
echo "== red"; cat /tmp/red
for f in $(cat /tmp/red); do echo "--- $f"; grep -aE '^\(fail|^error|^[-+] ' "/tmp/w/$(echo $f | tr / _).new" | cut -c1-180 | head -12; done
cat /tmp/w/*.new | grep -aE '^ +[0-9]+ (pass|fail)$' | awk '{n[$2]+=$1} END {for (k in n) print k, n[k]}'
echo ENDHELD3
