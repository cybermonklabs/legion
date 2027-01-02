# usage: python3 -I writers.py <commit>...   every statement outside tests that inserts, updates or deletes in the four tables: file, line, function, and the line that sends it; then every SQL function or trigger of the migrations that does
import re,subprocess,sys
G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git']; T=r'(?:public\.)?(?:merge_window|check_run)_(?:verdicts|post_attempts)'
W=re.compile(r'(insert into|update|delete from)\s+'+T+r'\b',re.I)
def sh(*a): return subprocess.run(G+list(a),capture_output=True,text=True,check=True).stdout
for c in sys.argv[1:]:
    print('########',c)
    fs=subprocess.run(G+['grep','-liE','(merge_window|check_run)_(verdicts|post_attempts)',c,'--','packages/envoy',':!*_test.go',':!*.md',':!*.down.sql'],capture_output=True,text=True).stdout.split()
    for f in fs:
        s=sh('show',f); name=f.split(':',1)[1].replace('packages/envoy/','')
        for m in W.finditer(s):
            n=s.count('\n',0,m.start())
            if f.endswith('.go'):
                fn=re.findall(r'^func (?:\([^)]*\) )?(\w+)',s[:m.start()],re.M); L=s.split('\n')
                k=n
                while k>n-6 and not re.search(r'(Exec|Query|QueryRow|exec|query|queryRow)\(|statement :?=',L[k]): k-=1
                print(f"  {name}:{n+1} {fn[-1] if fn else '-'}: {L[k].strip()[:150]}")
            elif f.endswith('.sql'):
                fn=re.findall(r'create (?:or replace )?function (?:public\.)?(\w+)',s[:m.start()],re.I)
                body=s[:m.start()]; inside=bool(fn) and body.count('$$')%2==1 or bool(re.search(r'AS \$\w*\$(?:(?!\$\w*\$;).)*$',body[-20000:],re.S))
                print(f"  SQL {name.rsplit('/',1)[1]}:{n+1} {'in function '+fn[-1] if inside and fn else 'top level'}: {s[m.start():m.end()]}")
            else: print('  OTHER',name,n+1)
