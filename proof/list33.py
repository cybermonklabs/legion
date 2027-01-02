import re
s=open('/legion/scratch/tmp/bc/c26/conf33.go').read()
new='''	"block-index", "check-states", "deleted-room", "delivery-sweep", "deploy-fan-out", "deployed-event",
	"edit-notices", "event-cursor", "graph-repair", "issue-ask-repair", "item-blocks", "item-windows",
	"meaning-graph-first-try", "meaning-vector-attach", "merge-bot-tell", "parent-pull-request-move", "parent-statuses",
	"project-order", "pull-request-close", "pull-request-heads", "reference-excerpts", "references", "repository-branch",
	"role-copies", "search-windows", "stale-excerpts",
'''
s,n=re.subn(r'<<<<<<< [^\n]*\n.*?>>>>>>> [^\n]*\n',lambda m:new,s,flags=re.S); assert n==1,n
open('/legion/scratch/tmp/bc/w33/packages/envoy/internal/dispatch/store/background.go','w').write(s)
