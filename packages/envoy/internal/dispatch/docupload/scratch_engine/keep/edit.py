def edit(p,pairs):
    s=open(p).read()
    for a,b,*n in pairs:
        n=n[0] if n else 1
        assert s.count(a)==n,(p,s.count(a),a); s=s.replace(a,b)
    open(p,"w").write(s)
