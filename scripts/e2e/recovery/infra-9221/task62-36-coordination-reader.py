
first=evidence(['fence36'])['fence36']
assert first['shell']==first['exit_markers']==[1] and 'Failed:PodFailurePolicy' in first['conditions']
assert first['files']['old_listener_test.go']==digest(readr('ackwire36-listener.go'))
assert first['files']['late_listener_test.go']==digest(readr('fence36-listener.go'))
assert first['files']['fence.patch']==digest(readr('fence36.patch'))
assert first['files']['late_daemon_test.go']==digest(readr('fence36-daemon.go'))

def reconnect(c):
    lost=re.findall(r'recipient disconnected with one pending ack for (\w+) sequence (\d+)',c)
    resumed=re.findall(r'lost ack: original recipient ses_gate_replaced reconnected, redelivered same event (\w+) at sequence (\d+), confirmed acknowledgement',c)
    assert len(lost)==1 and lost==resumed and int(lost[0][1])>0,'ack sequence or event'
    delivered=re.findall(r'actual listener delivered (\w+) to ses_gate_replaced key=(legion-outbox:\d+:\d+)',c)
    assert len(delivered)==1 and delivered[0][0]==lost[0][0],'recipient'
    assert c.count('--- PASS: TestLateListenerCommit (')==1
    return delivered[0],lost[0][1]


probes={'TestFenceFallbackBeforePublish': 'fallback', 'TestFenceAdmittedBeforeFallback': 'admitted', 'TestFenceCrashAfterAdmission': 'crash', 'TestFenceExpiresAfterAdmission': 'expired-admission', 'TestFenceExpiresAfterFallback': 'expired-fallback', 'TestFenceDoesNotConstrainOldListener': 'old'}
def outcomes(text):
    assert '--- SKIP:' not in text and '--- FAIL:' not in text
    result={}
    for name,mode in probes.items():
        c=section(text,name)
        assert c.count('--- PASS: '+name+' (')==1
        stored=mode not in ('fallback','crash')
        won=mode not in ('admitted','crash')
        assert f'before release mode={mode} row={int(not won)} decision commits={int(won)}' in c
        slots=re.findall(r'reservation '+mode+r' name=(probe-\w+) requested=(\w+) stored=(\w+) create=(.*?) ttl=(\S+) filter=notifications.agent.ses_gate_replaced max_ack_pending=1 delivered=0 pending=\d+',c)
        assert slots and len(set(x[0] for x in slots))==1 and len(slots)==c.count('requested=') and 'reservation deliveries=1' not in c,slots
        slot=slots[0][0]
        witness=re.findall(r'bounded observer name=(\S+) ttl=1m0s initial delivered=0',c)
        assert len(witness)==1 and witness[0]!=slot and c.count('observer cleanup confirmed '+witness[0]+', reservation absent '+slot)==1
        assert all(ttl==('500ms' if mode.startswith('expired-') else '4s')for _,_,_,_,ttl in slots)
        assert all('err_code=10148 description=consumer already exists' in response for _,a,b,response,_ in slots if a!=b)
        if mode=='crash':
            assert 'default observer disappeared, unknown without the bounded witness' in c
            assert c.count('requested=fallback stored=listener create=nats: API error: code=400 err_code=10148')==2
        if mode=='old':assert not any(side=='listener' for _,side,_,_,_ in slots)
        if mode=='expired-admission':assert c.index('expired confirmed')<c.index('requested=fallback')<c.index('real receipt')
        if mode=='expired-fallback':assert c.index('expired confirmed')<c.index('requested=listener')<c.index('real receipt')
        assert all((a==b)==(e=='<nil>') for _,a,b,e,_ in slots)
        assert slots[0][1]==('fallback' if mode in ('fallback','expired-fallback','old') else 'listener')
        if mode in ['admitted','crash','fallback']:assert any(a!=b for _,a,b,_,_ in slots)
        assert c.count('expired confirmed '+slot+' owner=')==(2 if mode.startswith('expired-') else 1)
        assert 'reservation deliveries=0' in c
        if stored:
            (event,key),seq=reconnect(c)
            assert 'key=agent.ses_gate_replaced.'+key+' event='+event in c
            assert f'after cleanup mode={mode} delivered=true event={event} sequence={seq} ack_floor={seq} stream retained=true' in c
        else:
            assert f'after cleanup mode={mode} delivered=false event= sequence=0 ack_floor=0 stream retained=false' in c
            assert not any(s in c for s in ['real receipt legacy=', 'lost ack:', 'actual listener delivered '])
        if mode=='crash':
            assert 'confirmed one listener exit 87 between admission and publish' in c and 'crashed before storage: replay held' in c
            result[mode]='UNKNOWN after crash'
        else:
            if mode=='fallback':assert 'authenticated listener refused before publish' in c
            expected=f'observed mode={mode} stored={str(stored).lower()} controller commits={int(won)} publications={int(won)} sends=1 duplicate={str(stored and won).lower()}'
            assert expected in c,expected
            result[mode]='duplicate' if stored and won else ('one original' if stored else 'one controller')
    return result

second=evidence(['bounded36'])['bounded36']
assert second['shell']==second['exit_markers']==[0] and 'Complete:CompletionsReached' in second['conditions']
for file in ['agent_message.go','api.go','fence.patch','old_listener_test.go','late_listener_test.go','copies_test.go']:
    assert second['files'][file]==first['files'][file]
assert second['files']['late_daemon_test.go']==digest(readr('bounded36-daemon.go'))
text=readr('bounded36-cases.log')
refuse(outcomes,text,('err_code=10148','err_code=10014'),('row=0 decision commits=1','row=1 decision commits=1'),('confirmed one listener exit 87','missing crash'),('max_ack_pending=1 delivered=0','max_ack_pending=1 delivered=2'),('reservation deliveries=0','reservation deliveries=1'),('redelivered same event ','redelivered same event 0'),('stream retained=true','stream retained=false'),('stored=true controller commits=1','stored=true controller commits=0'),('expired confirmed ','expiry missing '),('observer cleanup confirmed','missing cleanup'),('default observer disappeared','unknown'),('ttl=500ms','ttl=4s'),('duplicate=true','duplicate=false'))
print('MEASURED OUTCOMES',outcomes(text))
