import csv,sys,os,glob,collections,math
"""judge_full.py <output dir of a call>: the run with the full mailbox, judged from its raw rows alone (bounds: 86195ad5). A publish counts from the moment at which it was DUE."""
D=sys.argv[1]; D=os.path.join(D,'full') if os.path.isdir(os.path.join(D,'full')) else D; csv.field_size_limit(1<<24); bad=[]; INF=float('inf')
sets=[s for s in sorted(os.listdir(D+'/rows'),key=lambda s:min([os.path.getmtime(f) for f in glob.glob(f'{D}/rows/{s}/*')] or [0])) if s!='start']
def rows(s,t):
    for f in sorted(glob.glob(f'{D}/rows/{s}/{t}-*.tsv')):
        if t in('appends','found','places','numbers','received','mailbox','owed','lost','publishes','returns','searches','alerts','begin','minutes','refusals','gaps','memory','disk-own','cold-appends','block-loads','processes') and os.path.basename(f)[len(t)+1:].split('.')[0].isalnum() and '-' not in os.path.basename(f)[len(t)+1:]:
            with open(f) as h:
                k=h.readline().rstrip('\n').split('\t')
                for l in h:
                    c=l.rstrip('\n').split('\t')
                    if len(c)==len(k): yield dict(zip(k,c))
n=lambda x:int(x) if x not in('',None) else 0
gap=lambda a,b:(n(b)-n(a))/1e9 if n(a) and n(b) else INF
p99=lambda v:sorted(v)[max(0,math.ceil(.99*len(v))-1)]
def say(what,got,limit,unit='s'):
    ok=got<=limit; near=limit and unit=='s' and abs(got-limit)<=.2*limit
    print(f"FULL2 {'PASS' if ok else 'FAIL'}{' NEAR' if near else ''} {what}: {got:.3f} {unit} (bound {limit:g})"); ok or bad.append(what)
