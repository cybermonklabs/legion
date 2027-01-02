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

import threading
def hold(db,w):
    p=open_(db); p.stdin.write("set idle_in_transaction_session_timeout='15s'; begin;\n"+w+"\n\\echo held\n"); p.stdin.flush(); return p
OTHER="set lock_timeout='14s'; insert into check_run_post_attempts(installation,attempted_at,check_name) values('installation:2',now(),'merge-window');"
t0=time.time()
def say(*a): print(f'[{time.time()-t0:5.1f}]',*a,flush=True)
for up,sets in (('new.up.sql',((OLD,),(NEW,),(OLD,OLD),(NEW,NEW),(OLD,NEW))),('old.up.sql',((OLD,),))):
    db='cj_frozen_'+up[:3]; setup(db,up); say(up,'set up')
    for ws in sets:
        ps=[hold(db,ws[0])]; assert ps[0].stdout.readline().strip()=='held'; t=time.time()
        for w in ws[1:]: ps.append(hold(db,w)); time.sleep(.35)
        r=psql(url(db),OTHER); dt=time.time()-t; outs=[]
        for p in ps:
            try: p.stdin.write('select 1;\n'); outs.append(p.communicate(timeout=8)[0].strip().replace('\n',' ')[:75])
            except Exception as e: p.kill(); outs.append(repr(e)[:60])
        say(up,'| stopped writes:',['older' if w==OLD else 'this' for w in ws],'| another installation waited',f'{dt:.2f}s','rc',r.returncode,r.stderr.strip()[:80],'| stopped:',outs)
    say('  attempts kept:',must(psql(url(db),"select string_agg(installation,', ' order by id) from check_run_post_attempts")))
db='cj_frozen_new'
say('limit inside | after:',must(psql(url(db),"set idle_in_transaction_session_timeout='15s'; begin; "+NEW+" show idle_in_transaction_session_timeout; rollback; show idle_in_transaction_session_timeout;")).split())
p=hold(db,OLD+" set local idle_in_transaction_session_timeout=0;"); p.stdout.readline()
dn=(D/'sql/new.down.sql').read_text(); t=time.time(); r=psql(url(db),dn,True); say('down beside a writer: rc',r.returncode,f'{time.time()-t:.2f}s',r.stderr.strip().split('\n')[0][:120])
p.stdin.write('rollback;\n'); p.communicate(timeout=8)
r=psql(url(db),dn,True); say('down again, alone: rc',r.returncode,r.stderr[:100],'| old table:',must(psql(url(db),"select string_agg(installation,',') from merge_window_post_attempts")),'| triggers left:',must(psql(url(db),"select count(*) from pg_trigger where not tgisinternal")))
for db in ('cj_frozen_new','cj_frozen_old'): must(psql(dsn,f'drop database if exists {db} with (force);'))
say('dropped')
