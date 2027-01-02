set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
F=packages/claude-envoy/tests/codex-reopen.test.ts W="one missed GitHub warning"; cp $F new.ts
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300 | head -4)
bunx biome check --diagnostic-level=warn --max-diagnostics=none $F > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/|format' /work/tmp/o | cut -c1-200 | head
t() { w=$1; shift; (cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/codex-reopen.test.ts "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error|^Expected|^Received|^DBG|^ *[0-9]+ \|.*expect' /work/tmp/o | cut -c1-900 | sort -u | head -12 | sed 's/^/CTL   /'); }
c() { n=$1 f=$2; cp $f $F; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; t "$n with $f" -t "$W"; git checkout -q -- packages; }
c twice new.ts; c twice old.ts; c each new.ts; c each old.ts; c each trace.ts
