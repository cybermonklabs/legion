"""safe.py <full head> <full earlier head> <directory of its list> <directory to write>: the labels of an earlier head's list that surely exist at the head (tests.txt and the tag files), and the others (aside.txt). A label is sure where its package's BUILD file and the .bzl files it loads from outside //bazel are the same, or where the rule it comes from has the same attributes but its lists of files, or its name stands as a string in the new BUILD file."""
import os,re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,A,O,D=sys.argv[1:5]; C=W+'/trial'; os.makedirs(D,exist_ok=True)
run=lambda *a,i=None:subprocess.run(['git','-C',C,*a],input=i,capture_output=True,check=True).stdout
def tree(r): return {l.split('\t',1)[1]:l.split()[2] for l in run('ls-tree','-r',r).decode().split('\n') if l}
a,b=tree(A),tree(H); L=[x.strip() for x in open(O+'/tests.txt') if x.strip()]
want=sorted({t[f] for t in(a,b) for f in t if f.endswith(('BUILD.bazel','BUILD','.bzl'))}); out=run('cat-file','--batch',i='\n'.join(want).encode()+b'\n'); T={}; i=0
for _ in want:
    j=out.index(b'\n',i); h,_,n=out[i:j].split(); n=int(n); T[h.decode()]=out[j+1:j+1+n].decode(errors='replace'); i=j+2+n
bf=lambda t,p:next((f for f in((p+'/' if p else '')+'BUILD.bazel',(p+'/' if p else '')+'BUILD') if f in t),None)
def rules(s):
    o={}
    for m in re.finditer(r'^([a-z_0-9]+)\(\n(.*?)^\)',s,re.M|re.S):
        n=re.search(r'^    name = "([^"]+)"',m[2],re.M)
        if not n: continue
        k=[]; skip=False
        for l in m[2].split('\n'):
            if re.match(r'    (srcs|deps|data|embed|embedsrcs|x_defs) = [\[(]?.*[\[(]$',l) or re.match(r'    (srcs|deps|data|embed|embedsrcs) = .*[\[({]$',l): skip=True; continue
            if skip:
                if re.match(r'    [\])}]',l): skip=False
                continue
            if not re.match(r'    (srcs|deps|data|embed|embedsrcs|visibility|deadline|size|timeout|tags) =',l): k.append(l.split('  #')[0])
        o[n[1]]=(m[1],'\n'.join(k))
    return o
def keys(s): return sorted(set(re.findall(r'"([A-Za-z0-9_.-]+)": *[\[{(]|name = "([^"]+)"',s)))
def bzls(t,p,s): return [ (q or p)+'/'+f if (q or p) else f for q,f in((m[1][2:] if m[1].startswith('//') else '',m[2]) for m in re.finditer(r'load\(\s*"([^":]*):([^"]+\.bzl)"',s)) ]
sure,aside,why={},[],{}
for x in L:
    p,n=x[2:].split(':'); fa,fb=bf(a,p),bf(b,p); r=None
    if not fa or not fb: r='no BUILD file'
    else:
        sa,sb=T[a[fa]],T[b[fb]]; loc=[f for f in bzls(b,p,sb) if not f.startswith('bazel/')]
        moved=[f for f in loc if a.get(f)!=b.get(f)]
        if any(f not in a or f not in b or keys(T[a[f]])!=keys(T[b[f]]) for f in moved): r='a .bzl it loads names other targets'
        elif sa!=sb:
            ra,rb=rules(sa),rules(sb); base=max((k for k in ra if n==k or n.startswith(k+'_')),key=len,default=None)
            if base and rb.get(base)==ra[base]: pass
            elif re.search(r'_gofmt_test$',n) and ('go_library(' in sb or 'go_test(' in sb or 'go_binary(' in sb): pass
            elif f'"{n}"' in sb: pass
            else: r='its rule changed'
    if r: aside.append(x); why.setdefault(r,[]).append(x)
    else: sure[x]=1
open(D+'/tests.txt','w').write(''.join(x+'\n' for x in L if x in sure)); open(D+'/aside.txt','w').write(''.join(x+'\n' for x in aside))
for k in('requires-docker','requires-userns','exclusive'):
    open(f'{D}/{k}.txt','w').write(''.join(x for x in open(f'{O}/{k}.txt') if x.strip() in sure))
print('sure',len(sure),'aside',len(aside),{k:(len(v),v[:4]) for k,v in why.items()})
if len(sys.argv)>5:
    t={x.strip() for x in open(sys.argv[5]) if x.strip()}; g=[x for x in sure if x not in t]; print('AGAINST THE TRUE LIST: sure but gone',len(g),g[:20],'| not predicted',len(t-set(sure)))
