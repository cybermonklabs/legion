import subprocess, tempfile, os, sys
# reset_ts.py <main> <head> <base>: merge packages/dispatch/e2e/reset.ts; both sides delete a neighbour of refs_one_source_seed_cursor
main, head, base = sys.argv[1:]
G="/legion/repos/github.com/cybermonklabs/legion"; W="/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues/"; F="packages/dispatch/e2e/reset.ts"
show=lambda c: subprocess.run(["git","-C",G,"show",f"{c}:{F}"],capture_output=True,text=True,check=True).stdout
C="  // kept for one release: one-source-ref-repair\n"; K="  refs_one_source_seed_cursor: {\n"
mine=show(head); assert mine.count(K)==1 and C+K not in mine
d=tempfile.mkdtemp(); p=[os.path.join(d,n) for n in ("mine","base","main")]
for q,t in zip(p,(mine.replace(K,C+K),show(base),show(main))): open(q,"w").write(t)
r=subprocess.run(["git","merge-file","-p",*p],capture_output=True,text=True)
assert r.returncode==0, r.stdout[-2000:]
out=r.stdout; assert out.count(C+K)==1; out=out.replace(C+K,K); open(W+F,"w").write(out)
print("reset.ts merged; the comments 'kept for one release' left:", out.count("kept for one release"), "main has", show(main).count("kept for one release"))
