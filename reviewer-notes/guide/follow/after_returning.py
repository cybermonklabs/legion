import re,subprocess,sys,os,urllib.parse as u
text=open(sys.argv[1]).read(); base=os.environ['LEGION_TEST_PG_DSN']
sec=text[text.index('### Merging two tables'):text.index('\n## Row security\n')]
blocks=[re.sub(r'^ {3}','',b,flags=re.M) for b in re.findall(r'```sql\n(.*?)```',sec,re.S)]
def block(word):
    got=[b for b in blocks if word in b]; assert len(got)==1,(word,len(got)); return got[0]
loop=block('comes and goes'); cond=block("tg_op = 'DELETE'"); par=block('order by <the order of the older build>'); ref=block('pg_trigger_depth() = 0')
cols=['parent','q','words','state','written_version']
def sub(s,m):
    for k,v in m.items(): s=s.replace(k,v)
    assert '<' not in re.sub(r'<>|<=','',s), s
    return s
loop=loop.replace('do nothing;','do nothing returning * into made;').replace('select * into made from <old> where <key> = new.<key>;','')
def program(off=''):
    l=sub(loop,{'<filled column>':'written_version','<old>':'old_t','<key>':'id','(…) values (…)':'(id,%s) values (new.id,%s)'%(','.join(cols),','.join('new.'+c for c in cols))})
    if off=='made': l=l.replace('new.written_version := made.written_version;','')
    c=sub(cond,{'<the kind of old>':'mark'})
    if off=='distinct': c=c.replace('is distinct from','<>')
    dflt='' if off=='default' else "default 'open'"
    p=sub(par,{'<old>':'old_t','<its parent column>':'parent','<key>':'id','<the order of the older build>':'id'})
    r=ref
    r=r.replace('<name>','refuse_old').replace('<value columns>','words,state,written_version').replace('<old>','old_t').replace('<refuse>','refuse')
    setn=','.join(f'{x}=new.{x}' for x in cols); same='(%s) is not distinct from (%s)'%(','.join(cols),','.join('new.'+x for x in cols))
    vals='new.id,'+','.join('new.'+x for x in cols)
    drop='' if off=='fk' else 'alter table old_t drop constraint old_t_q_fkey;'
    exc="'x'"
    return f"""
\\set VERBOSITY terse
\\pset format unaligned
\\pset tuples_only on
set client_min_messages=warning;
create function ok(what text, yes boolean) returns text language sql as $$ select case when yes then 'ok    ' else 'FAULT ' end || what $$;
create table p(id int primary key, version int); insert into p select g, g*10 from generate_series(1,9) g;
create table q(id int primary key); insert into q select generate_series(1,9);
create table old_t(id int primary key, parent int not null references p on delete cascade on update cascade, q int references q, words text, state text default 'open', written_version int);
create table new_t(id int, kind text, parent int not null references p on delete cascade on update cascade, q int references q, words text, state text {dflt}, written_version int, unique(id,kind));
create function fill() returns trigger language plpgsql as $$ begin select version into new.written_version from p where id=new.parent; return new; end $$;
create function fill_after() returns trigger language plpgsql as $$ begin update old_t o set written_version=p.version from p where p.id=new.parent and o.id=new.id  and o.written_version is null; return null; end $$;
create trigger n_fills after insert on old_t for each row execute function fill_after();
insert into old_t(id,parent,q,words) values (1,1,1,'a'),(2,2,2,'b'),(3,3,3,'c');
insert into new_t values (1,'pin',1,1,'a pin','open',5),(1,null,1,1,'no kind','open',5);
begin;
lock table old_t,new_t,p in share row exclusive mode nowait;
insert into new_t select id,'mark',{','.join(cols)} from old_t;
create function to_new() returns trigger language plpgsql as $$ begin
 if current_setting('merge.quiet',true)='on' then return null; end if;
 if tg_op='DELETE' then delete from new_t where id=old.id and kind='mark'; return null; end if;
 if exists(select from new_t where id=new.id and kind='mark' and {same}) then return null; end if;
 update new_t set {setn} where id=new.id and kind='mark';
 if not found then insert into new_t(id,kind,{','.join(cols)}) values(new.id,'mark',{','.join('new.'+x for x in cols)}); end if; return null; end $$;
create function to_old() returns trigger language plpgsql as $$ begin
 {c}
 if tg_op='DELETE' then delete from old_t where id=old.id; return null; end if;
 if exists(select from old_t where id=new.id and {same}) then return null; end if;
 update old_t set {setn} where id=new.id;
 if not found then insert into old_t(id,{','.join(cols)}) values({vals}); end if; return null; end $$;
create trigger m4 after insert or update of {','.join(cols)} or delete on old_t for each row execute function to_new();
create trigger m4 after insert or update of {','.join(cols)} or delete on new_t for each row execute function to_old();
create function step5() returns trigger language plpgsql as $$ declare made old_t; begin
 if new.kind is distinct from 'mark' then return new; end if;
 perform set_config('merge.quiet','on',true);
 {l}
 perform set_config('merge.quiet','off',true); return new; end $$;
create trigger s5 before insert on new_t for each row execute function step5();
create function step7() returns trigger language plpgsql as $$ begin
 {p}
end $$;
create trigger s7 before delete or update of id on p for each row execute function step7();
commit;
create view differs as select * from (select id,{','.join(cols)} from old_t except select id,{','.join(cols)} from new_t where kind='mark') a union all (select id,{','.join(cols)} from new_t where kind='mark' except select id,{','.join(cols)} from old_t);
\\echo -- release 1
insert into new_t(id,kind,parent,q,words) values (20,'mark',2,2,'n') on conflict(id,kind) do update set words=excluded.words;
select ok('new build, new item: the trigger''s value', (select written_version=20 from new_t where id=20)), ok('and the default', (select state='open' from new_t where id=20 )), ok('equal', not exists(select from differs));
insert into new_t(id,kind,parent,q,words) values (20,'mark',2,2,'n2') on conflict(id,kind) do update set words=excluded.words;
select ok('second save keeps it', (select written_version=20 and words='n2' from new_t where id=20)), ok('equal', not exists(select from differs));
insert into new_t(id,kind,parent,q,words,written_version) values (20,'mark',2,2,'n3',20) on conflict(id,kind) do update set words=excluded.words, written_version=excluded.written_version;
select ok('a save by excluded that gives the value', (select written_version=20 and words='n3' from new_t where id=20)), ok('equal', not exists(select from differs));
insert into old_t(id,parent,q,words) values (21,2,2,'o') on conflict(id) do update set words=excluded.words; update old_t set words='o2' where id=21;
select ok('older build, new item and update', (select written_version=20 and words='o2' and state='open' from new_t where id=21 and kind='mark')), ok('equal', not exists(select from differs));
delete from new_t where id=1 and kind='pin'; delete from new_t where id=1 and kind is null;
select ok('rows of another kind go alone', exists(select from old_t where id=1) and exists(select from new_t where id=1 and kind='mark'));
begin; delete from new_t where id=3; delete from q where id=3; commit;
select ok('child, then its parent with no action', not exists(select from q where id=3)), ok('equal', not exists(select from differs));
update p set id=50 where id=2; select ok('key of a parent', (select count(*)=3 from new_t where parent=50)), ok('equal', not exists(select from differs));
delete from p where id=1; select ok('a parent with items', not exists(select from new_t where id=1)), ok('equal', not exists(select from differs));
\\echo -- release 2
begin;
lock table old_t,new_t,q in access exclusive mode nowait;
select ok('the last comparison', not exists(select from differs));
{drop}
create function fill_after_new() returns trigger language plpgsql as $$ begin update new_t o set written_version=p.version from p where p.id=new.parent and o.id=new.id and o.kind='mark' and o.written_version is null; return null; end $$;
create trigger n_fills after insert on new_t for each row when (new.kind='mark') execute function fill_after_new();
drop trigger n_fills on old_t;
drop trigger m4 on old_t; drop trigger m4 on new_t; drop trigger s5 on new_t;
create function refuse() returns trigger language plpgsql as $$ begin raise exception 'old is closed'; end $$;
{r}
commit;
insert into new_t(id,kind,parent,q,words) values (30,'mark',4,4,'r2') on conflict(id,kind) do update set words=excluded.words;
select ok('a new item', (select written_version=40 and state='open' from new_t where id=30));
begin; delete from new_t where id=20; delete from new_t where id=21; delete from new_t where id=2; delete from q where id=2; commit;
select ok('child, then its parent with no action', not exists(select from q where id=2));
select ok('old still has the rows', (select count(*)=3 from old_t where q=2));
update p set id=60 where id=50; select ok('key of a parent that has rows in old alone', exists(select from p where id=60));
delete from p where id=60; select ok('a parent that has rows in old alone', not exists(select from p where id=60));
\\echo (two refusals follow: new keeps its key, old is closed)
delete from q where id=4;
insert into old_t(id,parent) values (99,4);
select ok('q 4 stays', exists(select from q where id=4)), ok('old took nothing', not exists(select from old_t where id=99));
\\echo -- release 3
create or replace function step7() returns trigger language plpgsql as $$ begin if tg_op = 'UPDATE' then return new; end if; return old; end $$;
drop view differs; drop table old_t;
update p set id=70 where id=4; delete from p where id=70;
select ok('a parent changes and goes', not exists(select from new_t where id=30) and not exists(select from p where id=70));
"""
for off in ['','made']:
    db='rev10502_follow'
    psql=lambda dsn,**k: subprocess.run(['psql',dsn,'-q']+k.pop('a',[]),capture_output=True,text=True,**k)
    psql(base,a=['-c',f'drop database if exists {db}']); psql(base,a=['-c',f'create database {db}'])
    r=psql(u.urlunsplit(u.urlsplit(base)._replace(path='/'+db)),input=program(off))
    out=(r.stdout+('\n[errors]\n'+r.stderr if r.stderr else ''))
    print('#####', 'the guide as written' if not off else f'control without "{off}"')
    print(out if not off else '\n'.join(l for l in out.splitlines() if 'FAULT' in l or 'ERROR' in l))
    psql(base,a=['-c',f'drop database {db}'])
