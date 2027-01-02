"""newly.py <out.jsonl> <answers...>: the texts that Go stored as the page wrote them before and refuses as it writes them now"""
import json,sys,collections
c=collections.Counter(); out=open(sys.argv[1],'w')
for f in sys.argv[2:]:
    R=[json.loads(l) for l in open(f)]
    for a,b in zip(R[::2],R[1::2]):
        x=a['gewwriteerr'] or a['gewerr']; y=b['gewwriteerr'] or b['gewerr']
        if y and not x:
            why=y.split('(')[-1].rstrip(')') if 'reads back' in y else y
            c[(f,why)]+=1; out.write(json.dumps({'from':f,'id':b.get('id'),'before':a['w'],'now':b['w'],'right':b['right'],'error':y})+'\n')
for (f,k),n in sorted(c.items(),key=lambda t:(t[0][0],-t[1])): print(n,f,k[:170])
