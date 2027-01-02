"""The merge window's list in parts, with read_at. usage: python3 -I <file> [variant]
Above 2,000 open pull requests a complete read is a round of several passes. Here a page holds one pull request and a part two pages.
The list follows GitHub's ids. #3 and #5 were made from older issues, so their numbers are lower than their neighbours'.
Rules: while a place is stored the next pass goes on from it. A part that fails does not move the place. A part that was read moves it at once, also if
the pass fails later; such a pass stores neither the base nor read_at. After a part the known pull requests are read whose number is above the highest
number of the parts before and not above the highest one so far, and that the part did not show. The last part has no upper end.
A gap starts the round again. A refused cursor clears the place and owes a new round. The last part ends the round if it had no error and no gap came since the round began.
Each pass of a round compares the base with that of the pass before and keeps the time of a move beside the place. At the end complete_read_at becomes the round's start,
and a base that moved during the round owes the next one, also if it moved back.
read_at becomes the pass's time only in a clean pass (parts and owed repairs read, events caught up), and never while no round has ended or a gap is open.
A first round that ends in a pass that is not clean stores its own start as read_at.
A pass that reads the last part and fails before it records the repository keeps the place of the last part: the round has not ended and is not lost.
Checked after every step:
 A  a round's end: each pull request open during all of it was read in it, and each one closed before it is stored closed;
 B  a round's end: each change made before the round began, with no event, is stored;
 C  a push or a gap that no ended round began after is still owed;
 D  an open round goes on until it ends, or a gap or a refused cursor starts it again;
 E  read_at never moves while no round has ended, or while the last gap is newer than the start of the last ended round;
 F  after a round's end read_at is the time of that pass if the pass was clean, and otherwise does not move;
 G  at the end of each random run: with no further change or failure every owed read ends, and read_at moves again.
The true start of the last ended round is kept beside the state, so a rule that stores a wrong time cannot hide itself."""
import sys,random
VARIANTS='late-base lost-push skip-failed old-read-at gap-trust no-restart first-row bounded-tail forget-place base-without-row gap-in-last-pass gap-forever ends-in-failed-pass loses-last-part first-base-only numbers-must-rise refused-forgets late-moves-read-at'.split()
M=sys.argv[1] if len(sys.argv)>1 else ''
assert not M or M in VARIANTS
DEPTH=5; PART=2; MAXN=4; NO=-1
def num(k): return {3:.5,5:1.5}.get(k,k)
# pull request: id, open, changed_at, read_at, state_since, stored_open
# state: t, prs, base, stored base, base_moved_at, complete_read_at, read_at, place (id), round start, round base, last gap, last push, highest number so far, base moved in the round at
def owed(s):
    t,prs,bt,bs,bm,co,ra,cu,st,lb,gp,lp,la,mv=s
    return co<0 or bm>=co or gp>=co or cu>=0 and M!='forget-place'
