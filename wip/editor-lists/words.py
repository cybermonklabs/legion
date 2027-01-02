"""words.py <name>...: documents whose words change without a refusal, in the page's text as Go stores it and in Go's own text as the page reads it, before and now"""
import json,sys,collections
def words(d):
    o=[]
    def walk(n):
        if n.get('type')=='text': o.append(n['text'])
        for c in n.get('content') or []: walk(c)
    walk(d); return ''.join(o)
for name in sys.argv[1:]:
    c=collections.Counter(); ex={}
    with open(f'jr/{name}.now.jsonl') as H, open(f'jr/{name}.before.jsonl') as B:
        for lh,lb in zip(H,B,strict=True):
            r={'now':json.loads(lh),'before':json.loads(lb)}
            s={k:{f:('refused' if not v.get(f) or (f=='gew' and v.get('gewwriteerr')) else 'kept' if words(v[f])==words(v['pm']) else 'LOST') for f in ('gew','gwback')} for k,v in r.items()}
            for f in ('gew','gwback'):
                k=(f,s['before'][f],s['now'][f]); c[k]+=1
                if 'LOST' in k: ex.setdefault(k,(r['now']['id'],r['now']['w'],r['now'].get('gw')))
    print('==',name)
    for k,v in sorted(c.items()): print(f'{v:6}',*k, json.dumps(ex[k])[:330] if k in ex else '')
