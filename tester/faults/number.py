import os,re,psycopg
DB='t2_one'; A=os.environ['LEGION_TEST_PG_DSN']; DSN=re.sub(r'/[^/?]+(\?|$)',rf'/{DB}\1',A,count=1)
def admin(q):
    with psycopg.connect(A,autocommit=True) as a: a.execute(q)
DEF="language plpgsql security definer set search_path = pg_catalog, public"

admin(f'drop database if exists {DB} with (force)'); admin(f'create database {DB}'); c=psycopg.connect(DSN,autocommit=True)
c.execute("""create table old(seq bigserial primary key, name text unique); create table new(seq bigserial primary key, name text unique, old_number bigint);
insert into old(name) values('gone'),('A'),('B'),('C'); delete from old where name='gone';
create table child(item bigint constraint child_fk references old(seq)); create table plain(edge bigint); create table notes(payload jsonb);
insert into child select seq from old where name='A'; insert into plain select seq from old where name='A'; insert into notes select jsonb_build_object('item',seq) from old where name='A';
insert into new(name,old_number) select name,seq from old order by seq;""")
print('numbers in old', c.execute("select name,seq from old order by seq").fetchall(), 'in new', c.execute("select name,seq from new order by seq").fetchall())
print('rows that the comparison by the kept number finds different:', c.execute("select count(*) from old o full join new n on n.old_number=o.seq where o.name is distinct from n.name").fetchone()[0])
c.execute("alter table child drop constraint child_fk, add constraint child_fk foreign key (item) references new(seq)"); print('the foreign key moves to new with no error')
c.execute("drop table old"); c.execute("alter table new drop column old_number"); print('the third release drops old and the kept number with no error')
for what,q in (('a foreign key',"select n.name from child c join new n on n.seq=c.item"),('a number without a key',"select n.name from plain p join new n on n.seq=p.edge"),('a number inside a JSON value',"select n.name from notes s join new n on n.seq=(s.payload->>'item')::bigint")):
    got=c.execute(q).fetchone()[0]; print('ok   ' if got=='A' else 'WRONG', f"{what} that named A names {got} after the merge")
c.close(); admin(f'drop database if exists {DB} with (force)')
