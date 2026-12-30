#!/usr/bin/env bash
set -uo pipefail
proof=packages/envoy/loadtest/restore-proof.sh out=$TEST_TMPDIR
$proof aa4eb952116edd592e90481a8c79e8a7d04e64ee 0000000000000000000000000000000000000001; echo "a head that is nowhere: exit $?"
run() { local start=$SECONDS; $proof "$2" "$3" >"$out/$1.txt" 2>&1; echo "exit $? after $((SECONDS - start)) s" >>"$out/$1.txt"; }
git fetch -q --no-tags --depth=1 origin 2a5a82d1a5a68cefc3dee4b3a34fdfbe8a7c71ce 450b814eff7fc6b5e5b8c419eed02ef19bebbefd a73ff979a53759cb8d1b19dac70625037f2f0624 d4e58b50f23ce889ca3bc48d4222b500539e6982 || exit 2
run old-red aa4eb952116edd592e90481a8c79e8a7d04e64ee 2a5a82d1a5a68cefc3dee4b3a34fdfbe8a7c71ce &
until grep -q 'building' "$out/old-red.txt" 2>/dev/null; do kill -0 $! || break; sleep 1; done
run old-green aa4eb952116edd592e90481a8c79e8a7d04e64ee 450b814eff7fc6b5e5b8c419eed02ef19bebbefd &
run new-red aa4eb952116edd592e90481a8c79e8a7d04e64ee a73ff979a53759cb8d1b19dac70625037f2f0624 &
run new-green aa4eb952116edd592e90481a8c79e8a7d04e64ee d4e58b50f23ce889ca3bc48d4222b500539e6982 &
wait
for name in old-red old-green new-red new-green; do echo "=== $name"; cat "$out/$name.txt"; done
grep -q '^exit 0' "$out/old-green.txt" && grep -q '^exit 0' "$out/new-green.txt" && grep -q '^exit 1' "$out/old-red.txt" && grep -q '^exit 1' "$out/new-red.txt"
exit 1
