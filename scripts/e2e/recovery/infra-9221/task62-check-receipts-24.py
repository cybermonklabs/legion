import json, pathlib, hashlib, re, tarfile
from datetime import datetime, timedelta
from collections import Counter

def receipt(name, n, *, cases=None, rc=None, manifest=None):
    expected=readr(f'task62-main-{n}.sha256')
    pin=readr(f'task62-{n}-input.txt').strip()
    source=readr(f'task62-main-{n}.patch')
    log=readr(name+'.log')
    if rc is None:
        raw=readr(name+'-record.json')
        assert ('run-record.json generation ' in log and f'size {len(raw.encode())} sha256 {digest(raw)}' in log), 'record digest'
        rc=json.loads(raw)
    obj, version=pin.split('=',1)[1].split('#')
    gen, sha=version.split('@')
    inp=rc['inputs']
    assert len(inp)==1 and inp[0]['name']=='task62.patch' and inp[0]['object']==obj and inp[0]['generation']==gen and inp[0]['sha256']==sha==digest(source) and inp[0]['read']['size']==len(source.encode()),'source binding'
    assert 'Receipt base '+main+' / patch '+sha in log and '/work/receipt-evidence/changed.sha256: OK' in log,'base'
    path=R/(name+'.tar.gz')
    archive=hashlib.sha256(path.read_bytes()).hexdigest()
    assert re.search(r'archives?\.tar\.gz|artifacts\.tar\.gz',log) and 'sha256 '+archive in log,'archive digest'
    with tarfile.open(path) as tar:
        entries={x.name.split('/')[-1]:tar.extractfile(x).read().decode() for x in tar if x.isfile()}
    if cases is None:cases=entries['registered.log' if name.startswith('registered') else 'positive.log']
    if manifest is None:manifest=entries['changed.sha256']
    assert manifest==expected and len(expected.splitlines())==136,'manifest'
    ref=rc['predicates']['p1']['reference']
    assert ref['pod_log'].endswith('/'+runsFinal[name]+'/pod.log'),'run identity'
    assert rc['predicates']['p1']['value']=='holds' and 'Complete:CompletionsReached' in rc['job_conditions']['values'] and ref['shell_return_codes']==[0] and ref['exit_markers']==[0] and '\nLEGION_REMOTE_TEST_EXIT=0\n' in log,'job failure'
    assert cases.strip() and not re.search(r'--- (SKIP|FAIL):|^FAIL|^panic:',cases,re.M),'absent, skipped or failed cases'
    seen=Counter(re.findall(r'^--- PASS: (\w+) ',cases,re.M))
    if name.startswith('registered'):
        assert seen==Counter({'TestRegisteredArchitectProcess':2,'TestStoppedArchitectAtTheBroker':1}),'native processes'
        for store in ['files','postgres']:
            assert 'PASS: TestStoppedArchitectAtTheBroker/'+store in cases and store+': foreign registrar refused, native session ' in cases,'native store'
        for token in ['foreign registrar denied twice; neither delivery acknowledged or sent upstream','acting daemon legion-daemon:ACME, one POST after ','valid 241-second stored control rejected by timestamp, no observer timeout','process short-lived start rejected pid=','worker starts=0 all descendants exited','client-go fake Pod: short-lived start caught between identical snapshots, gap unknown','client-go fake Sandbox: short-lived start caught between identical snapshots, gap unknown']:
            assert cases.count(token)==2,token
        intervals={}
        for table,issue,ask,delivery,answer,start,end in re.findall(r'A03 (comments|late_comments) issue=(\S+) ask=(\S+) delivery=(\S+) answer=(\S+) sent=(\S+) answered=(\S+)',cases):
            key=(issue,ask,delivery,answer)
            interval=datetime.fromisoformat(end)-datetime.fromisoformat(start)
            if table=='comments':assert timedelta(0)<=interval<=timedelta(seconds=240),'timestamp window'
            else:assert interval==timedelta(seconds=241),'late timestamp'
            intervals.setdefault(key,set()).add(table)
        assert len(intervals)==2 and all(v=={'comments','late_comments'} for v in intervals.values()),'delivery join'
        for issue,ask,delivery,answer in intervals:
            assert 'ask '+ask+', reply '+answer in cases and 'A04 '+issue+' answer child pid=' in cases and 'A04 '+issue+' process execs=' in cases,'identity and observation'
    else:
        expectedNames=Counter(re.search(r'for check in (.*?); do',readr(name+'.sh'))[1].split())
        if name.startswith('upgrade'):
            expectedNames['TestPauseAcrossSupervisorUpgrade']=2
            for stage in ['upgrade','restart']:
                assert f'legacy stop after {stage}: already queued tester excluded' in cases,'already queued'
                for role in ['architect','implementer']:
                    assert re.search(f'legacy stop after {stage}: {role}: .*unknown pause cause',cases),'missing legacy ambiguity'
        if name.startswith('pause'):
            for token in ['after A to B to C, one decision pass for A, zero direct sends','durable notice_recorded=true','accepted wake completed after restart with one direct send and zero decision relays','two questions across restart: one blocked invocation, one controller notice','a second invocation received its own notice after clearance','abandoned=true: the controller received one decision','abandoned=false: the controller received one decision','Selected: B','/ask/pause-decision']:
                assert token in cases,token
            assert cases.count('resume delivered once to ')==2,'two resumed recipients'
        if name.startswith('listener'):
            assert 'received ordinary=1 wake=0 forward=0' in cases and 'listener suppressed a duplicate direct send' in cases,'listener copy/dedup'
        if name.startswith('answers'):assert 'successor copies=0, original received question and tool result once after reclaim' in cases,'forward'
        assert seen==expectedNames,(seen-expectedNames,expectedNames-seen)
    return sum(seen.values()),digest(cases),archive
