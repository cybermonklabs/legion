import json,sys,os,subprocess,threading,queue,time,re,shutil
root=os.getcwd(); out='/work/out/mut'; os.makedirs(out,exist_ok=True)
muts=[]
for f in sys.argv[2:]: muts+=json.load(open(f))
workers=int(sys.argv[1])
def run_test(tree,t,log):
    if t.startswith('go:'):
        _,pkg,rx=t.split(':',2)
        cmd=['go','test','-count=1','-timeout','600s','./'+pkg,'-run',rx]; cwd=tree+'/packages/daemon'
    else:
        parts=t.split('/'); cwd=tree+'/'+'/'.join(parts[:2]); cmd=['bun','test','--timeout=60000','--preload','@legion/test-fixtures/row-deadline','./'+'/'.join(parts[2:])]
    t0=time.time()
    try: p=subprocess.run(cmd,cwd=cwd,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,timeout=700,env=dict(os.environ,TMPDIR=tree+'-tmp'))
    except subprocess.TimeoutExpired as e: return 'timeout',time.time()-t0,''
    s=p.stdout.decode(errors='replace'); open(log,'w').write(s)
    fails=[l[:200] for l in s.split('\n') if re.match(r'\(fail\)|\s*--- FAIL',l)]
    return ('pass' if p.returncode==0 else 'fail'),time.time()-t0,fails[:4]
q=queue.Queue(); base={}; res={}; lock=threading.Lock()
tests=sorted({t for m in muts for t in m['tests']})
for t in tests: q.put(('base',t))
def worker(i):
    tree=f'/work/mut{i}'
    subprocess.run(['cp','-al',root,tree],check=True); os.makedirs(tree+'-tmp',exist_ok=True)
    while True:
        try: kind,x=q.get_nowait()
        except queue.Empty: return
        if kind=='base':
            r=run_test(tree,x,f"{out}/base-{re.sub('[^A-Za-z0-9]+','-',x)[:120]}.log")
            with lock: base[x]=r; print('BASE',r[0],round(r[1]),x,r[2],flush=True)
        else:
            m=x; p=tree+'/'+m['file']; src=open(p).read()
            if src.count(m['old'])!=1:
                with lock: print('BAD',m['id'],src.count(m['old']),flush=True)
                continue
            os.remove(p); open(p,'w').write(src.replace(m['old'],m['new']))
            rs=[]
            for t in m['tests']:
                if base.get(t,('?',))[0]!='pass': rs.append((t,'base-'+str(base.get(t,('?',))[0]),0,[])); continue
                r=run_test(tree,t,f"{out}/{m['id']}-{re.sub('[^A-Za-z0-9]+','-',t)[-60:]}.log"); rs.append((t,)+tuple(r))
                if r[0]!='pass': break
            os.remove(p); open(p,'w').write(src)
            caught=[r for r in rs if r[1] in('fail','timeout')]
            with lock:
                res[m['id']]=rs
                print('CAUGHT' if caught else 'SURVIVED',m['id'],'|',(caught[0][0],caught[0][1],caught[0][3]) if caught else [(r[0].split('/')[-1],r[1]) for r in rs],flush=True)
def phase():
    ts=[threading.Thread(target=worker,args=(i,)) for i in range(workers)]
    [t.start() for t in ts]; [t.join() for t in ts]
phase()
for i in range(workers): shutil.rmtree(f'/work/mut{i}',ignore_errors=True)
for m in muts: q.put(('mut',m))
phase()
json.dump({'base':base,'res':res},open(out+'/result.json','w'),indent=1)
