set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
F=packages/claude-envoy/tests/codex-reopen.test.ts W="one missed GitHub warning"; cp $F new.ts
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300 | head -4)
bunx biome check --diagnostic-level=warn --max-diagnostics=none $F > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/|format' /work/tmp/o | cut -c1-200 | head
t() { w=$1; shift; (cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/codex-reopen.test.ts "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error|^Expected|^Received|^DBG|^ *[0-9]+ \|.*expect' /work/tmp/o | cut -c1-900 | sort -u | head -12 | sed 's/^/CTL   /'); }
for i in 1 2 3; do t "new $i"; done
c() { n=$1 f=$2; cp $f $F; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; t "$n with $f" -t "$W"; git checkout -q -- packages; }
c slow old.ts; c slow trace.ts; c slow new.ts; c again old.ts; c again new.ts; c never new.ts
load() { f=$1 n=$2 p=$3; cp $f $F; rm -rf /work/tmp/load; mkdir -p /work/tmp/load; (cd packages/claude-envoy; seq 1 $n | xargs -P $p -I{} sh -c 'timeout -k 2 240 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/codex-reopen.test.ts -t "one missed GitHub warning" > /work/tmp/load/{} 2>&1; echo "$?" > /work/tmp/load/{}.s'); echo "CTL load $f $(cat /work/tmp/load/*.s | grep -cx 0) of $n green, $p at once"; cat /work/tmp/load/*[0-9] | grep -aE '^\(fail\)|^error' | sed 's/ \[.*//' | sort | uniq -c | sort -rn | head -6 | sed 's/^/CTL   /'; cat /work/tmp/load/*[0-9] | grep -a '^DBG' | cut -c1-700 | head -8 | sed 's/^/CTL   /'; cp new.ts $F; }
load trace.ts 600 48; load new.ts 600 48
