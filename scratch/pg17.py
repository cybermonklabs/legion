# The tries of dependency_trees_hold on one server, with the function's own text and an issues table of two columns.
import subprocess,sys,time,re
dsn,mig=sys.argv[1:3]
sql=open(mig).read(); i=sql.index('create function public.dependency_trees_hold'); fn=sql[i:sql.index('end $$;',i)+7]
class S:
    def __init__(s): s.p=subprocess.Popen(['psql',dsn,'-AtqX','-v','ON_ERROR_STOP=0'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,bufsize=1)
    def send(s,q): s.p.stdin.write(q+';\n\\echo ~\n'); s.p.stdin.flush()
    def read(s):
        out=[]
        while (l:=s.p.stdout.readline()) and l.strip()!='~': out.append(l.strip())
        if not l: sys.exit('psql ended: '+' '.join(out))
        return ' '.join(out)
    def ask(s,q): s.send(q); return s.read()
see=S(); print(see.ask('select version()')[:24])
see.ask('drop table if exists issues; create table issues (key text primary key, parent_key text); '+"insert into issues values ('R',null),('C','R')"); see.ask('drop function if exists dependency_trees_hold(text[],text)'); print(see.ask(fn) or 'function made')
lock="select pg_advisory_xact_lock%s(x'54524545'::int, hashtext('R'))"
def row(name,marker,hold,other):
    a,b=S(),S()
    a.ask('begin'); a.ask("select set_config('dispatch.dependency_locks','%s',true)"%marker)
    if hold is not None: a.ask(lock%hold)
    b.ask('begin'); pid=b.ask('select pg_backend_pid()'); b.send(lock%other)
    waits='f'
    for _ in range(40):
        waits=see.ask("select count(*)>0 from pg_locks where pid=%s and not granted"%pid)
        if waits=='t' or hold is None: break
        time.sleep(.05)
    time.sleep(.2)
    print(f'{name}: another write waits={waits}: ', a.ask("select dependency_trees_hold(array['C'])") or 'passes')
    a.ask('rollback'); b.read(); b.ask('rollback')
row('a create holds its tree shared','created','_shared','')
row('a create with a blocker holds its tree exclusive, another asks exclusive','created','','')
row('a create with a blocker holds its tree exclusive, another asks shared','created','','_shared')
row('another graph write holds its tree exclusive','tree','','')
row('a create holds no tree, another holds it exclusive','created',None,'')
