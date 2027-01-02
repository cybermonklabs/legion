import json,glob,sys,re
B='/legion/scratch/tmp/tester/cfinal/run-'
for r in sys.argv[1:]:
  for f in sorted(glob.glob(B+r+'/**/server-stops-rounds.jsonl',recursive=True)):
    print('##',r,f.split('cfinal/')[1].split('/')[1])
    order={}
    for z in open(f.replace('-rounds','-order')):
        o=json.loads(z); order[o['round']]=o
    final=[]
    for g in glob.glob(f.rsplit('/',1)[0]+'/final-native-journal.jsonl'):
        for z in open(g):
            e=json.loads(z); m=e.get('message') or {}
            if not(e.get('type')=='custom_message' or (e.get('type')=='message' and m.get('role')=='user')): continue
            c=e.get('content',m.get('content','')); c=c if isinstance(c,str) else '\n'.join(b.get('text','') for b in c if isinstance(b,dict))
            for card in re.split(r'(?m)^envoy:$',c):
                seen=[]
                for v in re.findall(r'HOST-RECORDS-in-order-[0-9a-f]+-r\d\d-n\d{4}-t\d+',card):
                    if v not in seen: seen.append(v)
                final+=seen
    for z in open(f):
        o=json.loads(z); q=order[o['round']]
        if o.get('isAtTheEnd'): print('   end',o['round'],'shown',o['shownAtFirst'],'->',o['shown'],'late',len(o['late']),'missing',len(o['missing']),'twice',len(o['twice'])); continue
        # the judgement once more, by this script alone
        seqs=[e['seq'] for e in q['entries']]; words=[e['words'] for e in q['entries']]
        assert seqs==sorted(seqs)
        firsts=[]; [firsts.append(v) for v in q['shown'] if v not in firsts]
        same=firsts==words
        print('  ',o['round'],o['signal'],o['leader'],'->',o['nextLeader'],'led again',o['ledAgainAfterMs'],'away',o['awayMs'],'| sent',o['sent'],'failed',o['failed'],'again',o['storedAgain'],'| log',o['inTheLog'],'before',o.get('storedBefore',o.get('writtenBefore')),'away',o.get('storedWhileAway',o.get('writtenWhileAway')),'gap',o.get('lastWriteBeforeMs'),o.get('firstWriteAfterMs'),'lost',len(o.get('takenAndLost',[])),'copies',o['copies'],'copiedLate',len(o['copiedLate']),'shown',o['shown'],'| late',len(o['late']),'missing',len(o['missing']),'twice',len(o['twice']),'notInLog',len(o['notInTheLog']),'sameOrder',same,'| longest',[w['ms'] for w in o['longestWaits']],'median',o['medianWaitMs'])
        mine=[v for v in final if '-'+o['round']+'-' in v]
        if final and (len(mine)!=len(words) or mine!=words): print('      FINAL differs: rows',len(mine),'of',len(words),'twice',len(mine)-len(set(mine)),'missing',len(set(words)-set(mine)))
        at=[e['at'] for e in (q['copies'] or q['entries'])]
        if at: print('      longest pause of the store',max([b-a for a,b in zip(at,at[1:])] or [0]))
        for v in o['late'][:3]: print('      late',json.dumps(v)[:200])
    for g in glob.glob(f.replace('-rounds','')):
        for z in open(g): print('   ALL',json.dumps({k:v for k,v in json.loads(z).items() if k!='at'})[:1800])
  for f in sorted(glob.glob(B+r+'/**/refused-for-a-while.jsonl',recursive=True)):
    print('##',r,f.split('cfinal/')[1].split('/')[1])
    for z in open(f):
        for k,v in json.loads(z).items():
            if k!='at': print('  ',k,json.dumps(v)[:900])
