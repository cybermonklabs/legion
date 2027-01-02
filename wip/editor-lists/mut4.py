import subprocess,os,sys
P=sys.argv[1]; f=P+'/src/quoted-list-spacing.ts'; s=open(f).read()
M=[('return followsACheckbox || !isAnHtmlBlock(leaf)','return !isAnHtmlBlock(leaf)'),('&& item.children.at(0) === leaf',''),('|| isAnHtmlBlock(block, "words\\n")',''),('isAnHtmlBlock(block, "words\\n")','isAnHtmlBlock(block)'),('return followsACheckbox || !isAnHtmlBlock(leaf)','return true'),('if (only?.type !== "html" || rest.length > 0) return false;','if (only?.type !== "html") return false;')]
M=[M[1],M[5]]
try:
    for a,b in M:
        assert s.count(a)==1,a; open(f,'w').write(s.replace(a,b))
        r=subprocess.run(['bun','test','tests/written-lists.test.ts'],cwd=P,capture_output=True,text=True); t=(r.stdout+r.stderr)
        print([l.strip() for l in t.split('\n') if l.strip().endswith(' fail')],'|',a[:60],'->',b[:40],flush=True)
finally: open(f,'w').write(s)
