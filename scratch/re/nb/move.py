import os, re, subprocess
R=os.environ["TMPDIR"]+"/re/"; W=R+"w/"
exec(open(R+"m/mk.py").read())
M=open(R+"m/m3").read().strip(); B=open(R+"nb/base").read().strip()
t=open(R+"nb/work.merge").read().split("\n")[0]
ours=lambda m: m.group(1); theirs=lambda m: m.group(2)
C=r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n"
P="packages/envoy/cmd/dispatch/"
state=re.sub(C,ours,show(t,P+"startup_state.go").decode(),flags=re.S).replace("\teditorCode         *editorengine.Engine\n","")
subs=re.sub(C,ours,show(t,P+"subcommands.go").decode(),flags=re.S).replace("commandDocumentCodec(env)","envDocumentCodec(ctx, env)")
codec=show(t,P+"document_codec.go").decode()
a=codec.index("func refuseWithoutEditorCode"); b=codec.index("func startDocumentCodec")
codec=codec[:a]+codec[b:]+'''
func envDocumentCodec(ctx context.Context, env settingValues) (doctext.Codec, error) {
	on, err := settingOn(env, "DISPATCH_EDITOR_CODE")
	if err != nil {
		return nil, err
	}
	return commandDocumentCodec(ctx, on)
}
'''
fmt=lambda s: subprocess.run(["gofmt"],input=s,capture_output=True,text=True,check=True).stdout
files={P+"startup_state.go":fmt(state),P+"subcommands.go":fmt(subs),P+"document_codec.go":fmt(codec)}
for f,s in files.items(): assert "<<<<" not in s and "editorengine.Engine\n" not in s, f
n=tree(t,{f:s.encode() for f,s in files.items()})
open(R+"nb/ntree","w").write(n); print("tree",n)
raw=g("diff","--raw","--no-renames","--no-abbrev",M,n,"--",".dispatch/architecture","packages/proof-editor","packages/contracts","packages/envoy").split("\n")
cat=subprocess.Popen(G+["cat-file","--batch"],stdin=subprocess.PIPE,stdout=subprocess.PIPE)
wrote=gone=0
for l in raw:
    meta,p=l.split("\t"); _,mode,_,blob,st=meta.split()
    path=W+p; here=os.path.lexists(path)
    if st=="D":
        if here: os.remove(path); gone+=1
        continue
    if not here and not p.startswith(("packages/proof-editor/","packages/contracts/")): continue
    if mode=="120000": print("link",p); continue
    cat.stdin.write(blob.encode()+b"\n"); cat.stdin.flush()
    size=int(cat.stdout.readline().split()[2]); data=cat.stdout.read(size); cat.stdout.read(1)
    os.makedirs(os.path.dirname(path),exist_ok=True); open(path,"wb").write(data); wrote+=1
print("wrote",wrote,"removed",gone)
