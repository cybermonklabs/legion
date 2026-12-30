import sys,glob,json,re,collections
# bytx.py BASE OURS: each transaction of the calls as one unit, in order, with its bound values, over all runs of each side
U=re.compile(r'[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'); H=re.compile(r'\b[0-9a-f]{40,64}\b'); E=re.compile(r'\b17[89]\d{10}\b')
T=re.compile(r'20\d\d-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:?\d\d)?)?')
MASK=False
def unit(sts):
    ids={}
    def name(kind): return lambda m: ids.setdefault(m[0],'<%s %d>'%(kind,sum(1 for v in ids.values() if v.startswith('<'+kind))+1))
    out=[]
    for s in sts:
        v=[H.sub(name('hash'),E.sub(name('event'),U.sub(name('uuid'),T.sub('<time>',x)))) for x in s['Values']]
        q=s['SQL'].strip()
        if MASK:
            if '_ms' in q and 'insert into' in q.lower(): v=[re.sub(r'\bint \d+','int <ms>',x) for x in v]
            v=[re.sub(r'\bint (\d+)\b',lambda m:'int <event number>' if int(m[1])>3 and re.search(r'event_id|event_seq|source_event|source_seq|last_event|\bseq\b|events',q) else m[0],x) for x in v]
        out.append((q,tuple(v)))
    return tuple(out)
def load(p):
    d=json.load(open(p)); opened={}; txs=collections.defaultdict(list); call=lambda i: next((c['Call'] for c in d['calls'] if c['From']<=i<c['To']),'between calls')
    for i,trip in enumerate(d['trips']):
        c=trip['Connection']
        for s in trip['Statements'] or []:
            q=s['SQL'].strip().lower()
            if c in opened:
                opened[c][1].append(s)
                if q in ('commit','rollback') or q.startswith(('commit;','rollback;')): w,l=opened.pop(c); txs[w].append(l)
            elif q.startswith('begin'): opened[c]=(call(i),[s])
    assert not opened,('open at the end',[x[0] for x in opened.values()])
    return [c['Call'] for c in d['calls']],txs
def room(sts):
    q=sts[0]['SQL'].lower(); return 'statement_timeout = 150000' in q or 'idle_in_transaction_session_timeout' in q
def writes(sts): return any(re.search(r'\b(insert into|update|delete from)\b',s['SQL'].lower()) for s in sts)
def side(p):
    out=[]
    for f in sorted(glob.glob(p+'/trips-*.json')): out.append(load(f))
    assert out; return out
A,B=side(sys.argv[1]),side(sys.argv[2]); calls=A[0][0]; assert calls==B[0][0]
show='show' in sys.argv; MASK='mask' in sys.argv
print(f"runs {len(A)} and {len(B)}; per call: the write transactions of the request (begun by a plain begin), whole and in order, with their bound values")
same=0
for c in calls:
    def of(S): return [collections.Counter(unit(t) for t in txs[c] if not room(t) and writes(t)) for _,txs in S]
    a,b=of(A),of(B); sa,sb={frozenset(x.items()) for x in a},{frozenset(x.items()) for x in b}
    n=lambda S: sorted({(sum(x.values()),sum(len(u)*k for u,k in x.items())) for x in S})
    if sa==sb and len(sa)==1: same+=1; print(f"  SAME    {c}: transactions, statements {n(a)}")
    elif sa&sb: print(f"  OVERLAP {c}: {len(sa)} forms at the base, {len(sb)} with us, {len(sa&sb)} in both; {n(a)} {n(b)}")
    else: print(f"  DIFFERS {c}: {n(a)} -> {n(b)}")
    if show and not (sa==sb and len(sa)==1):
        x,y=a[0],b[0]; import difflib
        for u,w in zip(sorted(x-y,key=len),sorted(y-x,key=len)):
            la=[q[:230]+' :: '+' ; '.join(v)[:400] for q,v in u]; lb=[q[:230]+' :: '+' ; '.join(v)[:400] for q,v in w]
            for l in difflib.unified_diff(la,lb,n=0,lineterm=''):
                if not l.startswith(('---','+++','@@')): print('      ',l[:560])
print(f"{same} of {len(calls)} calls: one form only, the same on both sides")
