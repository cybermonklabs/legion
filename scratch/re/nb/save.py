# commits the overlay and the scratch scripts and notes on nb/base, for the branch infra-8402/reading-editor-save
import glob,os,sys
R=os.environ["TMPDIR"]+"/re/"
exec(open(R+"m/mk.py").read())
B=open(R+"nb/base").read().strip()
files={f:open(R+"w/"+f,"rb").read() for f in open(R+"nb/files.now").read().split()}
names="""post.sh times.md cr/absent.ts cr/lang.ts cr/mark.ts a8.txt c4.txt both.sh all2.sh go2.sh push.sh lintw.sh ins.py one.ts surface.py surface_test.go contract.py mydiff.sh pr.md depart.md slb.ts
m/mk.py m/head m/m3 nb/base nb/files.now nb/message nb/wip.py nb/final.py nb/base.py nb/save.py nb/move.py nb/server-text.json base.merge
nb/state.md mkmirror.sh nb/forall nb/forgo cr/spell.ts cr/o5.ts cr/o6.ts plan.now.md
dump/cmp.ts dump/merge.ts dump/given.json dump/dump_test.go dump/job.sh a7.txt c3.txt a7.run c3.run""".split()
names+=[n[len(R):] for n in glob.glob(R+"sign/*.ts")]+["sign/"+n for n in ("rules.json","rules2.json","misread.json","foot.json")]
for n in names:
    if os.path.exists(R+n): files["scratch/re/"+n]=open(R+n,"rb").read()
    else: print("no",n,file=sys.stderr)
H=open(R+"m/head").read().strip()
print(commit(tree(B,files),[B,H],"scratch: state of the editor's reading with its scripts (INFRA-8402)"))
