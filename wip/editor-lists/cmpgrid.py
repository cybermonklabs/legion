import json,sys,collections
L=lambda p:{r['id']:r for r in map(json.loads,open(p))}
a,b=L(sys.argv[1]),L(sys.argv[2]); c=collections.Counter(); hurt=[]
for k,r in a.items():
    h=b[k]; ch='' if r['w']==h['w'] else ', bytes changed'
    c[('right' if r['ok'] else 'wrong')+' -> '+('right' if h['ok'] else 'wrong')+ch]+=1
    if r['ok'] and ch: hurt.append(k)
for k,n in c.items(): print(n,k)
print('hurt',len(hurt))
for k in hurt[:15]: print(k,json.dumps(a[k]['t']),json.dumps(a[k]['w']),json.dumps(b[k]['w']))
