rm -f zz-loop.sh
echo "== vet"; (cd packages/envoy; for t in testhooks testhooks,multiprocess; do go vet -tags $t ./... 2>&1 | grep -v "^#" | head -30; done)
[ -d node_modules ] || /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
for p in envoy-client pi-envoy pi-legion claude-envoy dispatch; do echo "== tsc $p"; (cd packages/$p; bun run typecheck 2>&1 | grep -E "error" | cut -c1-240 | head -20); done
git config user.email x@x; git config user.name x; git add -A; git commit -qm x
echo "== GAZELLE"
go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | tail -2
B=$(go env GOPATH)/bin/bazelisk
timeout 1500 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?"; tail -3 /tmp/gz.txt | cut -c1-300
git diff --stat | cat
echo MARKDIFF; git diff --binary | gzip -9 | base64 -w 1000; echo MARKDIFFEND
$B shutdown >/dev/null 2>&1
cd packages/envoy
L=/tmp/r2.log; : > $L
go test -count=1 -tags testhooks -timeout 50m -p 3 -json ./internal/dispatch/api/tests/... ./internal/dispatch/graphcensus/... ./internal/dispatch/routes/... ./cmd/dispatch ./cmd/listener > $L 2>/tmp/r2.err; echo "test $?"
tail -5 /tmp/r2.err
python3 - <<'PY'
import json,collections
res={};out=collections.defaultdict(list)
for line in open('/tmp/r2.log',errors='replace'):
    try: e=json.loads(line)
    except Exception: print('RAW',line[:300]); continue
    k=(e.get('Package','').split('dispatch/')[-1],e.get('Test',''))
    if e['Action'] in('pass','fail','skip'): res[k]=(e['Action'],e.get('Elapsed'))
    elif e['Action']=='output': out[k].append(e['Output'])
    elif e['Action'].startswith('build'): print('BUILD',e.get('Output','')[:300],end='')
for k,v in sorted(res.items()):
    if not k[1]: print('PKG',k[0],*v)
c=collections.Counter(v[0] for k,v in res.items() if k[1]); print('COUNT',dict(c))
fails=[k for k,v in res.items() if v[0]=='fail' and k[1]]
leaf=[k for k in fails if not any(o!=k and o[0]==k[0] and o[1].startswith(k[1]+'/') for o in fails)]
import re
for k in sorted(fails): print('FAIL',*k)
for k in sorted(leaf):
    t=''.join(o for o in out[k] if not re.match(r'\s*(=== |--- |\d{4}/|storetest)',o) and 'level=' not in o and 'storetest:' not in o)
    print('=====',*k); print(t[:1800])
for k,v in res.items():
    if not k[1] and v[0]=='fail' and not any(f[0]==k[0] for f in fails):
        print('===== PKGOUT',k[0]); print(''.join(out[k])[-3000:])
PY
