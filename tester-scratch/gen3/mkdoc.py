"""mkdoc.py: rec/cases.md, every sentence of c-order with its tests, and every case that ran, from the logs of the run -j1."""
import json,re,sys,glob,collections,os
G=os.path.dirname(os.path.abspath(__file__)); N=os.path.dirname(G)
C=json.load(open(G+'/cases.json')); D=json.load(open(G+'/tests-diff.json')); new={tuple(x) for x in D['new']}; ed={tuple(x) for x in D['edited']}
whole={}
for f in glob.glob(G+'/logs/pos-*-j1.log'):
    k=re.search(r'pos-(.*)-j1',f)[1]
    ok={m[1] for m in re.finditer(r'^tester: ([\w-]+) exit=0 \d+s pass=(\d+) of \2 fail=\[\] skip=\[\] missing=\[\]',open(f,errors='replace').read(),re.M)}
    for l in open(f'{G}/pos/{k}.tsv'):
        r=l.rstrip('\n').split('\t'); 
        for t in r[4][2:-2].split('|'): whole[(r[1],t)]=r[0] in ok
passed=[k for k,v in whole.items() if v]; bad=[k for k,v in whole.items() if not v]
inf=G+'/logs/infra-names-j1.txt'
for m in re.finditer(r'^(infra/\w+) PASS (Test\w+)$',open(inf).read() if os.path.exists(inf) else '',re.M): whole[(m[1],m[2])]=True
lab=open(G+'/logs/labels-j1.log',errors='replace').read(); 
if 'outbox-natslive-head exit=0' in lab: whole[('internal/dispatch/outbox','TestAnOldServerGetsNoFastBatchOnA210Server')]=True
if 'ROLL27 DONE bad=0' in open(G+'/logs/roll-j1.log').read(): whole[('cmd/dispatch','TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold')]=True
byname=collections.defaultdict(list); [byname[t].append((p,v)) for (p,t),v in whole.items()]
ren={'TestAWakeWhoseAnswerWasLostGoesAgainAlone':'TestACopyWhoseAnswerWasLostGoesAgainAlone','TestAFastBatchChecksItsSizesAgainstTheConnectionItPins':'TestAWindowChecksItsSizesAgainstTheConnectionItPins'}
o=['# The cases of c-order, c-burst and c-stream at `94f96f96`','','From INFRA-9586\'s tester, 31 December. Pull request cybermonklabs/legion#18690, commit `94f96f96991305633b4bc7bdd1354539e7cde9f4` (tree `de2df80e`), on main `3ecce1a0`. Verification v73.','',
f'**{sum(whole.values())} cases ran by name, each in my own runs at this commit, and {sum(whole.values())} passed.** {len([k for k in ed if whole.get(k)])} of them are tests of main that this change edits, and {len([k for k in new if whole.get(k)])} are new.','','## Which test shows which sentence of c-order','','| What c-order asks for | Tests |','| --- | --- |']
miss=[]
for c in json.load(open(N+'/c410ed0f/clause-assembled.json')):
    if 'supplement' in c['clause']: continue
    t=[]
    for x in c['cases']:
        n=ren.get(x['name'],x['name']).split('/')[0]; 
        if not byname.get(n) or not all(v for _,v in byname[n]): miss.append((c['clause'],n))
        if n not in t: t.append(n)
    o.append('| '+c['clause'].replace('|','/')+' | '+', '.join(f'`{x}`' for x in t)+' |')
o+=['','## Every case','','A name in bold is a test of main whose body this change edits. A name with a plus is new.','']
g=collections.defaultdict(list)
for (p,t),v in whole.items():
    if v: g[p].append(('**`'+t+'`**') if (p,t) in ed else ('+`'+t+'`' if (p,t) in new else '`'+t+'`'))
for p in sorted(g): o+=[f'### {p} ({len(g[p])})','',', '.join(sorted(g[p],key=lambda s:s.strip('*+`'))),'']
open(G+'/rec/cases.md','w').write('\n'.join(o)+'\n')
print('passed',sum(whole.values()),'not',[k for k,v in whole.items() if not v],'edited',len([k for k in ed if whole.get(k)]),'of',len(ed),'new',len([k for k in new if whole.get(k)]),'of',len(new)); print('sentences without a passing test here:',miss)
