import re
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def one(s,a,b):
    assert s.count(a)==1,(a,s.count(a)); return s.replace(a,b)
# depguard: main's two lists without our deleted package
s=rd('depguard.yml.main'); assert s.count('benchtime|delivery/linearhistory|docs/docspeer')==2
ours=rd('depguard.yml.ours'); m=rd('depguard.yml.merged')
def take(m,f):
    return re.sub(r'<<<<<<< [^\n]*\n(.*?)\|\|\|\|\|\|\| [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',lambda x:f(x[1],x[2],x[3]),m,flags=re.S)
wr('depguard.yml.new',take(m,lambda o,b,t:one(t,'delivery/linearhistory|','')))
m=rd('api_v1_end_test.go.merged')
wr('api_v1_end_test.go.new',take(m,lambda o,b,t:t+o.split('\n')[1]+'\n'))
m=rd('row_security_generated_functions_test.go.merged')
wr('row_security_generated_functions_test.go.new',take(m,lambda o,b,t:t+o))
m=rd('row_security_row_orders_test.go.merged')
wr('row_security_row_orders_test.go.new',take(m,lambda o,b,t:''.join(l for l in t.splitlines(True) if 'delivery_pull_requests' not in l)))
m=rd('row_security_migrations.go.merged')
wr('row_security_migrations.go.new',take(m,lambda o,b,t:t))
# the two history steps
s=rd('row_security_comment_acts.go.in')
s=one(s,'''func judgedBeforeCommentActs() []string {
	return slices.DeleteFunc(slices.Clone(judgedEventTypes), ''','''// judgedWithDeployed is judgedEventTypes as each migration before 20270102011700_events_deployed_not_judged renders it.
func judgedWithDeployed() []string {
	types := slices.Clone(judgedEventTypes)
	return slices.Insert(types, slices.Index(types, "issue.eligibility_changed"), "issue.deployed")
}

func judgedBeforeCommentActs() []string {
	return slices.DeleteFunc(judgedWithDeployed(), ''')
wr('row_security_comment_acts.go.new',s)
s=rd('row_security_comment_acts_migrations.go.in')
s=one(s,'''	classes := contentNewestRegistry()
	changed, err''','''	classes := contentBeforeDeployedEnded()
	changed, err''')
wr('row_security_comment_acts_migrations.go.new',s)
s=rd('row_security_deployed_ended.go.in')
s=one(s,'''// judgedWithDeployed is judgedEventTypes as the migrations before deployedEndedMigration render it.
func judgedWithDeployed() []string {
	types := slices.Clone(judgedEventTypes)
	return slices.Insert(types, slices.Index(types, "issue.eligibility_changed"), "issue.deployed")
}

func beforeDeployedEnded(source RowSecurityList) RowSecurityList {
	return beforeEventTypes(cloneRowSecurityClasses(source))
}
''','''func beforeDeployedEnded(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(judgedWithDeployed(), slices.Concat(ownerlessEventTypes, directPostEventTypes, commentActTypes))
	classes["events"] = events
	return classes
}

func contentBeforeDeployedEnded() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeDeployedEnded(RowSecurityClasses))))
}
''')
s=one(s,'''`-- Puts back events_row_security_stamp as ` + milestoneEventsMigration + `.up.sql made it, which judges issue.deployed.
`''','''`-- Puts back events_row_security_stamp as 20270102002800_comment_act_tables.up.sql made it, which judges issue.deployed.
`''')
wr('row_security_deployed_ended.go.new',s)
