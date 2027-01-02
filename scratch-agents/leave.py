import re,sys,os
t1=sys.argv[1]; name=t1+"_agent_marks_leave_the_key_fill"
d='internal/dispatch/store/'
p=d+'row_security_classes.go'; s=open(p).read()
for t in ('user_agent_pin','user_agent_read','user_agent_state'):
    s,k=re.subn(r'(\t"'+t+r'": .*?)(\},\n)', lambda m: m.group(1)+', Leaving: "'+name+'"'+m.group(2), s); assert k==1,(t,k)
open(p,'w').write(s)
p=d+'row_security_generated_functions_test.go'; s=open(p).read()
a='\t\tfunc() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses[threadFollows].Leaving) },\n'
assert s.count(a)==1
s=s.replace(a,a+'\t\tfunc() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses["user_agent_read"].Leaving) },\n'); open(p,'w').write(s)
p=d+'row_security_materialize_test.go'; s=open(p).read()
m=re.search(r'\t\tRowSecurityClasses\[threadFollows\]\.Leaving:.*\n',s); assert m
s=s.replace(m.group(0),m.group(0)+'\t\tRowSecurityClasses["user_agent_read"].Leaving: func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses["user_agent_read"].Leaving) },\n'); open(p,'w').write(s)
s=open(os.environ['TMPDIR']+'/ag/key_fill_leaves_agent_marks_test.go').read().replace('T1\n',t1+'\n',1); assert t1 in s
open(d+'key_fill_leaves_agent_marks_test.go','w').write(s)
open(d+'migrations/'+name+'.up.sql','w').close()
