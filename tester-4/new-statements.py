# usage: python3 -I new-statements.py <head>   each SQL literal outside tests and migrations that names one of the four
# tables and does not stand word for word at 3242e09c; the last column says whether it names check_name or goes by id
import re,subprocess,sys
G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git']; N=r'(merge_window|check_run)_(verdicts|post_attempts)'
def literals(c):
    r=subprocess.run(G+['grep','-lE',N,c,'--','packages/envoy/*.go',':!*_test.go'],capture_output=True,text=True,check=True).stdout.split()
    out={}
    for f in r:
        s=subprocess.run(G+['show',f],capture_output=True,text=True,check=True).stdout
        for m in re.finditer(r'`[^`]*`|"(?:[^"\\\n]|\\.)*"',s):
            if re.search(N,m[0]): out.setdefault(re.sub(r'\s+',' ',m[0]),(f.split(':',1)[1],s.count('\n',0,m.start())+1))
    return out
was,now=literals('3242e09c2d9bf7d83327a4afa0954aa5fa29ad0a'),literals(sys.argv[1])
print(len(was),'literals at 3242e09c,',len(now),'at',sys.argv[1][:12])
for q,(f,n) in now.items():
    if q in was: continue
    how='check_name' if 'check_name' in q else 'by id' if re.search(r'\bwhere (\w+\.)?id ?=',q) else 'NEITHER: read it'
    print(f'\n## {f}:{n}  [{how}]\n{q}')
