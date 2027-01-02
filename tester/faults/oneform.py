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
for action in ('on update cascade','on delete cascade on update cascade'):
    for drop in (False,True):
        for how in ('an upsert','an update'):
            c=start(action); c.execute("insert into boxes values('p')"); upsert(c,'old','p','five'); upsert(c,'old','p','x')
            if drop: c.execute('alter table old drop constraint old_fk')
            head=f"{action}, old's key {'dropped' if drop else 'in place'}, {how} of the build of release 1"
            c.execute("update boxes set id='q' where id='p'"); before=read(c,'new','q')
            if how=='an upsert': upsert(c,'old','q','c'); n=1
            else: n=update(c,'old','q')
            got=read(c,'new','q'); say(before==('five',2) and got==('five',3), f'{head}: new held {before}, after it {got}, rows changed in old {n}')
            c.close()
admin(f'drop database if exists {DB} with (force)'); print('wrong:',bad)
