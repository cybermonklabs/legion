import subprocess,os,tempfile,sys
G='/legion/repos/github.com/cybermonklabs/legion'; R='/legion/scratch/tmp/rq/'; H=open(R+'head').read().strip()
def git(*a,inp=None,env=None):
    r=subprocess.run(['git','-C',G,*a],input=inp,capture_output=True,env=env)
    if r.returncode: sys.exit(r.stderr.decode()[:500])
    return r.stdout.decode()
p='packages/envoy/cmd/dispatch/twobuild_reference_queue_test.go'; t=git('show',f'{H}:{p}')
old='''		if strings.Contains(line, "does not exist (SQLSTATE") {
			t.Errorf("the previous build misses a thing this build's migrations took: %s", line)
		}
'''
new='''		if !strings.Contains(line, "does not exist (SQLSTATE") {
			continue
		}
		if strings.Contains(line, "refs_") || strings.Contains(line, "block_grammar_") {
			t.Errorf("the previous build misses a thing of the queues of references: %s", line)
		}
'''
assert t.count(old)==1; t=t.replace(old,new)
r=subprocess.run(['gofmt','-d'],input=t.encode(),capture_output=True); assert not r.stdout and not r.returncode,r
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir=R)); git('read-tree',H,env=env)
b=git('hash-object','-w','--stdin',inp=t.encode()).strip(); git('update-index','--cacheinfo',f'100644,{b},{p}',env=env); tree=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
AN,AE=git('log','-1','--format=%an%n%ae',H).strip().split('\n'); ce=dict(os.environ,GIT_AUTHOR_NAME=AN,GIT_AUTHOR_EMAIL=AE,GIT_COMMITTER_NAME=AN,GIT_COMMITTER_EMAIL=AE)
msg='''test(dispatch): the two-build test reads the errors about the queues alone

main now removes the older search upkeep in the background, and a release before
it logs an error for each of three indexes that it can no longer build. Those
errors say nothing about the queues of references.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer
'''
c=git('commit-tree',tree,'-p',H,inp=msg.encode(),env=ce).strip(); open(R+'newhead','w').write(c+'\n'); print(c)
