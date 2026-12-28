"""ab550e.py <proof dir>: c-burst's rounds at both commits: medians, spread, failures, and what the probes noted during each slow round."""
import glob,re,statistics as st,sys,os
P=sys.argv[1]; ms=lambda s:float(s[:-2]) if s.endswith('ms') else float(s[:-2])/1000 if s.endswith('µs') else float(s[:-1])*1000
def sec(h): a,b,c=h.split(':'); return int(a)*3600+int(b)*60+float(c)
jit=[(sec(l.split()[0]),l.split()[1],int(l.split()[2])) for l in open(P+'/jitter.txt') if len(l.split())==3]
pg=[]
for l in open(P+'/pg-slow.txt',errors='replace'):
    f=l.rstrip('\n').split('|')
    if len(f)>=7 and re.match(r'\d\d:',f[0]): pg.append((sec(f[0]),f[1],f[2]+'/'+f[3],float(f[4]),f[5],f[6]))
R={}
for f in sorted(glob.glob(P+'/*-*-*.txt')):
    m=re.match(r'(alone|group)-(\d+)-(new|old)\.txt$',os.path.basename(f))
    if not m: continue
    s=open(f,errors='replace').read(); t=re.findall(r'T\(1\)=(\S+) T\(50\)=(\S+) T\(200\)=(\S+) T\(200\)-T\(50\)=(\S+)',s)
    fails=re.findall(r'^--- FAIL: (\S+)',s,re.M); h=re.findall(r'took the publisher hold .*?started=\S+T(\d\d:\d\d:\d\d\.\d+)',s)
    R.setdefault((m[1],m[3]),[]).append((int(m[2]),[ms(x) for x in t[-1][:3]] if t else None,fails,len(re.findall(r'^--- PASS',s,re.M)),s))
for k in sorted(R):
    v=[x for x in R[k] if x[1]]; print('==',*k,'rounds',len(R[k]),'with times',len(v),'c-burst failed',sum('TestACommitOfMany' in ' '.join(x[2]) for x in R[k]),'other failures',[(x[0],[f for f in x[2] if 'TestACommitOfMany' not in f]) for x in R[k] if any('TestACommitOfMany' not in f for f in x[2])])
    for i,n in enumerate((1,50,200)):
        a=sorted(x[1][i] for x in v)
        if a: print(f'   T({n}): median {st.median(a):.0f} ms, p10 {a[len(a)//10]:.0f}, p90 {a[-1-len(a)//10]:.0f}, max {a[-1]:.0f}')
    w=max(v,key=lambda x:x[1][2],default=None)
    if w: print('   worst round',w[0],['%.0f'%x for x in w[1]])
print('== rounds where a size lost 300 ms or more, or that failed, and what the probes saw between that size\'s take of the hold and its end')
for k in sorted(R):
    med=[st.median(x[1][i] for x in R[k] if x[1]) for i in range(3)] if any(x[1] for x in R[k]) else None
    for n,t,fails,_,s in R[k]:
        if not t or not (any('TestACommit' in f for f in fails) or any(t[i]-med[i]>300 for i in range(3))): continue
        print(*k,n,['%.0f'%x for x in t],fails[:3])
        b=s[s.find('=== RUN   TestACommitOfMany'):]; takes=[sec(x) for x in re.findall(r'took the publisher hold .*?started=\S+?T(\d\d:\d\d:\d\d\.\d+)',b)][:3]
        for i,a in enumerate(takes):
            if t[i]-med[i]<=300: continue
            z=a+t[i]/1000+.5; print('   size',(1,50,200)[i],'pauses',[(j[1],j[2]) for j in jit if a-.2<=j[0]+0<=z][:8]); 
            q={}
            for p in pg:
                if a-.2<=p[0]<=z: q[(p[1],p[5][:60])]=max(q.get((p[1],p[5][:60]),(0,''))[0],p[3]),p[2],p[4]
            for kk,vv in sorted(q.items(),key=lambda x:-x[1][0])[:5]: print('      statement %.0f ms %s %s | %s'%(vv[0],vv[1],vv[2],kk[1]))
print('== all pauses over 200 ms:',len([j for j in jit if j[2]>200]),sorted({(j[1]) for j in jit}))
for j in sorted(jit,key=lambda x:-x[2])[:10]: print('  ','%02d:%02d:%06.3f'%(j[0]//3600,j[0]%3600//60,j[0]%60),j[1],j[2])
