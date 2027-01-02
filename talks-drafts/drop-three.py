import sys
s=sys.stdin.read()
for line in ('RowSecurityClasses["user_agent_read"].Leaving','RowSecurityClasses[askSnoozes].Leaving','dismissedConversationsLeave'):
    l='\t\tfunc() (string, error) { return RowSecurityLeavingSQL('+line+') },\n'
    assert s.count(l)==1,line; s=s.replace(l,'')
sys.stdout.write(s)
