import sys,re
root=sys.argv[1]; which=sys.argv[2]
M=root+'/packages/envoy/internal/dispatch/store/migrations/'
p2=M+'20270102050000_marked_writes_share_the_priority_members_key.up.sql'
s=open(p2).read()
def sub(s,a,b):
    assert s.count(a)==1,(a[:60],s.count(a)); return s.replace(a,b)
if which=='trees':
    s=sub(s,"  if v_marker is null or v_marker not in ('tree', 'created') then\n    return;\n  end if;\n  perform pg_catalog.pg_advisory_xact_lock_shared(","  return;\n  perform pg_catalog.pg_advisory_xact_lock_shared(")
elif which=='rows':
    i=s.index("  if pg_catalog.current_setting('dispatch.dependency_locks', true) in ('tree', 'created') then\n    begin\n")
    j=s.index("  end if;\n",i)+len("  end if;\n"); s=s[:i]+s[j:]
elif which=='key':
    i=s.index("  if pg_catalog.current_setting('dispatch.dependency_locks', true) in ('tree', 'created') then\n    perform pg_catalog.pg_advisory_xact_lock_shared")
    j=s.index("  end if;\n",i)+len("  end if;\n"); s=s[:i]+"  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);\n"+s[j:]
open(p2,'w').write(s)
