#!/usr/bin/env bash
set -uo pipefail
proof=packages/envoy/loadtest/restore-proof.sh out=$TEST_TMPDIR
$proof aa4eb952116edd592e90481a8c79e8a7d04e64ee 0000000000000000000000000000000000000001; echo "a head that is nowhere: exit $?"
run() { local start=$SECONDS; $proof "$2" "$3" >"$out/$1.txt" 2>&1; echo "exit $? after $((SECONDS - start)) s" >>"$out/$1.txt"; }
git fetch -q --no-tags --depth=1 origin 2a5a82d1a5a68cefc3dee4b3a34fdfbe8a7c71ce 41d96c4a69c8d25fc6942efbe46d52b74ef216a3 a73ff979a53759cb8d1b19dac70625037f2f0624 6f19bf2d10432a34dfe2899942fd9df73b6e5297 || exit 2
run old-red aa4eb952116edd592e90481a8c79e8a7d04e64ee 2a5a82d1a5a68cefc3dee4b3a34fdfbe8a7c71ce &
until grep -q 'building' "$out/old-red.txt" 2>/dev/null; do kill -0 $! || break; sleep 1; done
run old-green aa4eb952116edd592e90481a8c79e8a7d04e64ee 41d96c4a69c8d25fc6942efbe46d52b74ef216a3 &
run new-red aa4eb952116edd592e90481a8c79e8a7d04e64ee a73ff979a53759cb8d1b19dac70625037f2f0624 &
run new-green aa4eb952116edd592e90481a8c79e8a7d04e64ee 6f19bf2d10432a34dfe2899942fd9df73b6e5297 &
wait
for name in old-red old-green new-red new-green; do echo "=== $name"; cat "$out/$name.txt"; done
grep -q '^exit 0' "$out/old-green.txt" && grep -q '^exit 0' "$out/new-green.txt" && grep -q '^exit 1' "$out/old-red.txt" && grep -q '^exit 1' "$out/new-red.txt"
exit 1
