import os,re,psycopg
DB='t2_one'; A=os.environ['LEGION_TEST_PG_DSN']; DSN=re.sub(r'/[^/?]+(\?|$)',rf'/{DB}\1',A,count=1)
def admin(q):
    with psycopg.connect(A,autocommit=True) as a: a.execute(q)
DEF="language plpgsql security definer set search_path = pg_catalog, public"

for action,dropped in (('on update cascade',False),('on update cascade',True),('on delete cascade on update cascade',False)):
    admin(f'drop database if exists {DB} with (force)'); admin(f'create database {DB}'); c=psycopg.connect(DSN,autocommit=True)
    c.execute(f"""create table boxes(id text primary key);
create table old(box text not null constraint old_fk references boxes {action}, name text, label text, owed boolean not null default false, primary key(box,name));
create table new(box text not null constraint new_fk references boxes {action}, name text, label text, primary key(box,name));
create function refuse() returns trigger language plpgsql as $$ begin raise exception 'the values of this table live in new'; end $$;
insert into boxes values('p'); insert into old values('p','n','five'); insert into new values('p','n','five');
create trigger no_value before update of label on old for each statement execute function refuse();""")
    if dropped: c.execute('alter table old drop constraint old_fk')
    c.execute("update old set owed=true where box='p'"); c.execute("update boxes set id='q' where id='p'")
    got=c.execute("select n.box, n.label, coalesce(o.owed,false) from new n left join old o using (box,name)").fetchone()
    lost=c.execute("select o.box from old o left join new n using (box,name) where o.owed and n.box is null").fetchall()
    print('ok   ' if got[2] else 'WRONG', f"{action} | key of old {'gone, as the second release drops it' if dropped else 'stands'} | the item and whether its work is owed: {got}, marks with no item: {lost}"); c.close()
admin(f'drop database if exists {DB} with (force)')