def timed(phase,what,v,a,b,limit=1):
    m=collections.defaultdict(list)
    for t,w in v:
        if a<=t<=b: m[int((t-a)//60e9)].append(w)
    if not m: print(f'FULL2 NONE {phase}: {what}'); return
    last=max(m)
    if last and len(m[last])<.34*len(m.get(last-1,[0]*9)): m[last-1]+=m.pop(last)
    al=[x for q in m.values() for x in q]; w=max((p99(q),i) for i,q in m.items())
    say(f"{phase}: {what}: worst minute's p99 of {len(al)}, minute {w[1]} (longest {max(al):.2f} s, over 1 s {sum(x>1 for x in al)/len(al):.2%})",w[0],limit); say(f'{phase}: {what}: p99 of the whole',p99(al),limit)
everGot=set()
for _s in sets:
    for r in rows(_s,'received'): everGot.add(n(r['number']))
def told(phase,what,v,a,b):
    al=[w for t,w in v if a<=t<=b]
    if al: print(f'FULL2 REPORT {phase}: {what}: p99 {p99(al):.3f} s, longest {max(al):.2f} s, no bound here')
first=True; prev={r['session']:n(r['newest']) for r in rows('start','begin')}; boxes={}
for s in sets:
    W={}
    for r in rows(s,'minutes'):
        a,b=W.get(r['phase'],(1<<63,0)); f=n(r['from']); W[r['phase']]=(min(a,f),max(b,f+int(60e9)))
    order=sorted(W,key=lambda p:W[p][0])
    for i,p in enumerate(order[:-1]): W[p]=(W[p][0],min(W[p][1],max(W[p][0]+1,W[order[i+1]][0])))
    pub=[]; late=[]; 
    for r in rows(s,'publishes'):
        if r['kind']!='state': pub.append((n(r['due']),gap(r['due'],r['answered']))); late.append((n(r['due']),gap(r['due'],r['sent'])))
    app=[]; answered={}
    for r in rows(s,'appends'):
        app.append((n(r['queued']),gap(r['queued'],r['answered']),r['session']))
        if r['answered']: answered[n(r['number'])]=(r['session'],r['message'],n(r['answered']))
    for r in rows(s,'found'): app.append((n(r['queued']),gap(r['queued'],r['found']),r['session']))
    burst=collections.Counter(); 
    still={}; since={}
    for r in rows(s,'appends'): since[r['session'],r['message']]=n(r['queued'])
    for r in rows(s,'found'): since[r['session'],r['message']]=min(n(r['queued']),since.get((r['session'],r['message']),INF))
    # part 6: from the end of the last search by subject until each copy that waited then was stored; part 7: the longest wait of a copy
    for p in order:
        if 'stands still' in p:
            nxt=min([W[o][0] for o in order if W[o][0]>W[p][0]] or [1<<62]); q=[r for r in rows(s,'searches') if r['why']=='the mailbox stands still' and W[p][0]<=n(r['at'])<nxt]
            if not q: print(f'FULL2 NONE {p}: no search by subject'); bad.append(f'{p}: no standstill'); continue
            q=max(q,key=lambda r:n(r['at'])); frm,end6=n(q['at']),n(q['answered']) or 1<<62; ans=sorted(int(t+w*1e9) for t,w,_ in app if w<INF)
            still[p]=max([(y-x,x,y) for x,y in zip(ans,ans[1:]) if y>frm and x<end6+1e9] or [(0,0,0)]); stood=still[p][0]/1e9; w6=[(t+w*1e9-end6)/1e9 for t,w,_ in app if t<end6 and t+w*1e9>end6]
            print(f'FULL2 REPORT {p}: the mailbox confirmed no copy for {stood:.1f} s (at least 5 are asked for, in the last such section: {"yes" if stood>=5 else "NO"}); the search took {(end6-frm)/1e9:.1f} s, {len(w6)} copies waited at the end of the search')
            say(f'{p}: from the end of the search until every copy that waited was stored',max(w6 or [0]),30)
            if max(w6 or [0])>15: print(f'FULL2 REPORT {p}: ABOVE HALF OF ITS TIME: fan-out has to show it again')
        if 'server' in p:
            a7,b7=W[p]; w7=[w for t,w,_ in app if a7<=t<=b7]+[w for t,w in pub if a7<=t<=b7]
            say(f'{p}: longest wait of a copy or a message to be stored',max(w7 or [0]),120)
            if max(w7 or [0])>60: print(f'FULL2 REPORT {p}: ABOVE HALF OF ITS TIME: fan-out has to show it again')
    pl=[(n(r['answered'])-n(r['took_ns']),n(r['took_ns'])/1e9) for r in rows(s,'places')]
    nu=[(n(r['sent']),gap(r['sent'],r['answered'])) for r in rows(s,'numbers')]
    rec=[]; got={}
    for r in rows(s,'received'):
        rec.append((n(r['logged']),gap(r['logged'],r['confirmed']),r['session'],n(r['number']))); got[n(r['number'])]=r
    busy=collections.Counter(x[2] for x in app).most_common(1)[0][0] if app else ''
    lostrows=list(rows(s,'lost')); planned={n(r['number']) for r in lostrows}
    own=[r for r in rows(s,'disk-own') if r['server']=='n1']; cold=list(rows(s,'cold-appends'))
    for p in order:
        a,b=W[p]
        if p.startswith('control'): continue
        load=any(x in p for x in('steady','peak')); back='come back' in p; stop='server ' in p
        (timed if load or back or stop else told)(p,'a publish, from when it was due',pub,a,b)
        (timed if load or back else told)(p,"a copy's write (without the busiest session)",[(t,w) for t,w,q in app if q!=busy],a,b)
        (timed if load else told)(p,"a place's write",pl,a,b); (timed if load else told)(p,'a write of the newest numbers',nu,a,b)
        if load:
            timed(p,'way from the log to the receipt, sessions that are present, without the busiest',[(t,w) for t,w,q,k in rec if q!=busy and q.startswith('present')],a,b)
            v=[(w,k) for t,w,q,k in rec if q!=busy and q.startswith('present') and a<=t<=b]; l=[k for w,k in v if w>1]
            v and print(f"FULL2 REPORT {p}: of {len(v)} ways {len(l)} took over 1 s ({len(l)/len(v):.2%}), {sum(k in planned for k in l)} of them lost on purpose; without those lost on purpose p99 {p99([w for w,k in v if k not in planned] or [0]):.3f} s")
            io=[(n(r['at']),n(r['read_bytes']),n(r['write_bytes'])) for r in own if a<=n(r['at'])<=b]
            c=[r for r in cold if a<=n(r['queued'])<=b]; sec=(b-a)/1e9
            if len(io)>1: print(f"FULL2 REPORT {p}: n1 read {(io[-1][1]-io[0][1])/((io[-1][0]-io[0][0])/1e9)/2**20:.1f} MiB/s from its disk and wrote {(io[-1][2]-io[0][2])/((io[-1][0]-io[0][0])/1e9)/2**20:.1f}; blocks it opened for a copy {len(c)/sec:.2f} a second (needs 1.5, at the peak 3), of which {sum(n(r['read_ns'])>2e6 for r in c)/sec:.2f} took over 2 ms; 1.5 blocks of 8 MB a second are 12 MiB/s")
        x=[w for t,w in late if a<=t<=b]
        if x: print(f'FULL2 REPORT {p}: the driver sent a message later than due: p99 {p99(x):.3f} s, longest {max(x):.3f} s')
    w=[(gap(got[n(r["number"])]['stored'],got[n(r["number"])]['got']) if n(r['number']) in got else INF,r['session'],r['number'],n(r['at'])) for r in lostrows]
    if w: print(f'FULL2 REPORT {s}: {len(w)} live texts lost on purpose, longest wait {max(w)[0]:.1f} s; over 92 s: {sum(x[0]>92 for x in w)}, over 107 s: {sum(x[0]>107 for x in w)} {[x[1:3] for x in sorted(w,reverse=True)[:3] if x[0]>92]}')
    # the ledger: each copy once, in the order of its number, naming the one before it, and each message that was owed
    box=collections.defaultdict(dict); 
    stored={}
    for r in rows(s,'mailbox'):
        box[r['server']][n(r['number'])]=(r['session'],n(r['before']),r['message'])
        if r['server']=='n1' and r['session'].startswith('present'): stored[n(r['number'])]=(n(r['stored']),r['session'])
    # the servers' stop is the last sample of this setting; a text lost on purpose whose time had not run out then is neither kept nor missed
    # every part: a copy that a present session never got, in this setting or a later one
    part=lambda t: next((p for p in reversed(order) if W[p][0]<=t),'before the first part')
    end=max([n(r['at']) for r in rows(s,'processes')]+[x[0] for x in stored.values()]+[0]); allowed=lambda t:107e9 if ('takeover' in part(t) or 'still' in part(t)) else 92e9; never=collections.defaultdict(list); count=collections.Counter()
    for k,(t,q) in stored.items():
        count[part(t)]+=1
        if k not in everGot: never[part(t)].append((t,q,k))
    for p in sorted(count,key=lambda p:W.get(p,(0,0))[0]):
        v=never[p]; open_=[x for x in v if x[2] in planned and x[0]+allowed(x[0])>end]; last2=[x for x in v if x[2] not in planned and x[0]>end-2e9]; miss=[x for x in v if x not in open_ and x not in last2]
        say(f'{p}: of {count[p]} copies for sessions that are present those that never came',len(miss),0,'copies')
        if open_ or last2: print(f'FULL2 REPORT {p}: neither kept nor missed: {len(open_)} lost on purpose whose time had not run out at the stop, {len(last2)} stored in the last 2 s before it')
        for x in miss[:5]: print(f'FULL2 REPORT {p}: {x[1]} never got copy {x[2]}, stored {(end-x[0])/1e9:.1f} s before the stop, lost on purpose: {x[2] in planned}')
    # in part 3 every present session has only just come back: a text counts there only if it was lost after its session had caught up
    caught={r['session']:n(r['caught_up']) for r in rows(s,'returns') if 'all come back' in r['phase']}; early=collections.defaultdict(list)
    by=collections.defaultdict(list); undecided=0
    def wait6(r,g): # the whole wait since the writer had the message, or its live text went out, if that was earlier; and how much of it lies in the standstill
        if not g: return INF
        a=min(x for x in (n(r['at']),n(g['stored']),since.get((r['session'],r['message']))) if x); b=n(g['got']); _,x,y=still.get(part(n(r['at'])),(0,0,0))
        return (b-a)/1e9,max(0,min(b,y)-max(a,x))/1e9
    for r in lostrows:
        g=got.get(n(r['number'])); t0=stored.get(n(r['number']),(n(r['at']),))[0]
        if not g and t0+allowed(t0)>end: undecided+=1; continue
        if r['session'].startswith('present') and r['session']!=busy: (early if 'all come back' in part(n(r['at'])) and not 0<caught.get(r['session'],0)<n(r['at']) else by)[part(n(r['at']))].append(wait6(r,g) if 'still' in part(n(r['at'])) else gap(g['stored'],g['got']) if g else INF)
    for p,v in early.items(): print(f'FULL2 REPORT {p}: {len(v)} live texts lost while their session was still catching up, longest wait {max(v):.1f} s, no bound')
    for p,v in by.items():
        if 'still' not in p or p.startswith('control'): continue
        st=still.get(p,(0,0,0))[0]/1e9; whole=max(w if w==INF else w[0] for w in v); rest=max(w if w==INF else w[0]-w[1] for w in v)
        print(f'FULL2 REPORT {p}: standstill {st:.1f} s; of {len(v)} live texts lost on purpose the longest whole wait from the sending {whole:.1f} s, the longest without the standstill {rest:.1f} s')
        say(f'{p}: longest wait of {len(v)} live texts lost on purpose'+(', the standstill of over 17 s taken out' if st>17 else ''),rest if st>17 else whole,92 if st>17 else 107); by[p]=[]
    for p,v in by.items(): p.startswith('control') or not v or say(f'{p}: longest wait of {len(v)} live texts lost on purpose, present sessions but the busiest',max(v),107 if 'takeover' in p else 92)
    owed=collections.Counter((r['session'],r['message']) for r in rows(s,'owed'))
    for server in sorted(box):
        b=box[server]; seen=collections.Counter(); wrong=0; tail=dict(prev); order2=0; lastmsg={}; here=set(); unknown=0
        for num in sorted(b):
            ss,be,m=b[num]; seen[(ss,m)]+=1
            if server=='n1':
                if ss in here or first:
                    if be!=tail.get(ss,0): wrong+=1
                elif be!=tail.get(ss,0): unknown+=1
                here.add(ss)
                if n(m)<lastmsg.get(ss,0): order2+=1
                lastmsg[ss]=n(m); tail[ss]=num
        gone=sum(1 for q,v in answered.items() if q not in b or b[q][0]!=v[0] or b[q][2]!=v[1]) if len(b)>.5*len(box['n1']) else None
        if server=='n1':
            say(f'{s}: copies that stand twice in n1',sum(v-1 for v in seen.values()),0,'copies'); say(f'{s}: copies out of order',order2,0,'copies'); say(f'{s}: messages that were owed and have no copy',sum(1 for k in owed if k not in seen),0,'copies'); say(f'{s}: copies that nobody was owed',sum(1 for k in seen if k not in owed),0,'copies')
            say(f'{s}: copies that do not name the one before them ',wrong,0,'copies'); after=tail; unknown and print(f'FULL2 REPORT {s}: first copies of a session in this setting whose predecessor these rows do not hold: {unknown}')
        if gone is not None: say(f'{s}: of {len(answered)} confirmed copies those that {server} does not hold at their number',gone,0,'copies')
        else: print(f'FULL2 REPORT {s}: {server} was read for {len(b)} copies only')
    if box: prev=after; first=False
    ret=collections.defaultdict(list)
    for r in rows(s,'returns'): ret[r['phase']].append(gap(r['connected'],r['caught_up']))
    for p,v in ret.items():
        if not p.startswith('control'): say(f'{p}: time until each of {len(v)} sessions had all',max(v),300 if 'all come back' in p else 2400)
    why=collections.Counter(r['why'] for r in rows(s,'searches')); print(f'FULL2 REPORT {s}: searches by subject {dict(why)}; alerts {sum(1 for _ in rows(s,"alerts"))}; refusals {dict(collections.Counter(r["reason"][:60] for r in rows(s,"refusals")).most_common(4))}; gaps told {sum(1 for _ in rows(s,"gaps"))}')
print('FULL2 END not held:',len(bad),bad)
