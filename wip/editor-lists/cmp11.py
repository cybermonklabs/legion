import json,collections,sys
a={r['id']:r for r in map(json.loads,open('grid.base'))}; b={r['id']:r for r in map(json.loads,open(sys.argv[1]))}
c=collections.Counter(); left=collections.defaultdict(list); hurt=[]
for k,r in a.items():
    h=b[k]; w=k.split('/')
    c[('right' if r['ok'] else 'wrong')+' -> '+('right' if h['ok'] else 'wrong')+('' if r['w']==h['w'] else ', bytes changed')]+=1
    if not h['ok']: left[w[0]+' '+w[2]+w[3]].append(w[1])
    if r['ok'] and r['w']!=h['w']: hurt.append(k)
print(dict(c)); print('hurt',len(hurt),hurt[:12])
[print(len(v),k,' '.join(v)) for k,v in left.items()]
