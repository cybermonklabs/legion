# calls other than receipts, live copies and hand-overs, over one standstill
import json,glob,re,sys,datetime
run,job,rnd,stop,to=sys.argv[1:6]; to=float(to)
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
f=glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-{job}/**/server-stops-order.jsonl',recursive=True)[0]; d=f.rsplit('/',1)[0]; S=iso('2027-01-02T'+stop+'+00:00'); R=[]
A=[json.loads(z) for z in open(d+'/native-answers.jsonl')]; ans={a.get('id'):a for a in reversed(A) if a['what']=='answer'}
q=[o for o in map(json.loads,open(f)) if o['round']==rnd][0]; n=lambda w:int(re.search(r'-n(\d{4})',w).group(1))
for a in A:
    at=(a['at']-S)/1000
    if not -3<=at<=to: continue
    if a['what'].startswith('call-') and a['what']!='call-receipt':
        r=ans.get(a.get('id')); R.append((at,a['what'][5:]+' -> '+(f"{(r['at']-a['at'])/1000:.2f}s {r['bytes']}B waits {r['waits']} "+(json.dumps(r['said'])[40:190] if r['waits'] or 'refusal' in r['said'] else '') if r else 'no answer seen')))
    if a['what']=='watcher': R.append((at,f"watcher {a['server']} {a['type']}"))
def runs(k,L):
    L=sorted(L); i=0
    while i<len(L):
        j=i
        while j+1<len(L) and L[j+1][0]-L[j][0]<1.0: j+=1
        R.append((L[i][0],f"{k} n{min(x[1] for x in L[i:j+1])}..n{max(x[1] for x in L[i:j+1])} ({j-i+1}) until +{L[j][0]:.1f}")); i=j+1
inn=lambda t:-3<=(t-S)/1000<=to
runs('LOG',[((e['at']-S)/1000,n(e['words'])) for e in q['entries'] if inn(e['at'])])
runs('MAILBOX',[((e['at']-S)/1000,n(e['words'])) for e in q['copies'] if inn(e['at'])])
runs('LIVE',[((a['at']-S)/1000,n(a['words'])) for a in A if a['what']=='live' and '-'+rnd+'-' in a['words'] and inn(a['at'])])
H={}
for z in open(d+'/final-native-journal.jsonl'):
    e=json.loads(z)
    if e.get('type')=='compaction' and inn(iso(e['timestamp'])): R.append(((iso(e['timestamp'])-S)/1000,'COMPACTION'))
    if e.get('type')=='custom_message':
        for w in re.findall(r'-'+rnd+r'-n(\d{4})-t\d+',json.dumps(e.get('content'))): H.setdefault(int(w),iso(e['timestamp']))
runs('GIVEN',[((t-S)/1000,k) for k,t in H.items() if inn(t)])
for t,s in sorted(R): print(f'  {t:+6.1f} {s[:300]}')
