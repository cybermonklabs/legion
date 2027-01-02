import sys,difflib
def rd(p):
    d={};k=None
    for l in open(p,errors='replace'):
        if l.startswith('diff --git'): k=l.split(' b/')[-1].strip(); d[k]=[]
        elif k and l[0] in '+-' and not l.startswith(('---','+++')): d[k].append(l.rstrip("\n"))
    return d
a,b=rd(sys.argv[1]),rd(sys.argv[2]); print("files",len(a),len(b)); same=True
for k in sorted(set(a)|set(b)):
    if a.get(k)!=b.get(k):
        same=False; print("##",k)
        for l in difflib.unified_diff(a.get(k,[]),b.get(k,[]),lineterm="",n=0):
            if not l.startswith(("---","+++","@@")): print("  ",l[:500])
print("own patch identical" if same else "own patch differs as listed")
