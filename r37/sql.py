acts=open('acts.up.sql').read(); up=open('dep.up.sql').read(); down=open('dep.down.sql').read(); mile=open('mile.up.sql').read()
A='create or replace function public.events_row_security_stamp() returns trigger\n'; Z='revoke all on function public.events_row_security_stamp() from public;\n'
def fn(s):
    i=s.index(A); j=s.index(Z)+len(Z); return s[:i],s[i:j],s[j:]
h,old,t=fn(up); assert t==''
hd,oldd,td=fn(down); assert td==''
assert fn(mile)[1]==oldd, "the old down text is the milestone text"
f=fn(acts)[1]; n=f.count("'issue.deployed', "); print('issue.deployed in the text of 002800:',n); assert n>=1
open('dep.up.sql.new','w').write(h+f.replace("'issue.deployed', ",''))
open('dep.down.sql.new','w').write("-- Puts back events_row_security_stamp as 20270102002800_comment_act_tables.up.sql made it, which judges issue.deployed.\n"+f)
