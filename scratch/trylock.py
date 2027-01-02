import subprocess, os, time
dsn=os.environ['LEGION_TEST_PG_DSN']
def sess():
    return subprocess.Popen(['psql',dsn,'-qAtX'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,bufsize=1)
def ask(p,sql):
    p.stdin.write(sql+";\n\\echo @@\n"); p.stdin.flush()
    out=[]
    while True:
        l=p.stdout.readline()
        if l=='' or l.strip()=='@@': return out
        out.append(l.strip())
a,b=sess(),sess()
print(ask(a,"select version()"))
for held,tried in [('','_shared'),('',''),('_shared','_shared'),('_shared','')]:
    ask(a,"begin"); ask(b,"begin")
    ask(a,f"select pg_advisory_xact_lock{held}(7,7)")
    b.stdin.write("select pg_advisory_xact_lock(7,7);\n\\echo @@\n"); b.stdin.flush(); time.sleep(0.5)
    print('held',held or 'excl','try',tried or 'excl','with an exclusive waiter:',ask(a,f"select pg_try_advisory_xact_lock{tried}(7,7)"))
    ask(a,"rollback")
    while b.stdout.readline().strip()!='@@': pass
    ask(b,"rollback")
