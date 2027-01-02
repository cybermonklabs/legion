# usage: python3 -I funcs.py <base> <commit>...   functions outside tests that run a statement on the four tables, or take the window's lease: same text or not
import re,subprocess,sys
G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git']; N=r'(merge_window|check_run)_(verdicts|post_attempts)|ExclusiveFencedOn\(|leaseMu|reserveCheckWrite\(|ReserveCheckWrite\(|(begin|refuse|confirm)Publication\(|publicationReceipt\(|cancelUnsent\('
def sh(*a): return subprocess.run(G+list(a),capture_output=True,text=True,check=True).stdout
def funcs(c):
    out={}
    fs=subprocess.run(G+['grep','-lE',N,c,'--','packages/envoy/internal/dispatch/mergewindow/*.go','packages/envoy/internal/dispatch/mergebot/*.go','packages/envoy/internal/dispatch/duty/*.go',':!*_test.go'],capture_output=True,text=True).stdout.split()
    for f in fs:
        for m in re.finditer(r'^func (\([^)]*\) )?(\w+)[^\n]*\{\n.*?^\}',sh('show',f),re.M|re.S):
            if re.search(N,m[0]): out[(m[1] or '')+m[2]]=re.sub(r'\s+',' ',m[0])
    return out
b=funcs(sys.argv[1]); print(len(b),'functions at',sys.argv[1][:12])
for c in sys.argv[2:]:
    n=funcs(c); print('\n==',c[:12],len(n),'functions; changed:',[k for k in b if k in n and n[k]!=b[k]],'gone:',[k for k in b if k not in n],'new:',[k for k in n if k not in b])
