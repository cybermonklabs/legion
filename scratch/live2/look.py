# look.py <lines.jsonl> [acts.json]: what the tool calls of each act say.
import json,sys
L='dev.theorem.legion/'
rows=[json.loads(l) for l in open(sys.argv[1])]
acts=json.load(open(sys.argv[2])) if len(sys.argv)>2 else [{'act':'all','from':0,'to':10**9}]
def short(v,n=110):
    t=v if isinstance(v,str) else json.dumps(v,ensure_ascii=False)
    return t if len(t)<=n else t[:n]+f'...({len(t)})'
def content(c):
    if c is None: return None
    if isinstance(c,dict): c=[c]
    out=[]
    for b in c:
        t=b.get('type')
        if t=='diff': out.append(f"diff path={b.get('path')} old={None if b.get('oldText') is None else len(b['oldText'])} new={len(b.get('newText') or '')} keys={sorted(b)}")
        elif t=='content': out.append('content:'+b['content'].get('type','?')+':'+short(b['content'].get('text',''),70))
        else: out.append(t+':'+short(b,90))
    return out
for a in acts:
    print('=====',a['act'],a.get('from'),a.get('to'))
    last=None;n=0
    for r in rows:
        k=r['_meta'].get(L+'line',0) if r.get('_meta') else 0
        if not(a['from']<=k<=a['to']): continue
        u=r['update'];kind=u['sessionUpdate']
        if kind in('tool_call','tool_call_update','plan','plan_update','subagent_update'):
            if last: print('  ..',last,n); last=None
            print('  ',k,'at' if L+'at' in r['_meta'] else 'NO-AT',r['sessionId'][:8],kind,{x:short(y) for x,y in u.items() if x not in('sessionUpdate','content','_meta')},'| content',content(u.get('content')) if kind.startswith('tool') else '','| _meta',short(u.get('_meta'),420))
        else:
            if last!=kind:
                if last: print('  ..',last,n)
                last,n=kind,0
            n+=1
    if last: print('  ..',last,n)
