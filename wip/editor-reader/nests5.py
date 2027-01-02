# nests5.py <out> : a definition and a paragraph that the server writes as nothing in one item, with a block between and after them
import itertools,json,sys
src=open('nests.py').read().split('n=0')[0].replace('import itertools,json,sys','')
exec(src)
K["c"]="```\nc\n```"
B=("","h","hr","c","q","p","ul","t","n","f")
U={"e":"[](/a)","eb":"[\\\n](/a)"}
n=0
with open(sys.argv[1],"w") as f:
    for b,u,c,sep,(pn,p),(an,t) in itertools.product(B,U,B,("\n","\n\n"),PLACE.items(),AFTER.items()):
        for first in(0,1):
            m=[K[b]] if b else []
            parts=["[x]: /u"]+m+[U[u]]+([K[c]] if c else []) if first==0 else m+[U[u]]+([K[c]] if c else [])+["[x]: /u"]
            f.write(json.dumps({"id":f"{b or '_'}.{u}.{c or '_'}.{len(sep)}{first}.{pn}.{an}","md":p(ind(sep.join(parts),"- ","  ")+t)})+"\n"); n+=1
print(n)
