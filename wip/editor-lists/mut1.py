import re,sys,subprocess,os
E=sys.argv[1]; m=open(sys.argv[2]).read(); ns={}; exec(re.search(r'^M=\[.*?^\]',m,re.S|re.M).group(0),ns)
L=E+'/src/quoted-list-spacing.ts'; s=open(L).read()
try:
    for n,a,b in ns['M']:
        if not any(w in n for w in sys.argv[3:]): continue
        assert s.count(a)==1,n; open(L,'w').write(s.replace(a,b))
        r=subprocess.run(['bun','test','tests/written-lists.test.ts','--timeout','60000'],cwd=E,capture_output=True,text=True); o=r.stdout+r.stderr
        print('CAUGHT' if r.returncode else 'MISSED',n,re.findall(r'^\(fail\) (.*?) \[',o,re.M)[:1],flush=True)
finally: open(L,'w').write(s)
