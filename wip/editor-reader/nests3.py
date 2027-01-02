# nests3.py <out> : pairs of blocks in an item that holds no definition, in a text that holds one elsewhere
import itertools,json,sys
src=open('nests.py').read().split('n=0')[0].replace('import itertools,json,sys','')
exec(src)
for k in("X","Y","ue","ud","u2"): del K[k]
K.update({"e":"[](/v)","eb":"[\\\n](/v)","b":"<b>x</b>","cm":"<!-- c -->","ht":"<div>\nx\n</div>","ck":"- [ ] l","s":"- l\n\n  m","ss":"- l\n\n- m"})
n=0
with open(sys.argv[1],"w") as f:
    for a,b in itertools.product(K,K):
        for sep,(pn,p),(an,t) in itertools.product(("\n","\n\n"),PLACE.items(),AFTER.items()):
            f.write(json.dumps({"id":f"{a}.{b}.{len(sep)}.{pn}.{an}","md":p(ind(K[a]+sep+K[b],"- ","  ")+t)+"\n\n[x]: /u"})+"\n"); n+=1
print(n)
