"""stage-join.py <join commit> [--check] [--gate <outbox file> <old text> <new text>] [--new TestName ...]: the c-order round at the join of #12926 with #11527 (3594db6c).

It stages the 74 c-order cases, the five named recipient tests, the implementer's new recipient case, and the controls that the join reaches; plan-carry.json holds the rest with the reason. It uploads nothing, runs no Go tool, and writes only jobs/<8 digits> and mut-<8 digits> of the join commit. --check writes nothing at all and also takes a tree.
Each fault is the mutant that ran at 1d6e245b, merged onto the join's file, or, where OVER names it, an edit whose line is looked for in the join's file. A fault that finds no line, or a line twice, is reported and not staged. rc1 is the new case's own fault, the recipient row of a batch written without the hold: its gate is looked for in recordBatch's SQL, or --gate gives the text to change. While the new case or rc1 is missing, the stage ends NOT CLEAN with exit 1, and all the rest is staged.
Not here: the three burst cases (burst-join.py), (27) and the roll, and cmd/dispatch's positive cases, which the parent ran at 536e62d8. plan-remainder partitions the other outbox roots without repeating c-order, recipient or burst roots."""
import collections,io,json,os,re,shutil,subprocess,sys,tarfile,tempfile
W='/legion/scratch/tmp/infra9586-tester-next-XAoNBp'; C=W+'/trial'; FIN='1d6e245b972299516b633d2fd1dd0d8841238f46'; REC='3594db6ca0b14fcf368eb616f82590cf72a24afa'; CMD='536e62d8981a05621c8c19cc490bc4d9f44821fb'
argv=sys.argv[1:]; CHECK='--check' in argv; GIVEN=[n for n in argv[argv.index('--new')+1:] if n.startswith('Test')] if '--new' in argv else []; GATE=argv[argv.index('--gate')+1:][:3] if '--gate' in argv else []
git=lambda *a,ok=False:subprocess.run(['git','-C',C,*a],capture_output=True,text=True,check=not ok).stdout
H=git('rev-parse',argv[0]).strip(); T=git('rev-parse',H+'^{tree}').strip(); S=H[:8]; J,X,OLD,OLDX=f'{W}/jobs/{S}',f'{W}/mut-{S}',f'{W}/jobs/{FIN[:8]}',f'{W}/mut-{FIN[:8]}'
O='internal/dispatch/outbox'; OB=O+'/'; stop=[]; note=[]
DIRS=[O,'internal/bus','cmd/dispatch','internal/dispatch/duty','internal/dispatch/store']
def tree(r):
    z=subprocess.run(['git','-C',C,'archive',r,*('packages/envoy/'+d for d in DIRS)],capture_output=True,check=True).stdout
    with tarfile.open(fileobj=io.BytesIO(z)) as t: return {m.name[len('packages/envoy/'):]:t.extractfile(m).read().decode(errors='replace') for m in t.getmembers() if m.isfile() and m.name.endswith('.go')}
def decls(s):
    out=collections.defaultdict(str); kinds=collections.Counter(); name=''
    for l in s.split('\n'):
        if l.strip().startswith('//'): continue
        m=re.match(r'(func|type|var|const|import)\b(?: \(\w* ?\*?(\w+)[^)]*\))? ?(\w+)?',l)
        if m: kinds[m[1]]+=1; name=m[1]+' '+(m[2]+'.' if m[2] else '')+(m[3] or str(kinds[m[1]]))
        out[name]+=l+'\n'
    return out
def cases(t,pkg):
    out={}
    for f,s in t.items():
        if os.path.dirname(f)!=pkg or not f.endswith('_test.go'): continue
        b=re.search(r'^//go:build (.*)$',s,re.M); tag='' if not b or b[1] in('unix','linux') else b[1]
        for n in re.findall(r'^func (Test\w+)\(\w+ \*testing\.T\)',s,re.M): out[n]=(tag,f)
    return out
now,fin,rec,cmd=tree(H),tree(FIN),tree(REC),tree(CMD); D={k:{f:decls(s) for f,s in v.items()} for k,v in(('now',now),('fin',fin),('cmd',cmd))}
marked=[f for f,s in now.items() if re.search(r'^(<<<<<<<|>>>>>>>) ',s,re.M)]
if marked: stop.append(('files that hold conflict markers',marked))
here=cases(now,O); lost=sorted((set(cases(fin,O))|set(cases(rec,O)))-set(here))
if lost: note.append(('outbox tests of 1d6e245b or 3594db6c that the join has not',lost))

