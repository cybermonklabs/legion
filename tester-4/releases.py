# usage: python3 -I releases.py <base commit> <commit>...   the statements on the four tables and the code that runs them, each commit against base
import re,subprocess,sys
G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git']; N=r'(merge_window|check_run)_(verdicts|post_attempts)'
def sh(*a): return subprocess.run(G+list(a),capture_output=True,text=True,check=True).stdout
def literals(c):
    r=subprocess.run(G+['grep','-lE',N,c,'--','packages/envoy/*.go',':!*_test.go'],capture_output=True,text=True).stdout.split()
    out={}
    for f in r:
        if '/store/row_security' in f or 'sqlfunctions' in f or 'advisorystore' in f: continue
        s=sh('show',f)
        for m in re.finditer(r'`[^`]*`|"(?:[^"\\\n]|\\.)*"',s):
            if re.search(N,m[0]): out.setdefault(re.sub(r'\s+',' ',m[0]),[]).append(f.split(':',1)[1].rsplit('/',1)[1])
    return out
D=['packages/envoy/internal/dispatch/'+d for d in ('mergewindow','mergebot','duty','githubapp')]
base=literals(sys.argv[1]); print('base',sys.argv[1][:12],len(base),'statements')
for c in sys.argv[2:]:
    now=literals(c); gone=[q for q in base if q not in now]; new=[q for q in now if q not in base]
    files=[l for l in sh('diff','--numstat',sys.argv[1],c,'--',*D).splitlines() if '_test.go' not in l and l.endswith('.go') and 'test/' not in l]
    print(f'\n== {c[:12]}: {len(now)} statements, {len(new)} new, {len(gone)} gone; {len(files)} product files differ')
    for q in new: print('  NEW ',now[q],q[:260])
    for q in gone: print('  GONE',base[q],q[:260])
    print('   '+'; '.join(re.sub(r'packages/envoy/internal/dispatch/','',re.sub(r'\t',' ',l)) for l in files)[:1500])
