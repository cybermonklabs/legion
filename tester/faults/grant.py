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

print('# 1. the grant on the function of step 6')
ROLE='t2_plain_app'
for grant in (False,True):
    c=start('on delete cascade'); c.execute(f"do $$ begin if not exists (select from pg_roles where rolname='{ROLE}') then create role {ROLE}; end if; end $$"); c.execute(f'grant {ROLE} to current_user with set true, inherit false')
    c.execute(f"""create function item_exists(b text, n text) returns boolean {DEF} as $$ begin return exists (select from old where (box,name)=(b,n)); end $$;
revoke execute on function item_exists(text,text) from public; revoke execute on function to_new() from public; grant usage on schema public to {ROLE}; grant select, insert, update, delete on boxes, old, new to {ROLE}; insert into boxes values('p')""")
    if grant: c.execute(f"grant execute on function item_exists(text,text) to {ROLE}")
    c.execute(f"set role {ROLE}")
    try: whole(c,'old','p'); trig='the trigger runs without a grant, new holds '+str(read(c,'new','p'))
    except psycopg.Error as e: trig='the trigger fails: '+str(e).splitlines()[0]
    try: got=c.execute("select item_exists('p','n')").fetchone()[0]
    except psycopg.Error as e: got=str(e).splitlines()[0]
    say((got is True)==grant and 'runs' in trig, f"{'with' if grant else 'without'} the grant the build's own call gives: {got}; {trig}")
    # the second release replaces the body: does the grant stand
    c.execute("reset role"); c.execute(f"create or replace function item_exists(b text, n text) returns boolean {DEF} as $$ begin return true; end $$"); c.execute(f"set role {ROLE}")
    try: after=c.execute("select item_exists('p','n')").fetchone()[0]
    except psycopg.Error as e: after=str(e).splitlines()[0]
    say((after is True)==grant, f"   after the second release gives it a new body: {after}"); c.execute("reset role"); c.close()
print('# 2. the form with one trigger, second release: a key of another table that names new')
for deferred in (False,True):
    for order in ('the item, then the row that names it','a second save of the item, then the row'):
        c=start('on delete cascade'); c.execute(f"""create table child(box text, kind text not null default 'note', name text, constraint child_fk foreign key (box,name) references new(box,name) {'deferrable initially deferred' if deferred else ''}); insert into boxes values('p')""")
        if order.startswith('a second'): whole(c,'old','p')
        try:
            with c.transaction(): whole(c,'old','p'); c.execute("insert into child(box,name) values('p','n')")
            got='saved'
        except psycopg.Error as e: got=type(e).__name__+': '+str(e).splitlines()[0]
        want=deferred or order.startswith('a second'); say((got=='saved')==want, f"key {'deferred' if deferred else 'not deferred'} | {order}: {got}; new holds {read(c,'new','p')}, rows of the other table {c.execute('select count(*) from child').fetchone()[0]}"); c.close()
admin(f'drop database if exists {DB} with (force)'); admin(f'drop role if exists {ROLE}'); print('wrong:',bad)
