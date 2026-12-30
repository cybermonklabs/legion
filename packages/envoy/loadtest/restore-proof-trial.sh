#!/usr/bin/env bash
set -uo pipefail
proof=packages/envoy/loadtest/restore-proof.sh out=$TEST_TMPDIR
$proof aa4eb952116edd592e90481a8c79e8a7d04e64ee 0000000000000000000000000000000000000001; echo "a head that is nowhere: exit $?"
run() { local start=$SECONDS; $proof "$2" "$3" >"$out/$1.txt" 2>&1; echo "exit $? after $((SECONDS - start)) s" >>"$out/$1.txt"; }
git fetch -q --no-tags --depth=1 origin 2a5a82d1a5a68cefc3dee4b3a34fdfbe8a7c71ce d771248ed44b59bd98b8350b1e64cb6135730ddf a73ff979a53759cb8d1b19dac70625037f2f0624 c408d68126fc7cd0982c45cb8335f98eb393ca06 || exit 2
run old-red aa4eb952116edd592e90481a8c79e8a7d04e64ee 2a5a82d1a5a68cefc3dee4b3a34fdfbe8a7c71ce &
until grep -q 'building' "$out/old-red.txt" 2>/dev/null; do kill -0 $! || break; sleep 1; done
run old-green aa4eb952116edd592e90481a8c79e8a7d04e64ee d771248ed44b59bd98b8350b1e64cb6135730ddf &
run new-red aa4eb952116edd592e90481a8c79e8a7d04e64ee a73ff979a53759cb8d1b19dac70625037f2f0624 &
run new-green aa4eb952116edd592e90481a8c79e8a7d04e64ee c408d68126fc7cd0982c45cb8335f98eb393ca06 &
wait
for name in old-red old-green new-red new-green; do echo "=== $name"; cat "$out/$name.txt"; done
grep -q '^exit 0' "$out/old-green.txt" && grep -q '^exit 0' "$out/new-green.txt" && grep -q '^exit 1' "$out/old-red.txt" && grep -q '^exit 1' "$out/new-red.txt"
exit 1
