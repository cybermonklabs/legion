set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/pi-envoy
one() {
  for i in $(seq 1 "$2"); do
    o=/work/tmp/o.$1.$i
    timeout -k 2 90 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline extensions/harness-rows.test.ts -t "a topic that a session and its task subagent both follow" > "$o" 2>&1
    c=$?
    if [ $c = 0 ]; then echo "GREEN"; else echo "RED $1 $i exit $c"; grep -E '^\(fail\)|^error|enabled' "$o" | head -6; fi
    rm -f "$o"
  done
}
for w in $(seq 1 "$1"); do one "$w" "$2" > "/work/tmp/w.$w" & done
wait
cat /work/tmp/w.* | grep -cx GREEN | sed 's/^/GREENS /'
cat /work/tmp/w.* | grep -v '^GREEN$' | head -80
