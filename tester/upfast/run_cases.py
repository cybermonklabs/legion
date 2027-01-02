
import json,os,re,subprocess,sys,glob
ROOT=os.getcwd(); HERE=sys.argv[1]; PART=sys.argv[2]; BZL=os.environ['BZL']; S='packages/envoy/internal/dispatch/store/storetest/'
T='//packages/envoy/internal/dispatch/store/storetest:storetest_test'
T6=['TestTheTransportSessionOwnerFunctionsPassTheirCatalogueProofs', 'TestTheOwnerFunctionCatalogueFailsAnIdTextWholeLookup', 'TestTheOwnerFunctionCatalogueFailsAListedCallThatFindsNoRow', 'TestAnUnlistedOwnerFunctionFailsBothTheCatalogueAndProcessEnd', 'TestAStatementIsNotToldThatTheViewersListReadsEachProject', 'TestAListedOwnerFunctionFailsProcessEndOnAFullReadArgumentAndDefersOnlyApprovedReasons']
def sh(*a): return subprocess.run(a,cwd=ROOT,capture_output=True,text=True)
LOGS=sh(BZL,'info','--config=ci','bazel-testlogs').stdout.strip()
def run(*extra):
    r=sh(BZL,'test','--config=ci','--nocache_test_results','--test_output=errors',*extra,T); log=''
    fs=glob.glob(LOGS+'/'+T[2:].replace(':','/')+'/**/test.log',recursive=True)
    for f in fs: log+=open(f,errors='replace').read()
    return r.returncode,log,re.sub(r'\x1b\[[0-9;]*m','',r.stdout+r.stderr)
def times(log): return {m[0]:(m[1],float(m[2])) for m in ((x[1],x[0],x[2]) for x in re.findall(r'--- (PASS|FAIL): (\S+) \(([0-9.]+)s\)',log))}
def clean(): sh('git','checkout','-q','-f','--','.'); 
if PART=='times':
    for i in range(4):
        code,log,out=run(); t=times(log); top=sorted(((v[1],k) for k,v in t.items() if '/' not in k),reverse=True)[:6]
        print(f'## whole shard, run {i+1}: exit {code}', re.findall(r'Test duration: \S+',log), [x for x in re.findall(r'.*cap \d+ s.*',log)]); 
        for n in T6: print('   ',n,t.get(n))
        print('    slowest:',top,flush=True)
        if code: print(out[-3000:])
    sys.exit()
open(ROOT+'/'+S+'zz_old_form_test.go','w').write(open(HERE+'/old_form.go.txt').read())
b=open(ROOT+'/'+S+'BUILD.bazel').read(); a='        "write_oracle_hooks_test.go",\n'; assert b.count(a)==1; open(ROOT+'/'+S+'BUILD.bazel','w').write(b.replace(a,a+'        "zz_old_form_test.go",\n'))
pat='^('+'|'.join(T6+[t.replace('Test','TestOldForm',1) for t in T6])+')$'
breaks=json.load(open(HERE+'/breaks.json')); names=sorted(breaks); k=int(PART); names=['none']+names[k::2]
for n in names:
    saved=None
    if n!='none':
        f,x,y=breaks[n]; p=ROOT+'/'+S+f; saved=open(p).read(); assert saved.count(x)==1,n; open(p,'w').write(saved.replace(x,y))
    code,log,out=run('--test_arg=-test.run='+pat,'--test_arg=-test.v'); t=times(log)
    print(f'## break {n}: exit {code}; ran {len([1 for q in t if "/" not in q])} tests')
    if not t: print(out[-4000:])
    for q in T6:
        o=q.replace('Test','TestOldForm',1); so,sn=t.get(o),t.get(q)
        mark='' if so and sn and so[0]==sn[0] else '   <<< DIFFERENT'
        print(f'    old {so} new {sn} {q}{mark}')
        for w in (o,q):
            subs=sorted(z.split("/",1)[1][:60]+' '+t[z][0] for z in t if z.startswith(w+'/'))
            if subs: print('        ',('old' if w==o else 'new'),subs)
    for l in re.findall(r'.*(?:request_indexes_test|zz_old_form_test)\.go:\d+: (?!storetest: dispatch_test).*',log)[:10]: print('      ',l.strip()[:330])
    sys.stdout.flush()
    if saved is not None: open(p,'w').write(saved)
