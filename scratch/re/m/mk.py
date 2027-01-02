import os,re,subprocess,sys
G=["git","--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"]
def g(*a,inp=None,env=None,raw=False):
    r=subprocess.run(G+list(a),input=inp,capture_output=True,env={**os.environ,**(env or {})})
    if r.returncode not in (0,1): sys.exit(f"{a}: {r.stderr.decode()}")
    return r.stdout if raw else r.stdout.decode().strip()
ID={"GIT_AUTHOR_NAME":"legion-implementer[bot]","GIT_AUTHOR_EMAIL":"343353655+legion-implementer[bot]@users.noreply.github.com"}
ID.update({k.replace("AUTHOR","COMMITTER"):v for k,v in ID.items()})
TR="\n\nOmp-Session: 01a2d4b6-0f64-75d6-ae5a-71feffdfbd9a\nLegion-Role: implementer\n"
IDX={"GIT_INDEX_FILE":os.environ["TMPDIR"]+"/re/m/index"}
def tree(base,files,removed=()):
    try: os.remove(IDX["GIT_INDEX_FILE"])
    except FileNotFoundError: pass
    g("read-tree",base,env=IDX)
    for path,data in files.items():
        blob=g("hash-object","-w","--stdin",inp=data)
        mode=(g("ls-tree",base,"--",path) or "100644 ").split()[0]
        g("update-index","--add","--cacheinfo",f"{mode},{blob},{path}",env=IDX)
    for path in removed: g("update-index","--force-remove",path,env=IDX)
    return g("write-tree",env=IDX)
def commit(t,parents,msg):
    a=["commit-tree",t]
    for p in parents: a+=["-p",p]
    return g(*a,"-m",msg+TR.rstrip("\n"),env=ID)
def merge(a,b):
    out=g("merge-tree","--write-tree","--name-only",a,b).split("\n")
    t=out[0]; conf=[]
    for l in out[1:]:
        if not l: break
        conf.append(l)
    return t,conf
def show(rev,path): return g("show",f"{rev}:{path}",raw=True)

def smalltree(base,files,removed=()):
    """A tree from base with files, without an index: lists and writes only the directories that change."""
    root={}
    for path,data in list(files.items())+[(p,None) for p in removed]:
        at=root; *dirs,name=path.split("/")
        for d in dirs: at=at.setdefault(d,{})
        at[name]=data
    def write(of,change):
        entries={}
        if of:
            for l in g("ls-tree","-z",of).split("\0"):
                if l: meta,name=l.split("\t",1); entries[name]=meta
        for name,data in change.items():
            if isinstance(data,dict):
                old=entries.get(name); sub=write(old.split()[2] if old else None,data)
                if sub: entries[name]=f"040000 tree {sub}"
                else: entries.pop(name,None)
            elif data is None: entries.pop(name,None)
            else:
                blob=g("hash-object","-w","--stdin",inp=data); mode=entries[name].split()[0] if name in entries else "100644"
                entries[name]=f"{mode} blob {blob}"
        if not entries: return None
        return g("mktree","-z",inp="".join(f"{m}\t{n}\0" for n,m in entries.items()).encode())
    return write(g("rev-parse",base+"^{tree}"),root)
tree=smalltree
