import json,sys,collections
sys.path.insert(0,'/legion/scratch/tmp/pw/bundle'); from judge import same
a={}; 
for l in open('wrong-head.jsonl'):
    r=json.loads(l); k=(r['id'],r['md']); assert k not in a or a[k]['v']==r['v'],k; a[k]=r
c=collections.Counter(); left=[]
for l in open(sys.argv[1]):
    r=json.loads(l); o=a[r['id'],r['md']]; v=same(r.get('pm'),r.get('wback')); c[(o['v'],'->',v)]+=1
    if v!='same' and '>' in r['md']: left.append((len(r['md']),r['md'],r.get('w'),v,o['w']==r.get('w')))
print(c); left.sort(key=lambda x:x[0]); json.dump(left,open('left.json','w'))
print(len(left),'left with a >')
