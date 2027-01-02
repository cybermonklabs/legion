set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
M=tests/claude-native-mail.test.ts
t() { (cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $M -t 'saved card that another session handled' > /work/tmp/o 2>&1; s=$?; echo "CTL $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|Error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
t head; python3 -I ctl.py names-no-origin; t names-no-origin; git checkout -q -- packages
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/o | head -4)
