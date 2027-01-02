import subprocess,sys,os,re,tempfile
G='/legion/repos/github.com/cybermonklabs/legion/.git'
HERE='/legion/scratch/tmp/r8402'
TR="Omp-Session: 01a2d50f-5f1d-71d4-9800-acccaa659167\nLegion-Role: implementer\n"
def git(*a,check=True,inp=None,env=None):
    p=subprocess.run(['git','-C',G,'-c','merge.conflictStyle=diff3',*a],capture_output=True,input=inp,env={**os.environ,**(env or {})})
    if check and p.returncode: raise SystemExit(f"{a}: {p.stderr.decode()}")
    return p
HUNK=re.compile(rb'^<<<<<<< [^\n]*\n(.*?)^\|\|\|\|\|\|\| [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.S|re.M)
def lineset(s):
    def one(m):
        o,b,t=(x.split(b'\n')[:-1] for x in (m[1],m[2],m[3]))
        keep=[l for l in o if l in t or l not in b]+[l for l in t if l not in b and l not in o]
        return b''.join(l+b'\n' for l in sorted(keep))
    return HUNK.sub(one,s)
def alts(s):
    def one(m):
        a,b=m[1].split(b'\n')[:-1],m[3].split(b'\n')[:-1]
        if not m[2] and all(l.lstrip().startswith(b'- "') for l in a+b): return m[1]+b''.join(l+b'\n' for l in b if l not in a)
        if len(a)!=len(b): raise SystemExit('alts: lines differ')
        out=[]
        for x,y in zip(a,b):
            p=re.compile(rb'\(([a-z0-9/_-]+(?:\|[a-z0-9/_-]+)+)\)'); mx,my=p.search(x),p.search(y)
            if x==y: out.append(x); continue
            if not mx or not my or x[:mx.start()]!=y[:my.start()] or x[mx.end():]!=y[my.end():]: raise SystemExit('alts: shape')
            out.append(x[:mx.start()]+b'('+b'|'.join(sorted(set(mx[1].split(b'|'))|set(my[1].split(b'|'))))+b')'+x[mx.end():])
        return b''.join(l+b'\n' for l in out)
    return HUNK.sub(one,s)
ALTS={'packages/envoy/checks/subject-order/depguard.yml'}
def union(f,s):
    hs=list(HUNK.finditer(s))
    if not hs or any(m[2] for m in hs): return None
    if not f.endswith('.md') and not all(l.startswith((b'\t"',b'            - "')) for m in hs for l in (m[1]+m[3]).split(b'\n') if l): return None
    return HUNK.sub(lambda m:m[1]+m[3],s)
def is_lines(f): return f in ('bun.lock','packages/proof-editor/package.json') or f.endswith(('BUILD.bazel','pmdoc_test.tsv','bazel/test-case-exceptions.tsv'))
cur=git('rev-parse',sys.argv[1]).stdout.decode().strip()
for b in sys.argv[2:]:
    ref=b if re.fullmatch('[0-9a-f]{40}',b) else 'refs/r8402/'+b
    r=git('rev-parse',ref).stdout.decode().strip()
    if git('merge-base','--is-ancestor',r,cur,check=False).returncode==0:
        print('already',b,r[:12]); continue
    p=git('merge-tree','--write-tree','--name-only','--messages',cur,r,check=False)
    out=p.stdout.decode(); tree=out.split('\n',1)[0]; note=''
    rd=f"{HERE}/res/{b.replace('/','_')}"
    extra=[os.path.relpath(os.path.join(d,x),rd) for d,_,xs in os.walk(rd) for x in xs]
    if p.returncode or extra:
        files=[l for l in out.split('\n\n',1)[0].split('\n')[1:] if l]
        files+=[x for x in extra if x not in files]
        left=[]; fixed=[]
        for f in files:
            own=f"{HERE}/res/{b.replace('/','_')}/{f}"
            if os.path.exists(own): fixed.append((f,open(own,'rb').read()))
            elif f.endswith('pmdoc/testdata/fixtures.json'): fixed.append((f,HUNK.sub(lambda m:m[1],git('show',f'{tree}:{f}').stdout))); print('GENERATE AGAIN',f)
            elif is_lines(f): fixed.append((f,lineset(git('show',f'{tree}:{f}').stdout)))
            elif f in ALTS: fixed.append((f,alts(git('show',f'{tree}:{f}').stdout)))
            else:
                u=union(f,git('show',f'{tree}:{f}').stdout)
                if u is None: left.append(f)
                else: fixed.append((f,u)); print('union',f)
        if left:
            print('CONFLICT',b,r[:12],'tree',tree); print('left:',left); print(out.split('\n\n',1)[1][-3000:]); break
        idx=tempfile.mktemp(dir=HERE); e={'GIT_INDEX_FILE':idx}
        git('read-tree',tree,env=e)
        for f,c in fixed:
            mode=(git('ls-tree',tree,f).stdout.decode().split() or ['100644'])[0]
            blob=git('hash-object','-w','--stdin',inp=c).stdout.decode().strip()
            git('update-index','--add','--cacheinfo',f'{mode},{blob},{f}',env=e)
        tree=git('write-tree',env=e).stdout.decode().strip(); os.unlink(idx)
        note='Resolved by hand: '+', '.join(files)+'.\n\n'
    cur=git('commit-tree',tree,'-p',cur,'-p',r,'-m',f"joined: take {b} at {r}\n\n{note}Never merges: the joined branch of INFRA-8402.\n\n{TR}").stdout.decode().strip()
    print('ok',b,r[:12],'->',cur[:12],note.strip())
print('HEAD',cur); open(HERE+'/joined.head','w').write(cur)
