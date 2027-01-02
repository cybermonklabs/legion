import os,sys
R=os.environ["TMPDIR"]+"/re/"
exec(open(R+"m/mk.py").read())
B=open(R+"nb/base").read().strip()
files={f:open(R+"w/"+f,"rb").read() for f in open(R+"nb/files.now").read().split()}
for f in sys.argv[1:]: files["packages/proof-editor/tests/scratch/"+os.path.basename(f)]=open(f,"rb").read()
print(commit(tree(B,files),[B],"scratch: work of the editor's reading, for a Job (INFRA-8402)"))
