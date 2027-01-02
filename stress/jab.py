import re,glob,os
tot={}
for s in 'bh':
    for d in sorted(glob.glob(f'/legion/scratch/tmp/infra9913-rev-clean2/jab_{s}*')):
        p=d+'/all.log'
        if not os.path.exists(p): print(d[-2:],'no log'); continue
        t=re.sub(r'(?m)^[0-9]{4}-[0-9T:.Z-]+ ','',open(p,errors='replace').read())
        B=re.findall(r'(?m)^BATCH slow(\d+) whole .* exit (\d+) in (\d+)s: told (\d+) handed (\d+) LOST (\d+) .*unknown (\d+)',t)
        q=re.findall(r'(?m)^  seconds of quiet: median (\S+) longest (\S+)',t)
        slow={}
        for w,at,sec in re.findall(r'(?m)^W(\d+) SLOWCASE quiet began (\S+): seed \d+ after (\S+)',t):
            m=re.match(r'(?:(\d+)m)?([\d.]+)s',sec); v=60*int(m.group(1) or 0)+float(m.group(2)); h,mi,se=at.split(':'); slow.setdefault(w,[]).append((int(h)*3600+int(mi)*60+float(se)+v,v))
        joint={w:(len([v for _,v in x if v<55]),round(max([v for _,v in x if v<55] or [0]),1)) for w,x in slow.items() if len([v for _,v in x if v<55])>=5}
        r=re.search(r'\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}',open(d+'/all.out').read()); u=re.search(r'(?m)^legion-remote-test: usage: .*?busiest minute \S+',t)
        k=tot.setdefault(s,[0,0,0,0]); k[0]+=len(B); k[1]+=sum(int(b[5]) for b in B); k[2]+=len(joint); k[3]+=sum(250-int(b[3])-int(b[4]) for b in B)
        print(d[-2:],r and r.group(0),'tree',re.findall(r'(?m)^TREE (\S+)',t),'rounds',len(B),'bad exits',[b[0] for b in B if b[1]!='0'],'lost',sum(int(b[5]) for b in B),'medians',[x[0] for x in q],'longest',[x[1] for x in q],'JOINT',joint,'canary lines',len(re.findall(r'(?m)^CANARY',t)),u and u.group(0)[20:])
        for l in re.findall(r'(?m)^F .*',t)[:30]: print('   ',l[:300])
        for l in re.findall(r'(?m)^(?:ERR|STOPPED|TICK |CANARY|GGAP).*',t)[:12]: print('   ',l[:200])
for s,k in tot.items(): print({'b':'BASE','h':'HEAD'}[s],'rounds',k[0],'lost',k[1],'rounds with a joint long wait',k[2],'cases without result',k[3])
