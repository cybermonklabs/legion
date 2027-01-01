#!/usr/bin/env bash
# people-nl4-ten.sh [ROUNDS] [TEST]: one live test of `native`, three at a time, ROUNDS rounds, with the whole message of each red one
n=${1:-8}; T=${2:-TestEachProgramReachesItsStoresAtNative}
cd packages/envoy/infra/core && go test -tags testhooks -c -o /tmp/core.test . || exit 1
for r in $(seq "$n"); do for k in 1 2 3; do (timeout 300 /tmp/core.test -test.run "^$T\$" -test.v -test.timeout 4m >/tmp/ten-$r-$k.log 2>&1; echo $? >/tmp/ten-$r-$k.rc) & done; wait; done
red=0; for f in /tmp/ten-*.rc; do [ "$(cat "$f")" = 0 ] || { red=$((red+1)); echo "TEN RED ${f%.rc}"; grep -vE '\[(DBG|TRC|INF)\]' "${f%.rc}.log" | grep -aE -B2 -A14 'Error Trace|Error:' | cut -c1-900 | head -60; grep -aE '^ *--- FAIL' "${f%.rc}.log"; }; done
echo "TEN $T runs $(ls /tmp/ten-*.rc | wc -l) red $red"; [ "$red" = 0 ]
