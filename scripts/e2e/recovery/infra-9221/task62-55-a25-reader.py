def completed(cases,group):
        for marker in ['valid 241-second stored control rejected by timestamp','foreign registrar denied twice; neither delivery acknowledged or sent upstream','worker starts=0 all descendants exited','process short-lived start rejected','negative control: wrong fact, own daemon identity and duplicate answer rejected','acting daemon legion-daemon:ACME, one POST after ']:
            assert marker in cases,marker
        parsed={}
        for table,issue,ask,delivery,reply,start,end in re.findall(r'A03 (\w+) issue=(\S+) ask=(\S+) delivery=(\S+) answer=(\S+) sent=(\S+) answered=(\S+)',cases):
            parsed[table]=(issue,ask,delivery,reply,start,datetime.fromisoformat(end)-datetime.fromisoformat(start))
        assert parsed.keys()=={'comments','late_comments'} and parsed['comments'][:-1]==parsed['late_comments'][:-1], 'timing identity'
        assert timedelta()<=parsed['comments'][-1]<=timedelta(seconds=240) and parsed['late_comments'][-1]==timedelta(seconds=241),'interval'
        identity=parsed['comments']
        assert len(set(re.findall(r'A03 comments issue=.*',cases)))==1 and cases.count('A03 late_comments issue=')==1,'ambiguous delivery'
        backend='postgres' if group=='postgres' else 'files'
        got=re.findall(r'(files|postgres): foreign registrar refused, native session (\S+), ask (\S+), reply (\S+), acting daemon legion-daemon:ACME, one POST after ',cases)
        assert len(got)==1 and got[0][0]==backend and got[0][2:]==(identity[1],identity[3]),'backend and post'
        for kind in ('Pod','Sandbox'):
            for lost in (1,2):assert cases.count(f'{kind} watch rejected silent loss of {lost} interior events despite intact endpoints')==1,'interior loss'
            assert cases.count('client-go fake '+kind+': short-lived start caught between identical snapshots, gap unknown, clean watch 7 to 8')==1,'watch'
        pairs=re.findall(r'task starts=(\d+) terminal waits=(\d+)',cases)
        assert len(pairs)==2 and pairs[0]==('1','1') and int(pairs[1][0])>1 and pairs[1][0]==pairs[1][1],'process lifecycle'
        calls=re.findall(r'creation syscalls=(\d+) deferred exits=(\d+)',cases)
        assert len(calls)==2 and int(calls[1][0])>=int(pairs[1][0])-1,'unaccounted starts'
        child=re.findall(r'answer child pid=(\d+) exit=',cases)
        events=re.findall(r'exec classes and PIDs: (\[.*\])',cases)
        assert len(child)==len(events)==1,'child missing'
        seq=ast.literal_eval(events[0]);pid=int(child[0]); rpcs=[i for cls,i in seq if cls=='rpc']
        assert seq[0][0]=='begin' and seq[-1]==('answered',pid) and set(rpcs)=={pid} and all(c in ('begin','answered','rpc','other') for c,i in seq),'wrong answer child'
        assert f'process execs={len(seq)} native_rpc={len(rpcs)} worker starts=0 all descendants exited' in cases,'scope'
        assert cases.count('valid 241-second stored control rejected by timestamp, no observer timeout')==1,'late timestamp'
        # Tie every stored fact and reply to the actual old writer's session.
        saved=got[0][1]
        issue=identity[0]
        assert cases.count('independent='+saved)==1
        assert cases.count('ambiguous legacy SQL row before submission: '+issue+' '+saved)==1
        assert len(re.findall('legacy completion store='+group+' issue='+issue+' session='+saved+r' question=\w+ state=posted pause reads=2 answer starts=1 held requests=1',cases))==1
        assert cases.count('--- PASS: TestRegisteredPausedArchitectProcess (')==1
        assert cases.count('--- PASS: TestPauseAcrossSupervisorUpgrade (')==1
        assert cases.count('--- PASS: TestRegisteredPauseBridge (')==1
        prefix='A25 '+issue+' '
        for kind in ['wrong claim or session','wrong decision','question replay','early worker','early delivery','early relay','delivery count','wrong recipient','repeated answerable question']:
            assert cases.count(prefix+'rejected '+kind)==1,kind
        q=re.findall(r'legacy completion store=\S+ issue=\S+ session=\S+ question=(\w+) state=posted',cases)
        assert len(q)==1
        ref='dispatch://'+issue+'/comment/'+identity[2]
        held=re.findall(r'A25 '+issue+r' (before-restart|after-restart) claim=(\S+) session=(\S+) question=(\w+) decision=(\S+) ref=(\S+) key=(\S+) durable=1 tree starts=0 direct=0 relays=0',cases)
        assert len(held)==2 and [h[0]for h in held]==['before-restart','after-restart'] and held[0][1:]==held[1][1:]
        token,person,question,decision,where,key=held[0][1:]
        assert token=='legion-acme-'+issue.lower()+'-architect' and person==saved and question==q[0] and decision=='dispatch:'+identity[2] and where==ref and key.startswith('legion-outbox:')
        final=prefix+'resumed session='+saved+' decision='+decision+' ref='+ref+' key='+key+' direct=1 relays=0 architect launches=1 repeated question=0'
        assert cases.count(final)==1 and cases.index(prefix+'after-restart')<cases.index(final)
        assert cases.count(prefix+'completion ask='+identity[1]+' person-comment='+identity[2]+' session='+saved+' bridge requests=1')==1
        return (group,saved,str(identity[-1]),pid,pairs,decision,key)

def both(text):
    assert '--- FAIL:' not in text and '--- SKIP:' not in text and 'UNKNOWN process observation' not in text
    assert text.count('--- PASS: TestStoppedArchitectAtTheBroker (')==1
    assert text.count('=== RUN   TestStoppedArchitectAtTheBroker/')==2
    bodies=text.split('=== RUN   TestStoppedArchitectAtTheBroker/')[1:]
    assert all(c.startswith(k+'\n') for c,k in zip(bodies,['files','postgres']))
    results=[completed(c,g) for c,g in zip(bodies,['files','postgres'])]
    assert len(set(x[1]for x in results))==2
    return results

refuse(both,text,('independent=','unknown='),('answer starts=1 held requests=1','answer starts=1 held requests=0'),('tree starts=0','tree starts=1'),('durable=1','durable=2'),('direct=0 relays=0','direct=1 relays=0'),('direct=1 relays=0 architect','direct=2 relays=0 architect'),('resumed session=','resumed session=another-'),('after-restart claim=','after-restart claim=replacement-'),('repeated question=0','repeated question=1'),('decision=dispatch:','decision=other:'),('ref=dispatch://','ref=alternate://'),('valid 241-second','unverified'),('process short-lived start rejected','unverified'),('task starts=1 terminal waits=1','task starts=1 terminal waits=0'),('Sandbox watch rejected silent loss of 2','unverified'),('Pod watch rejected silent loss of 1','unverified'),('A03 comments issue=','A03 comments issue=wrong-'),('--- PASS: TestRegisteredPauseBridge','--- SKIP: TestRegisteredPauseBridge'),('foreign registrar denied twice','unchecked'))
print('PAUSED PROOF',both(text))
