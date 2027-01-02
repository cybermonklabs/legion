import subprocess,sys,os,tempfile,re
R='/legion/repos/github.com/cybermonklabs/legion'
def git(*a,env=None,inp=None):
    r=subprocess.run(['git','-C',R,*a],capture_output=True,input=inp,env=env)
    if r.returncode: sys.exit(r.stderr.decode())
    return r.stdout
def commit(parent,edits,msg):
    """edits: {path: bytes or function(old str)->str}"""
    fd,idx=tempfile.mkstemp(dir='/legion/scratch/tmp/rq'); os.close(fd); os.unlink(idx)
    env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME='control',GIT_AUTHOR_EMAIL='control@invalid',GIT_COMMITTER_NAME='control',GIT_COMMITTER_EMAIL='control@invalid')
    git('read-tree',parent,env=env)
    for p,e in edits.items():
        new=e if isinstance(e,str) else e(git('show',parent+':'+p).decode())
        blob=git('hash-object','-w','--stdin',inp=new.encode()).decode().strip()
        git('update-index','--add','--cacheinfo','100644,'+blob+','+p,env=env)
    tree=git('write-tree',env=env).decode().strip()
    os.unlink(idx)
    return git('commit-tree',tree,'-p',parent,'-m',msg,env=env).decode().strip()
M='packages/envoy/internal/dispatch/store/migrations/'
def sub(old,new,count=1):
    def f(s):
        assert s.count(old)>=1,(old); return s.replace(old,new)
    return f
