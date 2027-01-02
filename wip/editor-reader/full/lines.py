# lines.py <rows> <rows> : the rows that differ, without reading the JSON of equal ones
import gzip,json,sys
from itertools import zip_longest
n=d=0
for a,b in zip_longest(gzip.open(sys.argv[1],'rb'),gzip.open(sys.argv[2],'rb')):
    n+=1
    if a!=b:
        d+=1; x,y=json.loads(a),json.loads(b); print(x['id']==y['id'],[k for k in x.keys()|y.keys() if x.get(k)!=y.get(k)],json.dumps(x['md'])[:200])
print(n,'rows',d,'differ')
