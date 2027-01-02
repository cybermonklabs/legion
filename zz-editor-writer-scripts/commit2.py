"""commit2.py <message> <parents,comma> <base tree-ish> <root of files> <delete,comma or ''> <paths...>: a commit of files that lie outside the workspace"""
import subprocess,sys,os,tempfile
W='/legion/workspaces/cybermonklabs/legion/infra-10563.editor-writer'
msg,parents,base,root,dele,*paths=sys.argv[1:]
env={**os.environ,'GIT_INDEX_FILE':tempfile.mktemp(dir=os.environ['TMPDIR'])}
git=lambda *a,inp=None: subprocess.run(['git','-C',W,*a],env=env,input=inp,capture_output=True,check=True).stdout.decode().strip()
git('read-tree',base)
for p in paths:
    blob=git('hash-object','-w','--stdin',inp=open(f'{root}/{p}','rb').read())
    git('update-index','--add','--cacheinfo',f'100644,{blob},{p}')
for p in filter(None,dele.split(',')): git('update-index','--force-remove',p)
tree=git('write-tree')
name,mail='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env|={'GIT_AUTHOR_NAME':name,'GIT_AUTHOR_EMAIL':mail,'GIT_COMMITTER_NAME':name,'GIT_COMMITTER_EMAIL':mail}
pp=[x for p in parents.split(',') for x in ('-p',p)]
print(git('commit-tree',tree,*pp,'-m',msg,'-m','Omp-Session: 01a2d467-8955-7654-897e-d348a6a9d852\nLegion-Role: implementer'))
os.unlink(env['GIT_INDEX_FILE'])
