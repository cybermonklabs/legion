#!/usr/bin/env bash
# people-s5-hang.sh RUN SECONDS: the named proxy tests in a binary of their own; where they still run after SECONDS, which tests do, and where each goroutine stands
set -uo pipefail; export GOMAXPROCS=12; run=$1; after=${2:-60}
cd packages/envoy/internal/cipher/proxy || exit 1
go test -tags testhooks -c -o /tmp/s5hang.test . || exit 1
/tmp/s5hang.test -test.run "$run" -test.v -test.timeout 15m >/tmp/s5hang.log 2>&1 & pid=$!
for ((i = 0; i < after; i++)); do kill -0 $pid 2>/dev/null || break; sleep 1; done
kill -0 $pid 2>/dev/null && { echo "S5_HANG after $after s"; kill -QUIT $pid; }
wait $pid; echo "S5_HANG_EXIT $?"
python3 -I - <<'X'
import re
t = open('/tmp/s5hang.log', errors='replace').read()
started = re.findall(r'^=== RUN\s+(\S+)', t, re.M); ended = set(re.findall(r'^\s*--- (?:PASS|FAIL|SKIP): (\S+)', t, re.M))
print('S5_OPEN', [s for s in started if s not in ended][:20], 'of', len(started))
for l in re.findall(r'^\s*--- FAIL.*', t, re.M)[:30]: print(l[:200])
for l in re.findall(r'^\s+\w+_test\.go:\d+: .*', t, re.M)[:30]: print(l[:400])
for g in re.split(r'\n\s*\n', t):
    h = re.match(r'goroutine (\d+) [^\n]*\[([^\]]*)\]', g)
    if not h or 'cipher/proxy' not in g: continue
    print('G', h.group(1), h.group(2), '|', ' < '.join(re.findall(r'/([\w]+\.go:\d+)', g)[:14]))
X
