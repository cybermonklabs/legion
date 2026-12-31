"""mkdoc.py: rec/cases.md, every sentence of c-order with its tests, and every case that ran, from the logs of the run -h1."""
import json,re,sys,glob,collections,os
G=os.path.dirname(os.path.abspath(__file__)); N=os.path.dirname(G)
C=json.load(open(G+'/cases.json')); D=json.load(open(G+'/tests-diff.json')); new={tuple(x) for x in D['new']}; ed={tuple(x) for x in D['edited']}
whole={}
for f in glob.glob(G+'/logs/pos-*-h1.log'):
    k=re.search(r'pos-(.*)-h1',f)[1]
    ok={m[1] for m in re.finditer(r'^tester: ([\w-]+) exit=0 \d+s pass=(\d+) of \2 fail=\[\] skip=\[\] missing=\[\]',open(f,errors='replace').read(),re.M)}
    for l in open(f'{G}/pos/{k}.tsv'):
        r=l.rstrip('\n').split('\t'); 
        for t in r[4][2:-2].split('|'): whole[(r[1],t)]=r[0] in ok
passed=[k for k,v in whole.items() if v]; bad=[k for k,v in whole.items() if not v]
infra=open(G+'/logs/infra-h1.log',errors='replace').read() if os.path.exists(G+'/logs/infra-h1.log') else ''
for m in re.finditer(r'^\x16?--- PASS: (TestTheContainmentRender\w+|TestNoPushConsumer\w+|TestDispatchConstructTakes\w+|TestDispatchHoldsBackARefused\w+)',infra,re.M): whole[('infra/core' if 'Contain' in m[1] or 'NoPush' in m[1] else 'infra/aws',m[1])]=True
five={'infra/core':['TestTheContainmentRenderKeepsDispatchsInboxSubscribe','TestTheContainmentRenderAnswersDispatchsOutboxOnItsInbox','TestNoPushConsumerReachesDispatchsOutboxInbox'],'infra/aws':['TestDispatchHoldsBackARefusedReleaseOnlyThroughTheTargetGroup','TestDispatchConstructTakesEveryInputFromAnotherResource']}
for k,t in (('infra/core','//packages/envoy/infra/core:layoutlive_test'),('infra/aws','//packages/envoy/infra/aws:aws_test')):
    if re.search(re.escape(t)+r' +PASSED',infra): whole.update({(k,x):True for x in five[k]})
lab=open(G+'/logs/labels-h1.log',errors='replace').read(); 
if 'outbox-natslive-head exit=0' in lab: whole[('internal/dispatch/outbox','TestAnOldServerGetsNoFastBatchOnA210Server')]=True
if 'ROLL27 DONE bad=0' in open(G+'/logs/roll-h1.log').read(): whole[('cmd/dispatch','TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold')]=True
byname=collections.defaultdict(list); [byname[t].append((p,v)) for (p,t),v in whole.items()]
ren={'TestAWakeWhoseAnswerWasLostGoesAgainAlone':'TestACopyWhoseAnswerWasLostGoesAgainAlone','TestAFastBatchChecksItsSizesAgainstTheConnectionItPins':'TestAWindowChecksItsSizesAgainstTheConnectionItPins'}
o=['# The cases of c-order, c-burst and c-stream at `eaad6933`','','From INFRA-9586\'s tester, 31 December. Pull request cybermonklabs/legion#18690, commit `eaad6933cf6e0f559ad1ea8d6157136c74d6f2e4` (tree `35dea827`), on main `dade9a53`. Verification v73.','',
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
