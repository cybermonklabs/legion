#!/usr/bin/env bash
# people-nl4-load.sh [ROUNDS] [AT ONCE]: the step-down row of `native`, many copies at once, with the whole message of each red one
n=${1:-8}; m=${2:-10}; T='^TestEachProgramReachesItsStoresAtNative$/^'${3:-stepdown-stepdown}'$'
cd packages/envoy/infra/core && go test -tags testhooks -c -o /tmp/core.test . || exit 1
for r in $(seq "$n"); do for k in $(seq "$m"); do (timeout 500 /tmp/core.test -test.run "$T" -test.v -test.timeout 8m >/tmp/ten-$r-$k.log 2>&1; echo $? >/tmp/ten-$r-$k.rc) & done; wait; done
red=0; for f in /tmp/ten-*.rc; do [ "$(cat "$f")" = 0 ] || { red=$((red+1)); echo "TEN RED ${f%.rc}"; grep -vE '\[(DBG|TRC|INF)\]' "${f%.rc}.log" | grep -aE -B2 -A24 'Error Trace|Error:|panic' | cut -c1-900 | head -50; grep -aE '^ *--- FAIL' "${f%.rc}.log"; }; done
echo "TEN $T runs $(ls /tmp/ten-*.rc | wc -l) red $red"; [ "$red" = 0 ]
