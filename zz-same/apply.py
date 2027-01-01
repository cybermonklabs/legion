import sys
p="internal/dispatch/refs/decision_nodes.go"; s=open(p).read()
assert s.count("func unheldTypedNodes(")==1
s=s.replace("func unheldTypedNodes(","func unheldTypedNodesNow(")
s=s.replace('import (','import (\n\t"os"\n\t"reflect"',1) if '"reflect"' not in s else s.replace('import (','import (\n\t"os"',1)
open(p,"w").write(s+"\n"+open(sys.argv[1]).read())
