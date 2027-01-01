#!/bin/bash
# usage: zz/faults.sh "package..." "who:fault..." : builds each package of walks once, then runs its walks under each fault alone
set -u
R=$PWD; O=$R/zz-out; mkdir -p "$O"; T=internal/dispatch/api/tests; cd packages/envoy || exit 1
for p in $1; do s=$SECONDS; go test -c -tags testhooks -o "$O/$p.test" "./$T/$p/" || { echo "BUILD $p failed"; continue; }; echo "BUILT $p in $((SECONDS - s)) s"; done
for f in $2; do for p in $1; do
  for i in $(seq 90); do pg_isready -q -h 127.0.0.1 2>/dev/null || (exec 3<>/dev/tcp/127.0.0.1/5432) 2>/dev/null && break; sleep 2; done
  s=$SECONDS; L="$O/${f/:/_}.$p.log"; re="^($(paste -sd'|' "$R/zz/walks-$p.list"))\$"
  (cd "$T/$p" && ZZ_FAULT=$f timeout "${LIMIT:-1500}" "$O/$p.test" -test.v -test.timeout "${LIMIT:-1500}s" -test.parallel "${PAR:-8}" -test.run "$re") > "$L" 2>&1; e=$?
  echo "RUN $f $p exit $e pass $(grep -c '^--- PASS' "$L") fail $(grep -c '^--- FAIL' "$L") skip $(grep -c '^--- SKIP' "$L") in $((SECONDS - s)) s"
  python3 - "$L" <<'P'
import re, sys
text = open(sys.argv[1], errors='replace').read(); lines = text.split('\n'); top = [m.group(1) for m in re.finditer(r'^--- FAIL: (\S+)', text, re.M)]
said = {}
name = None
for line in lines:
    m = re.match(r'^=== (?:NAME|RUN|CONT)\s+(\S+)', line)
    if m: name = m.group(1); continue
    if re.match(r'^\s+\S+_?\w*\.go:\d+: ', line) and name: said.setdefault(name.split('/')[0], []).append((name, line.strip()))
gone = len(re.findall(r'failed to connect to|connection reset by peer|server closed the connection|No space left|out of memory', text))
if gone: print('  NOT RUN: the database failed %d times' % gone); top = []
for t in top:
    marks = [x for x in said.get(t, []) if re.search(r'handoff|want|not |no ', x[1])] or said.get(t, [])
    hand = [x for x in marks if 'handoff' in x[1] or 'handoff' in x[0]] or marks
    print('  FAIL', t, '(%d lines)' % len(said.get(t, [])))
    for n, l in hand[:3]: print('      ', n[:110], '|', l[:420])
if not top and not gone:
    for m in list(re.finditer(r'^(panic: .*|FATAL.*|api: \d+ refusal.*|.*declared by its route.*)$', text, re.M))[:4]: print('  SAID', m.group(0)[:420])
P
done; done
cd "$R"; rm -f zz-out/*.test; tar czf zz-logs.tgz zz-out 2>/dev/null; ls -la zz-logs.tgz; echo "the runs are over"
