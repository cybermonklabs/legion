def strongerAudit(n,names):
 s=freshAudit(n,names)
 s=sub(s,"    if group=='marker':",r"""    if group=='lifecycle':
        current=re.findall(r'observer observe_answer_process.py clean 24 incomplete 0 paired starts=(?:\s*)(\d+) deferred exits=(?:\s*)(\d+)',cases.replace('starts ','starts=').replace('exits ','exits='))
        assert len(current)==1 and int(current[0][0])>=168 and int(current[0][1])>0,'missing tested exits'
        assert 'observer previous.py clean ' in cases,'original observer'
        return (24,'thread creation races')
    if group=='marker':
        assert len(re.findall(r'pre-marker consumer notifications\.agent\.(\S+) acknowledged unrelated key agent\.\1\.unrelated',cases))==5,'unrelated key controls'
        assert len(re.findall(r'pre-marker consumer notifications\.agent\.(\S+) acknowledged original key agent\.\1\.legion-outbox:\d+:\d+',cases))==1,'original recipient'
        assert re.search(r'durable notice_recorded=true on row (\d+) recipient ses-\S+ key legion-outbox:\1:\d+',cases),'persisted notice'
""")
 s=sub(s,"    if group=='late':",r"""    if group=='late':
        assert cases.count('--- PASS: TestLateListenerCommit (')==2,'listener child'
        assert 'after scan legacy=false first=reconcile wake' in cases and 'stream changed during lookup' in cases,'current delayed commit'
        assert 'after scan legacy=true first=reconcile wake' in cases and 'incomplete notification history' in cases,'legacy delayed commit'
        assert cases.count('decision commits=0')==2,'duplicate decision commit'
""")
 s=sub(s,"for token in ['marker writes=2'", "for token in ['observe_answer_process.py clean 24', 'observer previous.py clean ', 'stream changed during lookup', 'after scan legacy=true', 'decision commits=0', 'marker writes=2'")
 s=sub(s,"        child=re.findall",r"""        calls=re.findall(r'creation syscalls=(\d+) deferred exits=(\d+)',cases)
        assert len(calls)==2 and int(calls[1][0])>=int(pairs[1][0])-1,'unaccounted starts'
        elapsed=re.findall(r'--- PASS: '+test+r' \(([0-9.]+)s\)',cases)
        assert len(elapsed)==1 and 0<float(elapsed[0])<=60,'case time'
        child=re.findall""")
 s=sub(s,"for change in ('valid 241-second", "for change in ('creation syscalls=', 'valid 241-second")
 return s
