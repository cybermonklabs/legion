"""edit.py <variant>: break the staging on purpose"""
import sys
F='packages/envoy/internal/dispatch/deliveryrank/affected.go'
t=open(F).read()
def put(old,new,n=1):
    global t
    if t.count(old)!=n: print('ZZEDIT',t.count(old),'places for',old[:50]); sys.exit(1)
    t=t.replace(old,new)
v=sys.argv[1]
if v=='none': print('ZZEDIT none'); sys.exit(0)
if v=='noenters': put('or i.key = any(array(select key from seeds where enters))','or false and i.key = any(array(select key from seeds where enters))')
elif v=='nochain': put("select l.target_key, r.moves from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'","select l.target_key, r.moves from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by' and r.key = any($1)")
elif v=='nowaiters': put("where s.gate or s.links and","where s.gate and false or s.links and")
elif v=='nolinks': put("where s.gate or s.links and","where s.gate or false and")
elif v=='alwayslinks': put("s.links and issue_planned_blocker_delivery_enabled()","s.links")
elif v=='all': put('coalesce(array_agg(key order by key) filter (where moved)',"coalesce(array_agg(key order by key) filter (where true)")
elif v=='nomoves': put('bool_or(a.moves and (','bool_or((a.moves or true) and (')
else: sys.exit('no variant '+v)
open(F,'w').write(t); print('ZZEDIT',v,'done')
