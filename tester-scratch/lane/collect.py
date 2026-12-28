"""collect.py <8 digits>: one line for each part that has ended (run, tests, passed, red, minutes, CPUs), every red or missing label by name; reads each part's own log and, once fetched, its build events."""
import glob,json,os,re,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); L=f'{W}/lane/{sys.argv[1]}'; tot=[0,0,0]; red=[]; runs=[]; cpus=lambda p:16 if sys.argv[1]=='70242d50' or p in('01','02','09','11','03') else 8
clean=lambda s:re.sub('\x1b\\[[0-9;]*[A-Za-z]|[\x00-\x08\x0e-\x1f]','',s)
for f in sorted(glob.glob(L+'/parts/*.txt')):
    p=os.path.basename(f)[:-4]; labs=[x.strip() for x in open(f)]; tot[0]+=len(labs); g=f'{L}/logs/{p}'
    if not os.path.exists(g+'.launch') or not re.search(r'^exit \d+',open(g+'.launch').read().split('\n')[-2] if open(g+'.launch').read().count('\n')>1 else ''): continue
    t=clean(open(g+'.log',errors='replace').read()); run=re.search(r'(\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4})',t+open(g+'.launch').read()); st={}
    for m in re.finditer(r'^(//\S+)\s+(\(cached\) )?(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS|FAILED TO BUILD|INCOMPLETE|SKIPPED)\b[^\n]*',t,re.M): st[m[1]]=m[3]
    ok=[x for x in labs if st.get(x)=='PASSED']; no=[(x,st.get(x,'no result')) for x in labs if st.get(x)!='PASSED']; u=re.search(r'usage: (\d+) s, mean ([\d.]+) cores, busiest minute ([\d.]+) cores, memory peak ([\d.]+ \w+)',t); d=re.search(r'disk: ([^\n]*)',t)
    tot[1]+=len(ok); tot[2]+=len(no); red+=[(p,*x) for x in no]; runs.append((run or ['?'])[0])
    print(f"part {p}: {runs[-1]} | {len(labs)} tests, {len(ok)} passed, {len(no)} not | {int(u[1])/60:.1f} min, {cpus(p)} CPUs (mean {u[2]}, busiest minute {u[3]}), {u[4]} | {open(g+'.launch').read().split(chr(10))[-2]}" if u else f"part {p}: {runs[-1]} | {len(ok)} passed, {len(no)} not | no usage line")
print('TOTAL',tot[0],'passed',tot[1],'not passed',tot[2],'| parts ended',len(runs)); [print('RED',*x) for x in red[:60]]
