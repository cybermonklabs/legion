import re
D='packages/envoy/internal/dispatch/store/'
def ours(s):
    return re.sub(r'<<<<<<< [^\n]*\n(.*?)=======\n.*?>>>>>>> [^\n]*\n',r'\1',s,flags=re.S)
def sub(s,a,b,n=1):
    assert s.count(a)==n,(a,s.count(a)); return s.replace(a,b)
p=D+'advisorystore/rows.go'; s=ours(open(p).read())
s=sub(s,'&Migration, &DeliveryChangeLog,','&Migration,')
s,n=re.subn(r'\t"delivery_change(_log|s_drain)": +\{&DeliveryChangeLog\},\n','',s); assert n==2
open(p,'w').write(s)
p=D+'advisorystore/families.go'; s=open(p).read()
s,n=re.subn(r'\tDeliveryChangeLog = Row\{\n.*?\n\t\}\n','',s,flags=re.S); assert n==1; open(p,'w').write(s)
p=D+'retired_indexes_test.go'; s=ours(open(p).read())
s=sub(s,', "public.delivery_run_jobs_failed"},\n\trecordIndexes, []string{"public.issues_in_flight"}, narrowIndexes',',\n\t"public.issues_in_flight"}, narrowIndexes'); open(p,'w').write(s)
p=D+'row_security_relationships.go'; s=ours(open(p).read())
s=sub(s,'''"commit_pull_reads", "delivery_changes", "delivery_changes_pending",
	"delivery_pull_requests", "delivery_run_jobs", "delivery_run_warnings", "delivery_runs", "delivery_session_group_members",
	"delivery_session_groups", "delivery_settings", "deploys",''','''"commit_pull_reads",
	"deploys",'''); open(p,'w').write(s)