NAMED=['TestTheOutboxRunsNoRecipientLookupForAMarkedEvent','TestAnEventAnOlderBuildWroteReachesTheRecipientsTheLookupsName','TestTheCatchUpPassWritesTheRowsOfWhatAnOlderBuildPublished','TestTheLookupPathWritesARowForEachSessionTheEventReached','TestALostHoldKeepsTheRowOfARoleItsRecordLeavesOut']
found=[]
for n in sorted(set(here)-set(cases(fin,O))-set(cases(rec,O))):
    log=[] if CHECK and git('cat-file','-t',argv[0],ok=True).strip()=='tree' else git('log','--format=%h %s','-S',f'func {n}(',f'{FIN}..{H}','--','packages/envoy/'+O,ok=True).strip().split('\n')
    by=log[-1] if log else ''
    if re.search(r'\(#\d+\)$',by): note.append(('new in main, not run',n,by))
    else: found.append(n); note.append(('new case of the join',n,by))
NEW=sorted(set(GIVEN)|set(found)); body=lambda n:D['now'][here[n][1]]['func '+n] if n in here else ''
ROWS=GIVEN or [n for n in found if re.search('recipient',body(n),re.I)]
if len(ROWS)!=1: stop.append(('the new recipient case is not known: name it with --new',ROWS or 'none found at the join'))
order=next(x for x in json.load(open(OLD+'/plan-outbox.json'))['positive'] if x['label']=='pos-outbox-order')
def row(label,pkg,roots,args):
    t=cases(now,pkg); by=collections.defaultdict(list)
    for r in roots:
        if r in t: by[t[r][0]].append(r)
        else: stop.append(('the case is not at the join',label,r))
    for tag in by:
        if tag and not re.fullmatch(r'\w+( && \w+)*',tag): stop.append(('a build tag this script does not read',label,tag,by[tag]))
    return [dict(label=label+('-'+re.sub(r'\W+','-',tag) if tag and len(by)>1 else ''),pkg=pkg,roots=sorted(ns),args=(['-tags',tag.replace(' && ',',')] if tag else [])+args) for tag,ns in sorted(by.items())]
RACE=['-race','-timeout','900s']
positive=row('c-order',O,order['roots'],RACE)+row('recipients',O,sorted(set(NAMED+NEW)-set(order['roots'])),RACE)

HOLD=r'token_write = (\$\d+) and expires_at > now\(\)'; REACHED=(r'(\), reached as \([^`]*?)\n\t*where h\.mine or not (?:\w+\.)?batched(?=\n)',r'\1')
OVER={
 'c25':{OB+'publisher.go':[(r'and \(h\.mine or not o\.batched\) as marked','as marked'),REACHED]},
 'x02':{OB+'publisher.go':[REACHED]},
 'c28':{OB+'publisher.go':[(HOLD,r'\1::uuid is not null and expires_at > now()')],OB+'batch_read.go':[(HOLD,r'\1::uuid is not null and expires_at > now()'),(r'token_write = (\$\d+)\)',r'\1::uuid is not null)')]},
 'x06':{OB+'batch_read.go':[(r'(token_write = \$\d+ and expires_at > )now\(\)',r'\1clock_timestamp()')]},
 'gh2':{OB+'publisher.go':[(r'Where: `\(select mine from event_record_hold\)`','Where: `(select mine or true from event_record_hold)`')]},
 'f36f':{OB+'lane_batch.go':[(r's\.dest\.forward == nil && ',''),(r'\t\titems\[i\] = routedEnvelope\(send\)\n','\t\titems[i] = routedEnvelope(send)\n\t\tif send.dest.forward != nil {\n\t\t\titems[i].Topic = contracts.LegacyAgentSubject(send.dest.forward.holder)\n\t\t}\n')]}}
PIN={
 'c24':(['TestAPausedHolderReadsNothingOnceItsHoldIsAnothers/a_holder_that_sends_fast_batches','TestAPausedHolderReadsNothingOnceItsHoldIsAnothers/a_holder_that_sends_one_publish_at_a_time'],[' single publishes beside its successor']),
 'x03':([],['want it fenced by its read','the turn ending, or a send of it']),'x06':([],['the stalled read left the lane unread, and its scan ended ']),
 'x01':([],[', which may have been sent before, went in a fast batch on ']),'p1':([],['the later event ']),
 'p2':(["TestAStoredCopyKeepsTheOldFormsIdAndOrder/a_batch's_send_stores_every_form_under_the_old_form's_id,_on_one_chain"],["the stream holds the batch's copy to "])}
FOUR={OB+f for f in('batch.go','batch_read.go','publisher.go','delivered_graph.go','recipients.go')}; ALSO={'p1':'no qualifying run was found','f36f':'its mutant at 1d6e245b was no fault','c11':'the connection observer fixture changed after the qualifying control','c31':'the connection observer fixture changed after the qualifying control'}
Z=OB+'zz_tester_counts_test.go'; ZZ=open(W+'/p2/zz_tester_counts_test.go').read()
def merge(f,k):
    if f==Z: return ZZ
    mutant=open(f'{OLDX}/{k}/{f}').read()
    if f not in now or f not in fin: return None
    with tempfile.TemporaryDirectory() as d:
        for n,s in(('now',now[f]),('fin',fin[f]),('mut',mutant)): open(f'{d}/{n}','w').write(s)
        r=subprocess.run(['git','merge-file','-p','-q',f'{d}/now',f'{d}/fin',f'{d}/mut'],capture_output=True,text=True)
    return None if r.returncode else r.stdout
