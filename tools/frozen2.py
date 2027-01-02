import subprocess,re,sys,os,time,pathlib
D=pathlib.Path(sys.argv[1]); dsn=os.environ['LEGION_TEST_PG_DSN']
b=(D/'sql/base.sql').read_text(); T='(?:merge_window|check_run)_(?:verdicts|post_attempts)'
ddl=[s for s in re.findall(r'^(?:CREATE TABLE|ALTER TABLE|CREATE (?:UNIQUE )?INDEX)[^;]*?;',b,re.M|re.S) if re.match(r'(?:CREATE TABLE|ALTER TABLE(?: ONLY)?) public\.'+T+r'\b|CREATE (?:UNIQUE )?INDEX \S+ ON public\.'+T+r'\b',s) and 'ROW LEVEL' not in s and 'OWNER' not in s]
print('ddl statements',len(ddl))
def psql(url,sql,single=False):
    return subprocess.run(['psql',url,'-XqAt','-v','ON_ERROR_STOP=1']+(['-1'] if single else []),input=sql,capture_output=True,text=True)
def must(r):
    if r.returncode: sys.exit(r.stderr)
    return r.stdout.strip()
def url(db): return re.sub(r'(://[^/]*/)[^?]*',lambda m:m[1]+db,dsn)
def setup(db,up):
    must(psql(dsn,f'drop database if exists {db} with (force);')); must(psql(dsn,f'create database {db};'))
    must(psql(url(db),'create table public.schema_migrations(version bigint primary key);\n'+'\n'.join(ddl)))
    must(psql(url(db),(D/'sql/32.sql').read_text(),True)); must(psql(url(db),(D/'sql'/up).read_text(),True))
def open_(db):
    return subprocess.Popen(['psql',url(db),'-XqAt'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True)
OLD="insert into merge_window_post_attempts(installation,attempted_at) values('installation:stopped',now());"
NEW="insert into check_run_post_attempts(installation,attempted_at,check_name) values('installation:stopped',now(),'merge-window');"


t0=time.time()
def say(*a): print(f'[{time.time()-t0:5.1f}]',*a,flush=True)
def ask(p,sql,mark):
    p.stdin.write(sql+"\n\\echo "+mark+"\n"); p.stdin.flush()
def until(p,mark):
    out=[]
    while True:
        l=p.stdout.readline()
        if not l: return out+['<closed>']
        l=l.strip()
        if l==mark: return out
        out.append(l)
W={'older':OLD,'this':NEW}
for up,sets in (('new.up.sql',(('older',),('this',),('older','older'),('this','this'),('older','this'),('this','older'))),('old.up.sql',(('older',),('this',)))):
    db='cj_frozen_'+up[:3]; setup(db,up); say(up,'set up')
    for ws in sets:
        ps=[open_(db) for _ in ws]; o=open_(db)
        for p in ps+[o]: ask(p,"set idle_in_transaction_session_timeout='15s'; set lock_timeout='14s'; select 1;",'ready')
        for p in ps+[o]: until(p,'ready')
        ask(ps[0],'begin; '+W[ws[0]]+' select clock_timestamp();','held'); first=until(ps[0],'held')[-1]
        for p,w in zip(ps[1:],ws[1:]): ask(p,'begin; '+W[w],'held'); time.sleep(.15)
        ask(o,"select clock_timestamp(); insert into check_run_post_attempts(installation,attempted_at,check_name) values('installation:2',now(),'merge-window'); select extract(epoch from clock_timestamp()-'"+first+"')::numeric(6,2);",'done')
        got=until(o,'done'); ends=[]
        for p in ps:
            try: ask(p,'select 1;','x'); ends.append('ended by the server' if 'idle-in-transaction timeout' in p.communicate(timeout=20)[0] else 'NOT ended')
            except Exception as e: p.kill(); ends.append(repr(e)[:50])
        o.communicate(timeout=20)
        say(up,'| stopped connections:',ws,'| the other write is through',got[-1],'s after the first stop |',ends)
    say('  attempts kept:',must(psql(url(db),"select string_agg(installation,', ' order by id) from check_run_post_attempts")))
db='cj_frozen_new'
say('limit inside | after:',must(psql(url(db),"set idle_in_transaction_session_timeout='15s'; begin; "+NEW+" show idle_in_transaction_session_timeout; rollback; show idle_in_transaction_session_timeout;")).split())
p=open_(db); ask(p,'begin; '+OLD+' set local idle_in_transaction_session_timeout=0;','held'); until(p,'held')
dn=(D/'sql/new.down.sql').read_text(); r=psql(url(db),dn,True); say('down beside a writer: rc',r.returncode,r.stderr.strip().split('\n')[0][:120])
ask(p,'rollback;','x'); p.communicate(timeout=20)
r=psql(url(db),dn,True); say('down again, alone: rc',r.returncode,r.stderr[:100],'| old table:',must(psql(url(db),"select string_agg(installation,',') from merge_window_post_attempts")),'| triggers left:',must(psql(url(db),"select count(*) from pg_trigger where not tgisinternal")))
for db in ('cj_frozen_new','cj_frozen_old'): must(psql(dsn,f'drop database if exists {db} with (force);'))
say('dropped')
