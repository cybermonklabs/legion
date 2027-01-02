"""commit.py <message> <parent> <drop-regex or ''> <paths...>: a commit of the working files on a parent, without a scan of the tree."""
import subprocess,sys,os,re,tempfile
W='/legion/workspaces/cybermonklabs/legion/infra-10563.editor-writer'
msg,parent,drop,*paths=sys.argv[1:]
env={**os.environ,'GIT_INDEX_FILE':tempfile.mktemp(dir=os.environ['TMPDIR'])}
git=lambda *a,inp=None: subprocess.run(['git','-C',W,*a],env=env,input=inp,capture_output=True,check=True).stdout.decode().strip()
git('read-tree',parent)
for p in paths:
    data=open(f'{W}/{p}','rb').read()
    if drop and p.endswith('.ts'):
        data=b''.join(l for l in data.splitlines(True) if not re.search(drop.encode(),l))
    blob=git('hash-object','-w','--stdin',inp=data)
    git('update-index','--add','--cacheinfo',f'100644,{blob},{p}')
tree=git('write-tree')
name,mail='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env|={'GIT_AUTHOR_NAME':name,'GIT_AUTHOR_EMAIL':mail,'GIT_COMMITTER_NAME':name,'GIT_COMMITTER_EMAIL':mail}
print(git('commit-tree',tree,'-p',parent,'-m',msg,'-m','Omp-Session: 01a2d467-8955-7654-897e-d348a6a9d852\nLegion-Role: implementer'))
os.unlink(env['GIT_INDEX_FILE'])
