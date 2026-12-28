
def checkAuthority(text):
    assert '--- FAIL:' not in text and '--- SKIP:' not in text
    tests=['TestUnrestrictedOriginalBypass','TestProtectedOriginalAndFallback','TestProtectedOriginalAndFallback/admission','TestProtectedOriginalAndFallback/server-restart']
    assert all(text.count('--- PASS: '+n+' (')==1 for n in tests)
    assert text.index('adverse old writer bypass confirmed: fallback plus original')<text.index('fallback won while original staged')<text.index('server rejected late original')<text.index('late batch excluded before any consumer delivery')
    assert text.count('binding controls denied person, project, session, payload, text, missing history, wrong epoch, legacy and wrong revision')==1
    assert text.count('code=10071')==1
    assert text.count('server denied notifications.agent.ses_gate_replaced:')==2 and text.count('server denied notifications.legion.infra.private_outcome.')==1
    assert text.count('rollback of the original handler denied, daemon read allowed and data publish denied')==1
    assert text.count('missing open stays pending for both operations, stale append rejected, winners survive duplicate window')==1
    lost=re.findall(r'recipient disconnected with one pending ack for (\w+) sequence (\d+)',text)
    resumed=re.findall(r'lost ack: original recipient ses_gate_replaced reconnected, redelivered same event (\w+) at sequence (\d+), confirmed acknowledgement', text)
    assert len(lost)==1 and resumed==lost and int(lost[0][1])>0
    event,seq=lost[0]
    assert text.count('actual listener delivered '+event+' to ses_gate_replaced key=legion-outbox:73:1731000000000000')==1
    assert text.count('file server restarted, both outcomes durable, stale revisions rejected, original sequence='+seq+' event='+event)==1
    assert text.count('original delivered once, locked payload, lost acknowledgement and reconnect, late fallback refused')==1
    return (event,seq)
refuse(checkAuthority,text,('--- PASS: TestUnrestrictedOriginalBypass','--- SKIP: TestUnrestrictedOriginalBypass'),('server rejected late original','unchecked'),('code=10071','code=10014'),('server denied notifications.agent.ses_gate_replaced:','missing'),('payload, text, missing history','unchecked'),('missing open stays pending','unchecked'),('reconnected, redelivered same event ','reconnected, redelivered same event 0'),('original sequence=','original sequence=0'),('both outcomes durable','unclear'),('rollback of the original handler denied','unchecked'))
print('PROTECTED OUTCOME',checkAuthority(text))
