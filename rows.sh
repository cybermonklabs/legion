set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
k() { (cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; echo "CTL exit $? $(grep -cE '^\(pass\)' /work/tmp/o) pass"; grep -E "^\(fail\)|error:|^Received|^Expected|^[-+] " /work/tmp/o | cut -c1-300 | head -14 | sed 's/^/CTL   /'); }
k tests/card-keeper.test.ts
for n in row-limit written-twice ninth; do python3 -I ctl.py $n || { echo "CTL $n not made"; continue; }; echo "CTL == $n"; k tests/card-keeper.test.ts; git checkout -q -- packages; done
python3 -I ctl.py other-name; echo "CTL == other-name"; k tests/claude-record-delivery.test.ts
