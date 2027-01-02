import subprocess,os,tempfile,sys
G='/legion/repos/github.com/cybermonklabs/legion'; R='/legion/scratch/tmp/rq/'; H=open(R+'newhead').read().strip()
def git(*a,inp=None,env=None):
    r=subprocess.run(['git','-C',G,*a],input=inp,capture_output=True,env=env)
    if r.returncode: sys.exit(f'git {a[0]}: {r.stderr.decode()[:500]}')
    return r.stdout.decode()
fixed={}
def sub(p,*pairs):
    t=git('show',f'{H}:{p}')
    for a,b in pairs:
        assert t.count(a)==1,(p,a,t.count(a)); t=t.replace(a,b)
    fixed[p]=t
C='packages/envoy/cmd/dispatch/'
sub(C+'twobuild_documents_test.go',
 ("""		var queued, indexed bool
		var owed string
		if err := builds.database.Pool.QueryRow(reading, `
			select exists (select 1 from refs_forms_owed where id = $1::uuid),
			       coalesce((select b.version""","""		var indexed bool
		var owed string
		if err := builds.database.Pool.QueryRow(reading, `
			select coalesce((select b.version"""),
 ("""			       coalesce((select string_agg(kind, ', ' order by kind) from refs_forms_owed where id = $1::uuid), '')
		`, artifactID).Scan(&queued, &indexed, &owed); err != nil {""","""			       coalesce((select string_agg(o.kind, ', ' order by o.kind) from refs_forms_owed o
			                 where o.id = $1::uuid and (o.kind <> 'scope'
			                   or exists (select from refs_grammar_owed g where g.kind = o.kind and g.id = o.id))), '')
		`, artifactID).Scan(&indexed, &owed); err != nil {"""),
 ("""			!queued && indexed
""","""			owed == "" && indexed
"""))
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir=R)); git('read-tree',H,env=env)
for p,t in fixed.items():
    r=subprocess.run(['gofmt','-d'],input=t.encode(),capture_output=True); assert not r.stdout and not r.returncode,(p,r.stderr.decode()[:300],r.stdout.decode()[:600])
    b=git('hash-object','-w','--stdin',inp=t.encode()).strip(); git('update-index','--cacheinfo',f'100644,{b},{p}',env=env)
tree=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
msg='''test(dispatch): a scope row that either queue lost is settled in the two-build tests

The tests of two tuple stores run the previous build alone on the new schema.
That build reads a document's scope row in refs_grammar_owed and leaves the one
in refs_forms_owed, so the wait for a document to owe no re-index never ended.
One write puts the row into both queues, and the build that runs takes it from
its own.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer
'''
AN,AE=git('log','-1','--format=%an%n%ae',H).strip().split('\n'); ce=dict(os.environ,GIT_AUTHOR_NAME=AN,GIT_AUTHOR_EMAIL=AE,GIT_COMMITTER_NAME=AN,GIT_COMMITTER_EMAIL=AE)
c=git('commit-tree',tree,'-p',H,inp=msg.encode(),env=ce).strip(); open(R+'fixhead','w').write(c+'\n'); print('commit',c)