def passes(s):
    t,prs,bt,bs,bm,co,ra,cu,st,lb,gp,lp,la,mv=s
    row=co>=0
    if not (owed(s) or bt!=bs):
        yield 'repair',(t+1,prs,bt,bs,bm,co,t,cu,st,lb,gp,lp,la,mv),None
        yield 'repair-late',(t+1,prs,bt,bs,bm,co,ra,cu,st,lb,gp,lp,la,mv),None
        return
    if cu>=0: yield 'cursor-refused',(t+1,prs,bt,bs,max(bm,t) if row and M!='refused-forgets' else bm,co,ra,NO,NO,NO,gp,lp,NO,NO),None
    keep=(cu,st,lb,la,mv)
    if cu>=0 and gp>=st and M!='no-restart': cu=NO; keep=(NO,NO,NO,NO,NO)
    if cu<0: cu,st,lb,la,mv=0,t,bt,NO,NO
    if M=='first-base-only':  # only the round's first base is compared, at its end; here mv keeps that base as a negative number
        if mv==NO: mv=-2-bt
        lb=bt
    elif lb!=bt: lb,mv=bt,t
    def out(new,bs,bm,co,ra,place): return (t+1,new,bt,bs,bm,co,ra)+place[:3]+(gp,lp)+place[3:]
    listed=[p for p in prs if p[0]>cu and p[1]]
    last=len(listed)<=PART
    part=listed[:PART]
    top=part[-1][0] if part else cu
    high=max([la]+[num(p[0]) for p in part])
    done=(NO,NO,NO,NO,NO)
    rises=all(num(a[0])<num(b[0]) for a,b in zip(part,part[1:])) and (not part or num(part[0][0])>la)
    for fail in ([0] if M=='numbers-must-rise' and not rises else range(-1,len(part))):
        d={p[0]:p for p in prs}
        for p in part if fail<0 else part[:fail]: d[p[0]]=p[:3]+(t,p[4],True)
        new=tuple(d[k] for k in sorted(d))
        if fail>=0:
            yield 'part-fails@%d'%fail,out(new,bs,bm,co,ra,(part[fail][0],st,lb,la,mv) if M=='skip-failed' else keep),None
            continue
        shown={p[0] for p in part}
        for p in prs:  # readRetained
            if p[5] and p[0] not in shown and num(p[0])>la and (num(p[0])<=high or last and M!='bounded-tail'): d[p[0]]=p[:3]+(t,p[4],p[1])
        new=tuple(d[k] for k in sorted(d))
        if not last:
            place=(top,st,lb,high,mv)
            yield 'part-then-pass-fails',out(new,bt if row and M=='base-without-row' else bs,bm,co,ra,done if M=='base-without-row' else place),None
            for clean in (True,False):
                trust=clean and row and (gp<co or M=='gap-trust'); c=co
                if M=='first-row' and not row: c,trust=0,True
                yield 'part'+('' if clean else '-late'),out(new,bt if row else bs,bm,c,t if trust else ra,place),None
            continue
        if M=='ends-in-failed-pass': yield 'last-part-then-pass-fails',out(new,bs,bm,st,ra,done),st
        else: yield 'last-part-then-pass-fails',out(new,bt if row and M=='late-base' else bs,bm,co,ra,done if M=='loses-last-part' else keep),None
        moved=(bm if M=='lost-push' else max(bm,t if mv!=-2-bt else NO) if M=='first-base-only' else max(bm,mv))
        if M=='gap-in-last-pass': yield 'gap-in-last-pass',(t+1,new,bt,bt,moved,st,t,NO,NO,NO,t,lp,NO,NO),st
        else: yield 'gap-in-last-pass',(t+1,new,bt,bt if row else bs,bm,co,ra)+keep[:3]+(t,lp)+keep[3:],None
        if M=='gap-forever' and row and gp>=co: yield 'last-part-gap',out(new,bs,bm,co,ra,keep),None; continue
        yield 'round-ends',out(new,bt,moved,st,st if M=='old-read-at' else t,done),st
        yield 'round-ends-late',out(new,bt,moved,st,t if M=='late-moves-read-at' else ra if row else st,done),st
def env(s):
    t,prs,bt,bs,bm,co,ra,cu,st,lb,gp,lp,la,mv=s
    def put(i,p): return (t+1,prs[:i]+(p,)+prs[i+1:],bt,bs,bm,co,ra,cu,st,lb,gp,lp,la,mv)
    for i,p in enumerate(prs):
        if p[1]:
            yield 'silent#%d'%p[0],put(i,(p[0],True,t,p[3],p[4],p[5]))
            yield 'close-lost#%d'%p[0],put(i,(p[0],False,p[2],p[3],t,p[5]))
        else: yield 'reopen-lost#%d'%p[0],put(i,(p[0],True,t,p[3],t,p[5]))
    if len(prs)<MAXN: yield 'open',(t+1,prs+((len(prs)+1,True,t,NO,t,False),),bt,bs,bm,co,ra,cu,st,lb,gp,lp,la,mv)
    row=co>=0; nb=max(bt,bs,lb)+1  # a push is a new commit
    yield 'push',(t+1,prs,nb,nb if row else bs,max(bm,t) if row else bm,co,ra,cu,st,lb,gp,t,la,mv)
    yield 'push-lost',(t+1,prs,nb,bs,bm,co,ra,cu,st,lb,gp,t,la,mv)
    if cu>=0 and lb==bt and bt>0: yield 'push-back-lost',(t+1,prs,bt-1,bs,bm,co,ra,cu,st,lb,gp,t,la,mv)  # the base that a pass of the round saw goes back
    yield 'gap',(t+1,prs,bt,bs,bm,co,ra,cu,st,lb,t,lp,la,mv)
def check(before,s,name,ended,g):
    t,prs,bt,bs,bm,co,ra,cu,st,lb,gp,lp,la,mv=s; now=t-1
    if ended is not None:
        for p in prs:
            if p[1] and p[4]<ended and p[3]<ended: return 'A: #%d was not read in the round'%p[0]
            if not p[1] and p[4]<ended and p[5]: return 'A: #%d is closed and still stored open'%p[0]
            if p[1] and p[4]<ended and p[2]<ended and p[3]<p[2]: return 'B: the change of #%d is not stored'%p[0]
        if name=='round-ends-late': want=before[6] if before[5]>=0 else ended
        else: want=now
        if ra!=want: return 'F: read_at is wrong after the end of the round'
    owes=owed(s) or bt!=bs
    if lp>=g and lp>=0 and not owes: return 'C: a push is forgotten'
    if gp>=g and gp>=0 and not owes: return 'C: a gap is forgotten'
    if cu>=0 and not owes: return 'D: an open round is dropped'
    if before[7]>=0 and cu<0 and ended is None and before[10]<before[8] and name!='cursor-refused': return 'D: an open round is lost'
    if ra!=before[6] and (g<0 or gp>=g): return 'E: read_at moved with a first round or a gap open'
