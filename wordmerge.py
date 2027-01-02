import re,subprocess,sys,os
d=os.environ["TMPDIR"]+"/ow/wm/"; G=["git","--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"]
base,ours,theirs,ws=sys.argv[1:5]
def show(c,f): return subprocess.run(G+["show",f"{c}:{f}"],capture_output=True,text=True,check=True).stdout
def tok(t): return "\n".join(x.replace("\n","\\n") for x in re.findall(r"\n|[ ]+|[^\s]+|\s",t))+"\n"
def det(t): return "".join(x.replace("\\n","\n") if x=="\\n" else x for x in t.split("\n")[:-1])
for f in sys.argv[5:]:
    for n,c in (("b",base),("o",ours),("t",theirs)): open(d+n,"w").write(tok(show(c,f)))
    r=subprocess.run(["git","merge-file","-p","--diff3","-L","OURS","-L","BASE","-L","MAIN",d+"o",d+"b",d+"t"],capture_output=True,text=True)
    out=r.stdout; n=out.count("<<<<<<< OURS")
    out=out.replace("<<<<<<< OURS\n","«O\n").replace("||||||| BASE\n","¦B\n").replace("\n=======\n","\n¦M\n").replace(">>>>>>> MAIN\n","»\n")
    text=det(out)
    open(os.path.join(ws,f),"w").write(text)
    print(f,"left",n)
    for m in re.finditer(r"«O(.*?)¦B(.*?)¦M(.*?)»",text,re.S):
        print("   line",text[:m.start()].count("\n")+1); print("     ours:",m.group(1)[:600]); print("     base:",m.group(2)[:600]); print("     main:",m.group(3)[:900])
