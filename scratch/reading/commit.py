import subprocess,sys,os,tempfile
G='/legion/repos/github.com/cybermonklabs/legion/.git'
base,msgfile=sys.argv[1],os.path.abspath(sys.argv[2])
env={**os.environ,'GIT_INDEX_FILE':tempfile.mktemp(dir='/legion/scratch/tmp/r8402')}
who={'GIT_AUTHOR_NAME':'legion-implementer[bot]','GIT_AUTHOR_EMAIL':'343353655+legion-implementer[bot]@users.noreply.github.com'}
who|={k.replace('AUTHOR','COMMITTER'):v for k,v in who.items()}
def g(*a,inp=None): return subprocess.run(['git','-C',G,*a],input=inp,capture_output=True,check=True,env={**env,**who}).stdout.decode().strip()
g('read-tree',base)
for pair in sys.argv[3:]:
    path,_,src=pair.partition('=')
    if not src: g('update-index','--index-info',inp=f'0 {"0"*40}\t{path}\n'.encode()); continue
    blob=g('hash-object','-w',os.path.abspath(src))
    mode='100755' if os.access(os.path.abspath(src),os.X_OK) else '100644'
    g('update-index','--add','--cacheinfo',f'{mode},{blob},{path}')
tree=g('write-tree'); os.unlink(env['GIT_INDEX_FILE'])
print(g('commit-tree',tree,'-p',g('rev-parse',base),'-F',msgfile))