def settles(s):  # G: with no further change or failure every owed read ends, and then read_at moves in each pass
    for _ in range(12):
        s=next((q for n,q,e in passes(s) if n in ('repair','round-ends','part')),None) or next(q for n,q,e in passes(s) if n!='cursor-refused')
        if not owed(s) and s[2]==s[3] and s[6]==s[0]-1: return True
    return False
start=(1,tuple((i,True,0,NO,0,False) for i in range(1,4)),0)+(NO,)*11
def step(s): return list(passes(s))+[(a,b,None) for a,b in env(s)]
def fail(bad,path): print('FAIL',M or 'design','|',bad,'|',' > '.join(path)); sys.exit(1)
seen={(start,NO)}; front=[(start,NO,())]; ends=0
for depth in range(DEPTH):
    nxt=[]
    for s,g,path in front:
        for name,q,e in step(s):
            ends+= e is not None; h=g if e is None else e
            bad=check(s,q,name,e,h)
            if bad: fail(bad,path+(name,))
            if (q,h) not in seen: seen.add((q,h)); nxt.append((q,h,path+(name,)))
    front=nxt
print('every state to depth',DEPTH,':',len(seen),'states,',ends,'ended rounds',flush=True)
random.seed(7); MAXN=8; done=0; RUNS=40000
for run in range(RUNS):
    s,g,path=start,NO,()
    for _ in range(60):
        o=step(s); p=[x for x in o if x[0].startswith(('part','round','repair','last'))]
        name,q,e=random.choice(p) if random.random()<.7 else random.choice(o)
        done+= e is not None; g=g if e is None else e; path+=(name,)
        bad=check(s,q,name,e,g)
        if bad: fail(bad,path[-14:])
        s=q
    if not settles(s): fail('G: the read never ends',path[-14:])
print('OK',M or 'design','|',RUNS,'random runs of 60 steps,',done,'ended rounds')

# Output on 30 December 2026, one block for each variant:
# every state to depth 5 : 202502 states, 21142 ended rounds
# OK design | 40000 random runs of 60 steps, 166918 ended rounds
# FAIL late-base | C: a push is forgotten | close-lost#1 > round-ends > push-lost > last-part-then-pass-fails
# FAIL lost-push | C: a push is forgotten | part-then-pass-fails > push > round-ends
# FAIL skip-failed | A: #1 was not read in the round | part-fails@0 > round-ends
# FAIL old-read-at | F: read_at is wrong after the end of the round | part-then-pass-fails > round-ends
# FAIL gap-trust | E: read_at moved with a first round or a gap open | part-then-pass-fails > round-ends > gap > part
# FAIL no-restart | E: read_at moved with a first round or a gap open | part-then-pass-fails > gap-in-last-pass > round-ends
# FAIL first-row | E: read_at moved with a first round or a gap open | part
# FAIL bounded-tail | A: #2 is closed and still stored open | part-then-pass-fails > cursor-refused > close-lost#2 > round-ends
# FAIL forget-place | C: a push is forgotten | part-then-pass-fails > round-ends > push-lost > part
# FAIL base-without-row | C: a push is forgotten | part > round-ends > push-lost > part-then-pass-fails
# FAIL gap-in-last-pass | E: read_at moved with a first round or a gap open | part-then-pass-fails > gap-in-last-pass
# every state to depth 5 : 202368 states, 20908 ended rounds
# FAIL gap-forever | G: the read never ends | reopen-lost#1 > silent#4 > repair-late > repair-late > repair-late > gap > part-fails@1 > part-fails@0 > close-lost#5 > part-fails@1 > last-part-gap > last-part-gap > last-part-gap > last-part-then-pass-fails
# FAIL ends-in-failed-pass | F: read_at is wrong after the end of the round | part-then-pass-fails > last-part-then-pass-fails
# FAIL loses-last-part | D: an open round is lost | part-then-pass-fails > last-part-then-pass-fails
# every state to depth 5 : 202502 states, 21142 ended rounds
# FAIL first-base-only | C: a push is forgotten | repair > repair-late > repair > silent#6 > repair-late > repair-late > push-lost > part > close-lost#1 > push-lost > part-fails@0 > part-late > push-back-lost > round-ends-late
# every state to depth 5 : 139809 states, 8524 ended rounds
# FAIL numbers-must-rise | G: the read never ends | open > part-fails@0 > silent#2 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0 > part-fails@0
# FAIL refused-forgets | C: a push is forgotten | part-then-pass-fails > round-ends > push-lost > part > cursor-refused
# FAIL late-moves-read-at | F: read_at is wrong after the end of the round | part-then-pass-fails > round-ends-late
