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
C='packages/envoy/cmd/dispatch/'; D='packages/envoy/internal/dispatch/docs/'
sub(C+'main_testhooks.go',
 ('type blockIndexTestWake struct{ wake <-chan struct{} }','type blockIndexTestWake struct{ blocks, forms <-chan struct{} }'),
 ('	return blockIndexTestWake{wake: wakeFor(jobBlockIndexReconciliation, blockIndexTestWakeChannel)}\n',
  '	return blockIndexTestWake{\n		blocks: wakeFor(jobBlockIndexReconciliation, blockIndexTestWakeChannel),\n		forms:  wakeFor(jobRefsFormsReconciliation, blockIndexTestWakeChannel),\n	}\n'),
 ('''func (w blockIndexTestWake) run(ctx context.Context, documents *docs.Service, leases duty.Leases) bool {
	if w.wake == nil {
		return false
	}
	documents.RunBlockIndexReconciliationOnWake(ctx, leases, w.wake)
	return true
}
''','''func (w blockIndexTestWake) runBlocks(ctx context.Context, documents *docs.Service, leases duty.Leases) bool {
	if w.blocks == nil {
		return false
	}
	documents.RunBlockIndexReconciliationOnWake(ctx, leases, w.blocks)
	return true
}

func (w blockIndexTestWake) runForms(ctx context.Context, documents *docs.Service, leases duty.Leases) bool {
	if w.forms == nil {
		return false
	}
	documents.RunRefsFormsReconciliationOnWake(ctx, leases, w.forms)
	return true
}
'''))
sub(C+'main_nohooks.go',('func (blockIndexTestWake) run(context.Context, *docs.Service, duty.Leases) bool { return false }\n',
 'func (blockIndexTestWake) runBlocks(context.Context, *docs.Service, duty.Leases) bool { return false }\n\nfunc (blockIndexTestWake) runForms(context.Context, *docs.Service, duty.Leases) bool { return false }\n'))
sub(C+'startup_store_loops.go',('wakes.blockIndexTest.run(','wakes.blockIndexTest.runBlocks('),
 ('''		documentService.RunRefsFormsReconciliation(ctx, leases.jobs[jobRefsFormsReconciliation], boot.LeaseInterval)
''','''		if !wakes.blockIndexTest.runForms(ctx, documentService, leases.jobs[jobRefsFormsReconciliation]) {
			documentService.RunRefsFormsReconciliation(ctx, leases.jobs[jobRefsFormsReconciliation], boot.LeaseInterval)
		}
'''))
sub(C+'settings_testhooks.go',('let a test wake the real block-index pass when it releases a held worker lease.','let a test wake the real block-index pass, and the pass over the texts whose references are read again, when it releases a held worker lease.'))
sub(D+'block_index_testhooks.go',('type blockIndexSeams struct {','''// RunRefsFormsReconciliationOnWake is the same for the pass over refs_forms_owed.
func (s *Service) RunRefsFormsReconciliationOnWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	drain := newFormsDrain()
	duty.RunWoken(poolguard.WithTransactionTracking(ctx), duty.WokenLoop{
		Lease: RefsFormsLease, Leases: leases, Logger: s.logger, Wake: wake, Retry: blockIndexStep,
		Pass: func(ctx context.Context) time.Time { return time.Now().Add(s.refsFormsTick(ctx, drain)) },
	})
}

type blockIndexSeams struct {'''))
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir=R)); git('read-tree',H,env=env)
for p,t in fixed.items():
    r=subprocess.run(['gofmt','-d'],input=t.encode(),capture_output=True); assert not r.stdout and not r.returncode,(p,r.stderr.decode()[:300],r.stdout.decode()[:600])
    b=git('hash-object','-w','--stdin',inp=t.encode()).strip(); git('update-index','--cacheinfo',f'100644,{b},{p}',env=env)
tree=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
msg='''test(dispatch): the test wake of the block index reaches the forms pass too

A changed scope of questions is drained by the pass over refs_forms_owed now,
which idles 30 seconds and which the test wake did not reach. So each wait for
a late question's links in the two-build tests could take 30 seconds, and the
case ran past its deadline where both servers are this build.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer
'''
AN,AE=git('log','-1','--format=%an%n%ae',H).strip().split('\n'); ce=dict(os.environ,GIT_AUTHOR_NAME=AN,GIT_AUTHOR_EMAIL=AE,GIT_COMMITTER_NAME=AN,GIT_COMMITTER_EMAIL=AE)
c=git('commit-tree',tree,'-p',H,inp=msg.encode(),env=ce).strip(); open(R+'fixhead','w').write(c+'\n'); print('commit',c)
