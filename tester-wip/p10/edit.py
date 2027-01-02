"""edit.py <variant>: break the staging on purpose"""
import sys
F='packages/envoy/internal/dispatch/api/issues/issuekit/rank_order.go'
t=open(F).read()
def put(old,new,n=1):
    global t
    if t.count(old)!=n: print('ZZEDIT',t.count(old),'places for',old[:50]); sys.exit(1)
    t=t.replace(old,new)
v=sys.argv[1]
if v=='none': print('ZZEDIT none'); sys.exit(0)
if v=='noenters': put('bool_or(i.key = any($2::text[]) or i.status','bool_or(i.key = any($2::text[]) and false or i.status')
elif v=='nochain': put("select l.target_key from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'","select l.target_key from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by' and r.key = any($1)")
elif v=='nowaiters': put("select l.issue_key from issue_links l where l.kind = 'blocked_by' and l.target_key = any($1)","select l.issue_key from issue_links l where false and l.target_key = any($1)")
elif v=='all': put('coalesce(array_agg(key order by key) filter (where moved)',"coalesce(array_agg(key order by key) filter (where true)")
else: sys.exit('no variant '+v)
open(F,'w').write(t); print('ZZEDIT',v,'done')
