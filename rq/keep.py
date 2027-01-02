import subprocess
D="/legion/scratch/tmp/rq/"; G="/legion/repos/github.com/cybermonklabs/legion"; W="/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues/"; S="packages/envoy/internal/dispatch/store/"
base=open(D+"main").read().strip(); head=open(D+"head").read().strip(); L=S+"sqlfunctions_generated.go"; K="refs_decisions_forms_owe_inserted_comment_block_refs"
show=lambda c,f: subprocess.run(["git","-C",G,"show",f"{c}:{f}"],capture_output=True,text=True,check=True).stdout
name=lambda l: l.split('"')[1] if l.startswith('\t"') else None
ns=lambda t:{name(l) for l in t.split("\n") if name(l)}
drop=(ns(show(base,L))-ns(show(head,L)))-{K}; assert len(drop)==9
keep="\n".join(l for l in show(base,L).split("\n") if name(l) not in drop)
assert subprocess.run(["gofmt"],input=keep,capture_output=True,text=True,check=True).stdout==keep
open(W+L,"w").write(keep)
M=W+S+"migrations/20270101050004_drop_comment_block_refs_decisions_trigger.up.sql"; t=open(M).read()
a="drop trigger comment_block_refs_decisions_forms_owed_insert on comment_block_refs;\n-- squawk-ignore ban-drop-function\ndrop function "+K+"();\n"; assert t.endswith(a)
t=t[:-len(a)]+"drop trigger comment_block_refs_decisions_forms_owed_insert on comment_block_refs;\n"
b="-- build that can serve beside this one links as this one does, so a second read changes nothing.\n--\n"; assert t.count(b)==1
t=t.replace(b,b+"-- The function "+K+" stays until its table goes. It has\n-- the longest name in sqlfunctions_generated.go, and gofmt aligns each line of that list to it, so a change\n-- without the name conflicts with each change that adds a function.\n--\n")
open(M,"w").write(t); print(t)
