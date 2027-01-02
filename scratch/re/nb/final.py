import os, sys
R=os.environ["TMPDIR"]+"/re/"
exec(open(R+"m/mk.py").read())
B=open(R+"nb/base").read().strip(); H=open(R+"m/head").read().strip(); SPLICE="979062bfb6"
msg=open(R+"nb/message").read().rstrip("\n")
files={f:open(R+"w/"+f,"rb").read() for f in open(R+"nb/files.now").read().split()}
parent=open(R+"nb/final").read().strip() if os.path.exists(R+"nb/final") else B
t=tree(B,files)
assert not [l for l in g("ls-tree","-r","--name-only",t,"packages/envoy/internal/dispatch/doctext").split("\n") if "splice" in l]
c=commit(t,[parent],msg); print("final",c)
if "--write" in sys.argv: open(R+"nb/final","w").write(c)
n=g("merge-tree","--write-tree","--name-only",c,SPLICE).split("\n")
if len(n)>1 and n[1]: print("conflicts with splice:",n[1:]); sys.exit(1)
x=commit(n[0],[H,c],"merge the editor's reading with infra-8402/splice, for the branches that need both (INFRA-8402)"); print("next",x)
open(R+"nb/next","w").write(x)
