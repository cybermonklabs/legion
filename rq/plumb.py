# plumb.py <main commit> <head> <last merged main>: merge main into the head without a working copy, and print the merge commit
import subprocess,sys,re
G="/legion/repos/github.com/cybermonklabs/legion"; new,head,old=sys.argv[1:4]
P="packages/envoy/internal/dispatch/"
def git(*a,inp=None,ok=(0,)):
    r=subprocess.run(["git","-C",G,*a],input=inp,capture_output=True)
    if r.returncode not in ok: sys.exit(f"git {a[0]}: {r.stderr.decode()[:600]}")
    return r.stdout.decode()
show=lambda c,p: git("show",f"{c}:{p}")
out=git("merge-tree","--write-tree","--name-only",new,head,ok=(0,1)); tree=out.split("\n")[0]
conf=sorted(set(re.findall(r"^CONFLICT .* in (\S+)$",out,re.M))|set(re.findall(r"^CONFLICT \(modify/delete\): (\S+)",out,re.M)))
print("conflicts:",*conf)
def lines_of(p):
    """git's three-way merge, with both sides of a conflict kept, less the lines that this branch deletes"""
    import tempfile
    o,m,h=(show(c,p) for c in (old,new,head)); names=[]
    for text in (m,o,h):
        f=tempfile.NamedTemporaryFile("w",dir="/legion/scratch/tmp/rq",delete=False); f.write(text); f.close(); names.append(f.name)
    t=subprocess.run(["git","merge-file","-p","--union",*names],capture_output=True,text=True).stdout.split("\n")
    import os
    for n in names: os.unlink(n)
    ol,hl=o.split("\n"),h.split("\n"); gone={l for l in ol if l not in hl}
    return "\n".join(l for l in t if l not in gone)
fixed={}
for p in conf:
    if p==P+"docs/BUILD.bazel": fixed[p]=lines_of(p)
    elif p==P+"store/testdata/lock_form_migrations.txt":
        o,m,h=(show(c,p).split("\n") for c in (old,new,head)); top=[l for l in m if l.startswith("#") or not l]
        mine=[l for l in h if l not in o]; body=sorted(set(l for l in m if l and not l.startswith("#"))|set(mine))
        was=[l for l in m if l and not l.startswith("#")]; assert was==sorted(was),"main's list is not sorted"
        i=next(k for k,l in enumerate(m) if l and not l.startswith("#")); fixed[p]="\n".join(m[:i]+body+[""])
    elif p==P+"docs/window_membership_repair_test.go":
        t=show(new,p); a="\tdatabase := storetest.OpenThrough(t, 20261230225300)\n"; h=show(head,p); i=h.index(a)+len(a); j=h.index("\tservice := blockIndexServiceOn",i); mine=h[i:j]
        k=t.index("func TestWindowMembershipRepairEndsAfterTheOlderTriggersStop"); k=t.index(a,k)+len(a); fixed[p]=t[:k]+mine+t[k:]
    elif p==P+"store/migration_locks_test.go":
        t,h,o=show(new,p),show(head,p),show(old,p)
        i=h.index('\t\t"20270101050000_'); j=h.index('\n\t\t},\n',h.index('\t\t"20270101050009_'))+6; mine=h[i:j]
        rest=h[:i]+h[j:]; print("this branch's other edits of the lock test:",rest!=o); open("/legion/scratch/tmp/rq/rest.go","w").write(rest); open("/legion/scratch/tmp/rq/old.go","w").write(o); open("/legion/scratch/tmp/rq/new.go","w").write(t)
        t=subprocess.run(["git","merge-file","-p","/legion/scratch/tmp/rq/new.go","/legion/scratch/tmp/rq/old.go","/legion/scratch/tmp/rq/rest.go"],capture_output=True,text=True,check=True).stdout
        k=t.index('\t\t"20261231202300_graph_edges_block_membership": {'); k=t.index('\n\t\t},\n',k)+6; fixed[p]=t[:k]+mine+t[k:]
    else: sys.exit(f"STOP: {p} needs a hand")
if fixed:
    listing=git("ls-tree","-r","-z",tree).split("\0"); mode={l.split("\t",1)[1]:l.split(" ")[0] for l in listing if l}
    import os,tempfile
    env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir="/legion/scratch/tmp/rq"))
    run=lambda *a,inp=None: subprocess.run(["git","-C",G,*a],input=inp,capture_output=True,env=env,check=True).stdout.decode().strip()
    run("read-tree",tree)
    for p,t in fixed.items():
        assert "<<<<<<<" not in t and ">>>>>>>" not in t
        if p.endswith(".go"):
            r=subprocess.run(["gofmt","-l"],input=t.encode(),capture_output=True); assert not r.stdout and not r.returncode,(p,r.stderr.decode()[:400])
        b=run("hash-object","-w","--stdin",inp=t.encode()); run("update-index","--add","--cacheinfo",f"{mode[p]},{b},{p}")
    tree=run("write-tree"); os.unlink(env["GIT_INDEX_FILE"])
bad=subprocess.run(["git","-C",G,"grep","-lE","^(<<<<<<<|>>>>>>>) ",tree,"--",*[p for p in conf]],capture_output=True).stdout.decode() if conf else ""
assert not bad,bad
msg=f"Merge main into legion/INFRA-10507.ref-queues\n\nConflicts: {', '.join(conf) or 'none'}. Both sides stand: the edits of\nmain, and the lines of this branch beside them.\n\nOmp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b\nLegion-Role: implementer\n"
print("merge",git("commit-tree",tree,"-p",head,"-p",new,inp=msg.encode()).strip())
