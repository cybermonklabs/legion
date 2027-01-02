import re,subprocess,os,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; HERE='/legion/scratch/tmp/r8402'
H=re.compile(rb'^<<<<<<< [^\n]*\n(.*?)(?:^\|\|\|\|\|\|\| [^\n]*\n.*?)?^=======\n(.*?)^>>>>>>> [^\n]*\n',re.S|re.M)
def show(rev,f): return subprocess.run(['git','-C',G,'show',f'{rev}:{f}'],capture_output=True,check=True).stdout
def put(b,f,c):
    p=f"{HERE}/res/{b.replace('/','_')}/{f}"; os.makedirs(os.path.dirname(p),exist_ok=True); open(p,'wb').write(c)
def pick(tree,f,how):
    it=iter(how); s=show(tree,f)
    def r(m):
        h=next(it)
        if h=='o': return m[1]
        if h=='t': return m[2]
        if h=='ot': return m[1]+m[2]
        if h=='to': return m[2]+m[1]
        return h(m) if callable(h) else h
    out=H.sub(r,s); assert next(it,None) is None; assert b'<<<<<<<' not in out
    return out
