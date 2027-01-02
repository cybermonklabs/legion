rm -f zz-loop.sh
cd packages/envoy
echo "database set: ${DISPATCH_TEST_DATABASE_URL:+yes}"
run() { echo "== $1"; s=$SECONDS; go test -json -count=1 -timeout 50m -parallel 6 -tags testhooks $1 > /tmp/j.json 2>/tmp/j.err; echo "exit $? in $((SECONDS-s)) s"; python3 - <<'P'
import json,collections
n=collections.Counter(); fails=[]; skips=[]; out=collections.defaultdict(list)
for l in open('/tmp/j.json',errors='replace'):
    try: e=json.loads(l)
    except ValueError: print('RAW',l[:200]); continue
    t=e.get('Test'); a=e['Action']
    if a=='output': out[t].append(e['Output'])
    if a in('pass','fail','skip'):
        if t is None: print('package',a,e.get('Elapsed')); continue
        k='top' if '/' not in t else 'sub'; n[k,a]+=1
        if a=='fail': fails.append(t)
        if a=='skip': skips.append((t,' '.join(x.strip() for x in out[t] if '_test.go' in x or '.go:' in x)[:160]))
print('counts',{' '.join(k):v for k,v in sorted(n.items())})
for t,w in skips[:25]: print('SKIP',t,w)
for t in fails[:40]:
    print('FAIL',t)
    for x in [x for x in out[t] if '.go:' in x or 'panic' in x or 'DATA RACE' in x][:6]: print('   ',x.strip()[:420])
if not n: print(''.join(out[None])[-1500:])
P
grep -v '^go: down' /tmp/j.err | head -12 | cut -c1-300; }
run ./internal/bus
run ./internal/dispatch/api/tests/writes
run ./internal/dispatch/api/tests/conversations
run ./cmd/listener
cd ../..; echo END2
