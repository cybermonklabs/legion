#!/usr/bin/env bash
# every test of internal/admit, twice on this tree and twice on the base, by name, outcome and message
set -u; mkdir -p "${TMPDIR:=/tmp}"; W=$(mktemp -d -p "$TMPDIR"); P=d3f53f013876bab1a777234cb81ba2a2e44c7f6d
export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git "$P" || exit 2
mkdir "$W/base" && git archive "$P" | tar -x -C "$W/base" || exit 2
for w in h1 base; do R=$PWD; [ $w = base ] && R=$W/base
  (cd "$R/packages/daemon" && go test -vet=off -c -o "$W/$w.bin" ./internal/admit) || { echo "$w does not build"; exit 2; }
  n=$(cd "$R/packages/daemon/internal/admit" && "$W/$w.bin" -test.list '^TestHeldWorkIsReleasedOnlyByAPositionOfItsConsumer$' | grep -c '^Test'); [ $w = h1 ] && want=1 || want=0
  [ "$n" = "$want" ] || { echo "== $w holds the test of H1 alone $n time(s), want $want: the trees are wrong"; exit 3; }
  for i in 1 2; do (cd "$R/packages/daemon/internal/admit" && "$W/$w.bin" -test.v=test2json -test.timeout 900s > "$W/$w.$i.log" 2>&1); echo "== $w $i exit $?"; (cd "$R/packages/daemon" && go tool test2json < "$W/$w.$i.log" > "$W/$w.$i.json"); done
done
python3 - "$W" <<'P'
import re,sys,json,collections
W=sys.argv[1]; r=collections.defaultdict(lambda:collections.defaultdict(list)); msg=collections.defaultdict(lambda:collections.defaultdict(set))
def norm(s):
    for a,b in ((r'\d{4}-\d\d-\d\d[T ][\d:.]+( ?\+0000 UTC|Z)?','TIME'),(r'time\.Date\([^)]*\)','TIME'),(r'0x[0-9a-f]+','PTR'),(r'\b[0-9a-f]{8}-[0-9a-f-]{27}\b','UUID'),(r'\b\d+(\.\d+)?(ns|µs|ms|s|m)\b','DUR'),(r'\b[0-9a-f]{12,}\b','HEX'),(r'legion_test_\w+|test_\w{8,}','DB'),(r'\d{6,}','NUM')): s=re.sub(a,b,s)
    return s[:400]
for w in ('h1','base'):
    for i in '12':
        for l in open(f'{W}/{w}.{i}.json',errors='replace'):
            try: e=json.loads(l)
            except ValueError: continue
            t=e.get('Test')
            if not t: continue
            if e['Action'] in ('pass','fail','skip'): r[t][w].append(e['Action'])
            elif e['Action']=='output':
                m=re.match(r'\s+(\w+_test\.go:\d+: .*)',e['Output'])
                if m and 'testdb' not in m[1] and 'level=' not in m[1]: msg[t][w].add(norm(m[1]))
top=[t for t in r if '/' not in t]
print('top-level tests',len(top),'with subtests',len(r))
for name,scope in (('top-level',top),('all',list(r))):
    c=collections.Counter((tuple(r[t].get('h1',['absent'])),tuple(r[t].get('base',['absent']))) for t in scope)
    for k,n in sorted(c.items(),key=lambda x:-x[1]): print(name,'h1',k[0],'base',k[1],n)
for t in sorted(r):
    if r[t].get('h1')!=r[t].get('base'): print('DIFFERS',t,dict(r[t]))
same=other=0
for t in sorted(r):
    if 'fail' not in r[t].get('h1',[]) and 'fail' not in r[t].get('base',[]): continue
    a,b=msg[t]['h1'],msg[t]['base']; line=lambda s:{x.split(': ',1)[1] for x in s}
    if line(a)==line(b): same+=1; print('RED same',t,'|',sorted(a)[:1])
    else: other+=1; print('RED other',t,'| h1 only',sorted(a-b)[:2],'| base only',sorted(b-a)[:2])
print('red on a side:',same,'with the same messages,',other,'with others')
P
