import re,sys
root=sys.argv[1]+'/packages/envoy/internal/dispatch/'
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def one(f,fn):
    s=open(root+f).read(); assert len(pat.findall(s))==1,f
    s=pat.sub(lambda m:fn(m.group(1),m.group(2)),s); assert '<<<<' not in s; open(root+f,'w').write(s)
def names(a,b):
    assert set(re.findall(r'"([^"]+)"',b))-set(re.findall(r'"([^"]+)"',a))=={'settlement'}
    assert a.count('"search-windows", "stale-excerpts",')==1
    return a.replace('"search-windows", "stale-excerpts",','"search-windows", "settlement", "stale-excerpts",')
one('store/background.go',names)
one('docs/block_index_event_log_reset_test.go',lambda a,b:a.replace('store.BackendPID(holder)','storetest.ConnOf(holder).PgConn().PID()'))
one('docs/block_index_timed_test.go',lambda a,b:a.replace('store.BackendPID(tx)','storetest.ConnOf(tx).PgConn().PID()'))
