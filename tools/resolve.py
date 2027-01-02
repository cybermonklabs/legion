import re,sys,pathlib
D=pathlib.Path(sys.argv[1])
pat=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.S|re.M)
def one(name,f):
    s=(D/(name+'.txt')).read_text(); assert len(pat.findall(s))==1
    (D/(name+'.res')).write_text(pat.sub(lambda m:f(m[1],m[2]),s))
def rep(s,o,n):
    assert s.count(o)==1,(s.count(o),o); return s.replace(o,n)
one('evaluator.go',lambda a,b:rep(a,'lease: lease, all:','lease: lease, appID: e.GitHub.AppID(), all:'))
def st(a,b):
    a=rep(a,'merge_window_post_attempts a','check_run_post_attempts a')
    a=rep(a,'\t\t\tand a.unresolved','\t\t\tand a.check_name=$4 and a.unresolved')
    return rep(a,'repo, heads, now).Scan','repo, heads, now, windowJournal.checkName).Scan')
one('evaluator_state.go',st)
def rows(a,b):
    assert a==''; l=[x for x in b.splitlines(True) if 'DeferredIndexKey' not in x]; assert len(l)==1 and 'CheckRunJournalKey' in l[0]; return l[0]
one('rows.go',rows)
