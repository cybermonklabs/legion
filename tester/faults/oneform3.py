import os,re,psycopg
DB='t2_one'; A=os.environ['LEGION_TEST_PG_DSN']; DSN=re.sub(r'/[^/?]+(\?|$)',rf'/{DB}\1',A,count=1)
def admin(q):
    with psycopg.connect(A,autocommit=True) as a: a.execute(q)
DEF="language plpgsql security definer set search_path = pg_catalog, public"
def start(action):
    admin(f'drop database if exists {DB} with (force)'); admin(f'create database {DB}')
    c=psycopg.connect(DSN,autocommit=True)
    c.execute(f"""create table boxes(id text primary key);
create table old(box text not null constraint old_fk references boxes {action}, name text, label text, hits int not null default 0, at timestamptz not null default clock_timestamp(), primary key(box,name));
create table new(box text not null constraint new_fk references boxes {action} deferrable initially deferred, kind text default 'note', name text, label text, hits int not null default 0, at timestamptz not null default clock_timestamp(), primary key(box,name));
create function to_new() returns trigger {DEF} as $$ begin
 if tg_op='DELETE' then delete from new where (box,name)=(old.box,old.name); return null; end if;
 update new n set label=new.label,hits=new.hits,at=new.at where (n.box,n.name)=(new.box,new.name) and n.at<=new.at;
 if not found then insert into new(box,name,label,hits,at) values(new.box,new.name,new.label,new.hits,new.at) on conflict do nothing; end if; return null; end $$;
create constraint trigger a_to_new after insert or update of label,hits,at or delete on old deferrable initially deferred for each row execute function to_new();""".replace('old.box','old.box')); return c
def read(c,t,k): return c.execute(f'select label,hits from {t} where box=%s and name=%s',(k,'n')).fetchone()
def upsert(c,t,k,label): c.execute(f"insert into {t}(box,name,label,hits) values(%s,'n',%s,1) on conflict (box,name) do update set hits={t}.hits+1, at=clock_timestamp()",(k,label))
def update(c,t,k): return c.execute(f"update {t} set hits=hits+1, at=clock_timestamp() where box=%s and name='n'",(k,)).rowcount
bad=0
def say(ok,t):
    global bad; bad+=not ok; print('ok   ' if ok else 'WRONG',t)
def whole(c,t,k): return c.execute(f"insert into {t}(box,name,label,hits) values(%s,'n','w',9) on conflict (box,name) do update set label=excluded.label, hits=excluded.hits, at=clock_timestamp()",(k,)).rowcount
def part(c,t,k): return c.execute(f"insert into {t}(box,name,label,hits) values(%s,'n','c',1) on conflict (box,name) do update set hits={t}.hits+1, at=clock_timestamp()",(k,)).rowcount
def upd(c,t,k): return c.execute(f"update {t} set label='w', hits=9, at=clock_timestamp() where (box,name)=(%s,'n')",(k,)).rowcount
KINDS=(('a save of the whole value',whole,('w',9)),('a save that only adds one',part,('five',2)),('an update of the whole value',upd,('w',9)))

def partlabel(c,t,k): return c.execute(f"insert into {t}(box,name,label,hits) values(%s,'n','new label',0) on conflict (box,name) do update set label=excluded.label, at=clock_timestamp()",(k,)).rowcount
def r2(c,k,label,hits): c.execute("insert into new(box,name,label,hits) values(%s,'n',%s,%s) on conflict (box,name) do update set label=excluded.label, hits=excluded.hits, at=clock_timestamp()",(k,label,hits))
print('# 1. no key of a parent changes: the build of release 2 saves in new, then the build of release 1 that still runs')
for had in (True,False):
    for name,f,want in (('a save of the whole value',whole,('w',9)),('a save of the label alone',partlabel,('new label',7)),('a save that only adds one',part,('two',8)),('an update of the whole value',upd,('w',9))):
        c=start('on delete cascade on update cascade'); c.execute("insert into boxes values('p')")
        if had: c.execute("insert into old(box,name,label,hits) values('p','n','five',1)")
        r2(c,'p','two',7); n=f(c,'old','p'); got=read(c,'new','p'); say(got==want,f"old {'has the row from release 1' if had else 'never had the row'} | {name}: wanted {want}, new holds {got}, rows written in old {n}"); c.close()
print('# 2. a key with on delete cascade and no action on an update, dropped before the second release; the parent goes and comes again')
for drop in (False,True):
    for name,f,want in (('a save of the whole value',whole,('w',9)),('a save that only adds one',part,('c',1))):
        c=start('on delete cascade'); c.execute("insert into boxes values('p')"); c.execute("insert into old(box,name,label,hits) values('p','n','five',1)")
        if drop: c.execute('alter table old drop constraint old_fk')
        c.execute("delete from boxes where id='p'"); gone=read(c,'new','p'); c.execute("insert into boxes values('p')"); n=f(c,'old','p'); got=read(c,'new','p')
        say(gone is None and got==want,f"key of old {'gone' if drop else 'stands'} | {name}: wanted {want}, new holds {got}"); c.close()
admin(f'drop database if exists {DB} with (force)'); print('wrong:',bad)
