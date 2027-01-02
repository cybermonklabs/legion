import re,subprocess,os,tempfile
B='/legion/scratch/tmp/t2/'; H='7e1b1453254b4752a930800cc2143b47887c701b'
def g(*a,env=None,inp=None):
    r=subprocess.run(['git','-C',B+'clone',*a],capture_output=True,text=True,env={**os.environ,**(env or {})},input=inp); return r.returncode,r.stdout,r.stderr
full={'81e8e197':g('rev-parse','81e8e1970b')[1].strip(),'337196df':g('rev-parse','337196dfa7')[1].strip()}
changed={c:set(g('diff','--name-only',f,H)[1].split()) for c,f in full.items()}
print({c:len(v) for c,v in changed.items()})
later=set()
for n in (10,11): later|={p[:-6] for p in os.listdir(f'{B}work/up24d{n}/patches')}
idx=B+'up/idx-carry'
S='packages/envoy/internal/dispatch/'
core=[S+'store/type_statements_test.go',S+'statements/',S+'graphstore/',S+'blockwire/',S+'store/storetest/storetest.go',S+'store/storetest/kinds',S+'refs/','.github/scripts/ci-required.py','packages/envoy/checks/graph-kinds/']
for c in full: print(c,'core files changed to head:',sorted(f for f in changed[c] if any(f.startswith(x) for x in core)))
seen={}
for c,ns in {'337196df':[6,7,8],'81e8e197':[1,2,3,4,5]}.items():
    for n in ns:
        for p in sorted(os.listdir(f'{B}work/up24d{n}/patches')):
            name=p[:-6]
            if name in later or name in seen: continue
            seen[name]=c
            t=open(f'{B}work/up24d{n}/patches/{p}').read()
            files=set(re.findall(r'^\+\+\+ b/(\S+)',t,re.M))|set(re.findall(r'^--- a/(\S+)',t,re.M))
            g('read-tree',H,env={'GIT_INDEX_FILE':idx})
            rc,o,e=g('apply','--cached','--check',f'{B}work/up24d{n}/patches/{p}',env={'GIT_INDEX_FILE':idx})
            hit=sorted(f.replace(S,'') for f in files if f in changed[c])
            if rc or hit: print(f'{name:28} {c} applies={"yes" if rc==0 else "NO "+e.strip()[:120]} changed since: {hit}')
print('cases that did not run at aad7e63e:',len(seen),{c:sum(v==c for v in seen.values()) for c in full})
os.path.exists(idx) and os.remove(idx)
