# box.sh <in.jsonl> <out.jsonl> : reads texts in Go and in the small working copy, and draws both as the test does
cd $TMPDIR/er/work; export PROBE_BINARY=$PWD/pmdoc.test
bash x/run.sh ${CHECKOUT:-$TMPDIR/er/rest} headless $1 $2 2>&1 | tail -3
python3 - $2 <<'P'
import json,sys
sys.path.insert(0,'x')
from judge import same,norm
def link(m): 
    a=m.get('attrs') or {}; t=a.get('title')
    return f"({a.get('href')}"+(f' {json.dumps(t)}' if t else '')+')'
def drawn(n):
    a=n.get('attrs') or {}
    if 'text' in n:
        l=[m for m in n.get('marks') or [] if m['type']=='link']
        return json.dumps(n['text'])+(link(l[0]) if l else '')
    if n['type']=='image': return f"image({a.get('src')})"
    c='' if a.get('checked') is None else f"{'done' if a['checked'] else 'open'} "
    return ('spaced ' if n['type']=='list_item' and a.get('spread') else '')+c+n['type']+('~' if n['type'].endswith('_list') and a.get('spread') else '')+'['+' '.join(drawn(x) for x in n.get('content') or [])+']'
for l in open(sys.argv[1]):
    r=json.loads(l); s=same(r.get('g'),r.get('pm'))
    print(s,json.dumps(r['md']))
    if not r.get('g'): print('   Go refuses:',r.get('gwriteerr')); continue
    print('   Go    ',drawn(r['g'])[4:-1])
    if s!='same': print('   editor',drawn(r['pm'])[4:-1] if r.get('pm') else None)
P
