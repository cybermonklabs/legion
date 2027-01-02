import sys
p=sys.argv[1]; s=open(p).read()
for a,b in (
 (r''', "--corpus", "/dev/null", "--generated"''', ''', "--generated"'''),
 (r'''replace(/^- *\\n {2}- *\\n {4}- *$/m, '- - -')''', r'''replace(/^(.*)- *\\n.* {2}- *$/m, '$1- - -')'''),
 (r'''the shortest "-\\n {2}-\\n {4}[-*]/m''', r'''the shortest ".*-\\n.* {2}-\\n/m'''),
):
    assert s.count(a)==1,a; s=s.replace(a,b)
open(p,'w').write(s)