def over(f,k):
    s=now.get(f)
    if s is None: return None,'the file is not at the join'
    for want,put in OVER[k][f]:
        n=len(re.findall(want,s,re.S))
        if n!=1: return None,f'{n} lines match {want[:70]}'
        s=re.sub(want,put,s,flags=re.S)
    return s,''
run,carry,made=[],[],{}
faults=[c for i in(1,2,3,4) for c in json.load(open(f'{OLD}/plan-ctl{i}.json'))['controls']]
for c in faults:
    k=c['label']; base='cmd' if c['pkg']=='cmd/dispatch' else 'fin'; reasons=[]
    for e in c['edits']:
        f,n=e.split(': ',1)
        if f in FOUR: reasons.append('edits '+f.split('/')[-1])
        elif D['now'].get(f,{}).get(n)!=D[base].get(f,{}).get(n): reasons.append('the join changes '+n)
    for r in c['roots']:
        if r.startswith('TestZZ'): continue
        at=cases(now,c['pkg']).get(r); was=cases(cmd if base=='cmd' else fin,c['pkg']).get(r)
        if not at: reasons.append('the join has not the case '+r); continue
        if not was or D['now'][at[1]]['func '+r]!=D[base][was[1]]['func '+r]: reasons.append('the join changes the case '+r)
    if k in ALSO: reasons.append(ALSO[k])
    if not reasons: carry.append(dict(label=k,roots=c['roots'],edits=c['edits'],same_as=CMD if base=='cmd' else FIN)); continue
    if c['pkg']=='cmd/dispatch': note.append(('a cmd/dispatch fault that the join reaches',k,sorted(set(reasons))))
    files={}; bad=[]
    for f in(OVER[k] if k in OVER else json.load(open(f'{OLDX}/{c["mutant"]}/files.json'))['files']):
        s,w=over(f,k) if k in OVER else (merge(f,c['mutant']),'its lines conflict with the join')
        if s is None: bad.append((f,w)); continue
        files[f]=s
    edited={f+': '+n for f,s in files.items() if not f.endswith('_test.go') for n,v in D['now'].get(f,{}).items() if decls(s).get(n)!=v and not n.startswith('import')}
    asked=set(c['edits'])|({OB+'lane_batch.go: func issueRun'} if k=='f36f' else set())
    if not bad and edited!=asked: bad.append(('edits another function than at 1d6e245b',sorted(edited^asked)))
    for f,s in files.items():
        if f!=Z and (s==now[f] or re.search(r'^(<<<<<<<|=======|>>>>>>>)',s,re.M)): bad.append((f,'unchanged or in conflict'))
        if f!=Z and s.count('{')-s.count('}')!=now[f].count('{')-now[f].count('}'): bad.append((f,'its braces do not balance'))
    if bad: stop.append(('UNPLACED',k,bad)); continue
    fails,says=PIN.get(k,(c.get('fails',[]),c.get('says',[]))); text=''.join(s for f,s in now.items() if os.path.dirname(f)==c['pkg'] and f.endswith('_test.go'))+ZZ
    for s in says+[r.split('/',1)[1].replace('_',' ') for r in fails if '/' in r]:
        if s not in text: stop.append(('a text the join has not',k,s))
    made[k]=files; run.append(dict(label=k,mutant=k,pkg=c['pkg'],roots=c['roots'],args=c['args'],says=says,edits=sorted(edited),why=sorted(set(reasons)),**({'fails':fails} if fails else {})))
# The new case's own fault: the recipient rows of a batch written whoever has the hold.
pub=now[OB+'publisher.go']; arm=re.search(r'\), recipients as \(.*?on conflict \(event_id, addressee_kind',pub,re.S); gate=r'(?:h\.mine|\(select mine from event_record_hold\)|\w+\.mine) or not (?:\w+\.)?batched'; rc=None
if len(GATE)==3:
    f=OB+os.path.basename(GATE[0]); n=now.get(f,'').count(GATE[1])
    if n==1 and GATE[1]!=GATE[2]: rc=(f,now[f].replace(GATE[1],GATE[2]))
    else: stop.append(('UNPLACED rc1',f'--gate matches {n} times in {f}, want 1'))
