# nests4.py <out> : empty code blocks, and code with an empty line, beside a definition in an item, and in a callout in an item
import itertools,json,sys
src=open('nests.py').read().split('n=0')[0].replace('import itertools,json,sys','')
exec(src)
CO={"c0":"```\n```","c1":"```\n\n```","c2":"```\nx\n\ny\n```","c3":"~~~\n~~~"}
call=lambda s:':::callout{#c2 kind="note" title="N"}\n'+s+'\n:::'
n=0
with open(sys.argv[1],"w") as f:
    for c,o in itertools.product(CO,("X","Y","p","ue","q")):
        for sep,order,wrap,(pn,p),(an,t) in itertools.product(("\n","\n\n"),(0,1),("bare","call","in"),PLACE.items(),AFTER.items()):
            a,b=(CO[c],K[o]) if order==0 else (K[o],CO[c])
            s={"bare":a+sep+b,"call":call(a+sep+b),"in":call(CO[c])+sep+K[o] if order==0 else K[o]+sep+call(CO[c])}[wrap]
            f.write(json.dumps({"id":f"{c}.{o}.{len(sep)}{order}{wrap}.{pn}.{an}","md":p(ind(s,"- ","  ")+t)+"\n\n[x]"})+"\n"); n+=1
print(n)
