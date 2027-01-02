import json, itertools, sys
pres=[" ","  ","   ","\t","    ","     ","\n","\n ","\n  ","\n   ","\n    ","\n\t","\n  \t"," \n  ","  \n  ","   \n  ","\t\n  ","  \n   ","\n      "]
boxes=["[x]","[ ]","[\n]","[\n  ]","[\n   ]","[\n ]","[\t]","[  ]","[\n\t]","[ \n]","[\n> ]"]
afters=[" a","\ta","  a","\na"," \na","  \na","\n  a","\n    a",""," ","\n","\n\na"," \\\na","a","\\"]
n=0
with open(sys.argv[1],"w") as f:
    for m,p,b,a in itertools.product(["-","1."],pres,boxes,afters):
        t=m+p+b+a
        if m=="1." : t=t.replace("\n  ","\n   ")
        for w in ("","> ","- "):
            if w=="- ":
                u="- c\n"+"\n".join("  "+l if l else l for l in t.split("\n")) 
            else: u="\n".join(w+l for l in t.split("\n"))
            f.write(json.dumps({"id":f"e21-{n}","md":u})+"\n"); n+=1
print(n)