elif arm and len(re.findall(gate,arm[0]))==1: rc=(OB+'publisher.go',pub[:arm.start()]+re.sub(gate,'true',arm[0])+pub[arm.end():])
else: stop.append(('UNPLACED rc1','no gate of the recipient rows in the SQL of recordBatch: give it with --gate; the arm there is',arm[0][:900] if arm else 'not found'))
if rc and len(ROWS)==1 and ROWS[0] in here:
    made['rc1']={rc[0]:rc[1]}; run.append(dict(label='rc1',mutant='rc1',pkg=O,roots=ROWS,args=['-timeout','600s'],says=[],edits=[rc[0]+': '+n for n,v in D['now'][rc[0]].items() if decls(rc[1]).get(n)!=v],why=['the fault of the new case']))
elif rc: stop.append(('rc1 has a gate but no case',ROWS))
have={r for p in positive for r in p['roots']}; more=sorted({r for x in run if x['pkg']==O for r in x['roots'] if r in here}-have)
if more: positive+=row('cases-of-controls',O,more,RACE)
BURST={'TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond','TestACommitOfManyEventsThatEachWakeAParentReachesTheBusWithinASecond','TestACommitOfManyEventsThatEachCopyASessionReachesTheBusWithinASecond'}
NATSLIVE={n for n,(tag,_) in here.items() if tag=='natslive'}
remaining=sorted(set(here)-{r for p in positive for r in p['roots']}-BURST-NATSLIVE)
remainder=row('outbox-remainder',O,remaining,['-timeout','1800s'])
all_roots=[r for p in positive+remainder for r in p['roots']]+list(BURST|NATSLIVE)
if set(all_roots)!=set(here) or len(all_roots)!=len(set(all_roots)): stop.append(('positive root partition is not exact',sorted(set(here)-set(all_roots)),[r for r,n in collections.Counter(all_roots).items() if n>1]))
if NATSLIVE!={'TestAnOldServerGetsNoFastBatchOnA210Server'}: stop.append(('unexpected natslive roots, need owning Bazel targets',sorted(NATSLIVE)))
read={'c24','c28','x03','x06'}; parts={1:[x for x in run if x['label'] in read],2:[x for x in run if x['label'] not in read and x['pkg']!='cmd/dispatch'],3:[x for x in run if x['pkg']=='cmd/dispatch']}
counts=dict(label='counts',pkg=O,roots=['TestZZAWindowCountsEachEventOnceAsOneAtATimeDoes','TestZZAStoppedWindowCountsEachEventOnce'],args=RACE,laid='counts')
print('JOIN',H,'tree',T)
for p in positive: print('POSITIVE',p['label'],p['pkg'],len(p['roots']),p['args'],p['roots'] if len(p['roots'])<12 else '')
for p in remainder: print('POSITIVE remainder',p['label'],p['pkg'],len(p['roots']),p['args'])
for i,xs in parts.items():
    for x in xs: print(f'RUN ctl{i}',x['label'],x.get('fails') or x['roots'],x['why'],'' if x['says'] else 'NO TEXT PINNED')
print('CARRY',len(carry),' '.join(x['label'] for x in carry))
for n in note: print('NOTE',*n)
print('STAGE JOIN','NOT CLEAN' if stop else 'CLEAN'); [print('  STOP',*s) for s in stop]
if CHECK: print('checked only, nothing written'); sys.exit(1 if stop else 0)
mine=J+'/by-stage-join'
if (os.path.exists(J) or os.path.exists(X)) and not os.path.exists(mine): sys.exit(f'{J} or {X} is another stage\'s, so nothing is written')
for p in(J,X): shutil.rmtree(p,ignore_errors=True); os.makedirs(p)
open(mine,'w').write(H+'\n'); open(J+'/ids','w').write(f'{H} {T} - -\n'); shutil.copy(W+'/p2/order45.py',J); [shutil.copy(f'{OLD}/{f}',J) for f in('mem-remote.sh','labelsall.sh')]
made['counts']={Z:ZZ}
for k,files in made.items():
    for f,s in files.items(): os.makedirs(os.path.dirname(f'{X}/{k}/{f}'),exist_ok=True); open(f'{X}/{k}/{f}','w').write(s)
    json.dump({'files':list(files)},open(f'{X}/{k}/files.json','w'))
plan=lambda name,ps,xs:json.dump(dict(head=H,tree=T,positive=ps,controls=xs),open(f'{J}/plan-{name}.json','w'),indent=1)
plan('outbox',positive,[])
plan('remainder',remainder,[])
for i,xs in parts.items():
    if xs: plan(f'ctl{i}',[counts] if i==2 else [],xs)
json.dump(dict(head=H,carry=carry),open(J+'/plan-carry.json','w'),indent=1)
with tarfile.open(J+'/mut45.tar.gz','w:gz') as t:
    for k in sorted(made): t.add(f'{X}/{k}',arcname=k)
print('written',J,X); sys.exit(1 if stop else 0)
