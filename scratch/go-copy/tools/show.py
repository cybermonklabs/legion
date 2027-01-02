import json,sys,os
sys.path.insert(0,os.path.dirname(os.path.abspath(__file__)))
import judge
def t(n):
    if n is None: return '∅'
    ty=n['type']; a={k:v for k,v in (n.get('attrs') or {}).items() if v not in (None,False,'') and k not in('blockId','level','label','listType','alignment')}
    if ty=='text':
        m=''.join('<'+m['type']+(':'+str(m['attrs'].get('href')) if m.get('attrs') and 'href' in m['attrs'] else '')+'>' for m in n.get('marks') or [])
        return m+json.dumps(n['text'])
    return ty+(json.dumps(a) if a else '')+'('+', '.join(map(t,n.get('content') or []))+')'
if __name__=='__main__':
    want=sys.argv[2:] 
    for r in judge.load(sys.argv[1]).values():
        if want and not any(r['id'].startswith(w) for w in want): continue
        print('##',r['id'],json.dumps(r['md']), 'REFUSED '+(r.get('gwriteerr') or '') if r.get('gwriteerr') else '', r.get('err') or '', r.get('roerr') or '')
        print('   pm  ',t(r.get('pm')))
        for k in ('ro','g','gdisplay','wback','ggw','gewback'):
            if k in r and t(r[k])!=t(r.get('pm')): print('   %-9s'%k,t(r[k]))
        print('   w ',json.dumps(r.get('w'))); 
        if r.get('gw')!=r.get('w'): print('   gw',json.dumps(r.get('gw')))
