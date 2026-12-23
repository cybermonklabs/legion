import pathlib, subprocess, sys
# usage: merge3.py <repo> <base> <ours> <theirs> <list> <outdir>
repo, base, ours, theirs, lst, out = sys.argv[1:7]
out = pathlib.Path(out); out.mkdir(parents=True, exist_ok=True)
def show(rev, p):
    r = subprocess.run(["git","-C",repo,"show",f"{rev}:{p}"], capture_output=True)
    return r.stdout if r.returncode == 0 else None
def is_comment(l):
    s = l.strip(); return s == "" or s.startswith("//") or s.startswith("#")
summary = []
for p in pathlib.Path(lst).read_text().split():
    n = p.replace("/", "_")
    b, o, t = show(base,p), show(ours,p), show(theirs,p)
    if o is None or t is None:
        summary.append((p, "modify/delete", "ours" if o is None else "main deleted")); continue
    for suf, data in (("base", b or b""), ("ours", o), ("theirs", t)):
        (out/f"{n}.{suf}").write_bytes(data)
    m = out/f"{n}.merged"; m.write_bytes(o)
    subprocess.run(["git","merge-file","--diff3","-L","ours","-L","base","-L","main",str(m),str(out/f"{n}.base"),str(out/f"{n}.theirs")], capture_output=True)
    lines = m.read_text().split("\n"); res=[]; i=0; code=0; auto=0
    while i < len(lines):
        if lines[i].startswith("<<<<<<< ours"):
            j=i+1; O=[]
            while not lines[j].startswith("||||||| base"): O.append(lines[j]); j+=1
            j+=1; B=[]
            while not lines[j].startswith("======="): B.append(lines[j]); j+=1
            j+=1; T=[]
            while not lines[j].startswith(">>>>>>> main"): T.append(lines[j]); j+=1
            if all(map(is_comment,O)) and all(map(is_comment,B)):
                res.extend(T); auto+=1
            else:
                res.extend(lines[i:j+1]); code+=1
            i=j+1
        else:
            res.append(lines[i]); i+=1
    m.write_text("\n".join(res))
    summary.append((p, f"auto={auto}", f"code={code}"))
for s in summary: print(*s)
