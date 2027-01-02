\set ON_ERROR_STOP 0
\set VERBOSITY terse
\pset format unaligned
\pset tuples_only on
\pset null (empty)
set client_min_messages=warning;
\echo == A a trigger of old changes OTHER rows of old at an insert
drop schema public cascade; create schema public;
create table o(id int primary key, box int, v text, w text);
create table n(id int primary key, box int, v text, w text);
create function o2n() returns trigger language plpgsql as $$ begin
 if current_setting('m.q',true)='on' then return null; end if;
 if tg_op='DELETE' then delete from n where id=old.id; return null; end if;
 if exists(select from n where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update n set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into n values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function n2o() returns trigger language plpgsql as $$ begin
 if tg_op='DELETE' then delete from o where id=old.id; return null; end if;
 if exists(select from o where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update o set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into o values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function first() returns trigger language plpgsql as $$ declare made o; begin
 perform set_config('m.q','on',true);
 for i in 1..100 loop
  perform from o where id=new.id for update; exit when found;
  insert into o values(new.*) on conflict(id) do nothing;
  if found then select * into made from o where id=new.id; new.v:=made.v; new.w:=made.w; exit; end if;
 end loop;
 perform set_config('m.q','off',true); return new; end $$;
create trigger a after insert or update of box,v,w or delete on o for each row execute function o2n();
create trigger a after insert or update of box,v,w or delete on n for each row execute function n2o();
create trigger b before insert on n for each row execute function first();
create function k() returns trigger language plpgsql as $$ begin update o set w='past' where box=new.box and id<>new.id; return null; end $$;
create trigger k after insert on o for each row execute function k();
insert into o values(1,7,'x','current'); insert into n values(2,7,'y','current');
select 'row 1: old, new', o.w, n.w from o join n using(id) where id=1;
\echo == B the function of such a trigger points to new before release 2, as the text says
drop schema public cascade; create schema public;
create table o(id int primary key, box int, v text, w text);
create table n(id int primary key, box int, v text, w text);
create function o2n() returns trigger language plpgsql as $$ begin
 if current_setting('m.q',true)='on' then return null; end if;
 if tg_op='DELETE' then delete from n where id=old.id; return null; end if;
 if exists(select from n where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update n set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into n values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function n2o() returns trigger language plpgsql as $$ begin
 if tg_op='DELETE' then delete from o where id=old.id; return null; end if;
 if exists(select from o where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update o set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into o values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function first() returns trigger language plpgsql as $$ declare made o; begin
 perform set_config('m.q','on',true);
 for i in 1..100 loop
  perform from o where id=new.id for update; exit when found;
  insert into o values(new.*) on conflict(id) do nothing;
  if found then select * into made from o where id=new.id; new.v:=made.v; new.w:=made.w; exit; end if;
 end loop;
 perform set_config('m.q','off',true); return new; end $$;
create trigger a after insert or update of box,v,w or delete on o for each row execute function o2n();
create trigger a after insert or update of box,v,w or delete on n for each row execute function n2o();
create trigger b before insert on n for each row execute function first();
create function k() returns trigger language plpgsql as $$ begin update n set w='sealed' where id=new.id; return null; end $$;
create trigger k after insert on o for each row execute function k();
insert into n values(2,7,'y'); insert into o values(3,7,'z');
select 'newer build, older build', (select w from n where id=2), (select w from n where id=3);
select 'old', (select w from o where id=2), (select w from o where id=3);
\echo == E a trigger that stands on both tables from the start
drop schema public cascade; create schema public;
create table o(id int primary key, box int, v text, w text);
create table n(id int primary key, box int, v text, w text);
create function o2n() returns trigger language plpgsql as $$ begin
 if current_setting('m.q',true)='on' then return null; end if;
 if tg_op='DELETE' then delete from n where id=old.id; return null; end if;
 if exists(select from n where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update n set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into n values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function n2o() returns trigger language plpgsql as $$ begin
 if tg_op='DELETE' then delete from o where id=old.id; return null; end if;
 if exists(select from o where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update o set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into o values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function first() returns trigger language plpgsql as $$ declare made o; begin
 perform set_config('m.q','on',true);
 for i in 1..100 loop
  perform from o where id=new.id for update; exit when found;
  insert into o values(new.*) on conflict(id) do nothing;
  if found then select * into made from o where id=new.id; new.v:=made.v; new.w:=made.w; exit; end if;
 end loop;
 perform set_config('m.q','off',true); return new; end $$;
create trigger a after insert or update of box,v,w or delete on o for each row execute function o2n();
create trigger a after insert or update of box,v,w or delete on n for each row execute function n2o();
create trigger b before insert on n for each row execute function first();
create table p(id int primary key, c int default 0); insert into p values(7);
create function k() returns trigger language plpgsql as $$ begin update p set c=c+1 where id=new.box; return null; end $$;
create trigger k after insert on o for each row execute function k(); create trigger k after insert on n for each row execute function k();
insert into o values(1,7); select 'counted for one row', c from p;
\echo == F a trigger of old on "update of" one column, step 4 names every column
drop schema public cascade; create schema public;
create table o(id int primary key, box int, v text, w text);
create table n(id int primary key, box int, v text, w text);
create function o2n() returns trigger language plpgsql as $$ begin
 if current_setting('m.q',true)='on' then return null; end if;
 if tg_op='DELETE' then delete from n where id=old.id; return null; end if;
 if exists(select from n where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update n set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into n values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function n2o() returns trigger language plpgsql as $$ begin
 if tg_op='DELETE' then delete from o where id=old.id; return null; end if;
 if exists(select from o where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update o set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into o values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function first() returns trigger language plpgsql as $$ declare made o; begin
 perform set_config('m.q','on',true);
 for i in 1..100 loop
  perform from o where id=new.id for update; exit when found;
  insert into o values(new.*) on conflict(id) do nothing;
  if found then select * into made from o where id=new.id; new.v:=made.v; new.w:=made.w; exit; end if;
 end loop;
 perform set_config('m.q','off',true); return new; end $$;
create trigger a after insert or update of box,v,w or delete on o for each row execute function o2n();
create trigger a after insert or update of box,v,w or delete on n for each row execute function n2o();
create trigger b before insert on n for each row execute function first();
create function k() returns trigger language plpgsql as $$ begin new.w:='edited'; return new; end $$;
create trigger k before update of v on o for each row execute function k();
insert into o values(1,7,'x'); update n set box=8 where id=1; select 'only box changed; w in old, new', o.w, n.w from o join n using(id);
\echo == D rows that name each other, key with no action
drop schema public cascade; create schema public;
create table o(id int primary key, box int, v text, w text);
create table n(id int primary key, box int, v text, w text);
create function o2n() returns trigger language plpgsql as $$ begin
 if current_setting('m.q',true)='on' then return null; end if;
 if tg_op='DELETE' then delete from n where id=old.id; return null; end if;
 if exists(select from n where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update n set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into n values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function n2o() returns trigger language plpgsql as $$ begin
 if tg_op='DELETE' then delete from o where id=old.id; return null; end if;
 if exists(select from o where id=new.id and (box,v,w) is not distinct from (new.box,new.v,new.w)) then return null; end if;
 if tg_op='UPDATE' then update o set (box,v,w)=(new.box,new.v,new.w) where id=new.id; if found then return null; end if; end if;
 insert into o values(new.*) on conflict(id) do update set (box,v,w)=(excluded.box,excluded.v,excluded.w); return null; end $$;
create function first() returns trigger language plpgsql as $$ declare made o; begin
 perform set_config('m.q','on',true);
 for i in 1..100 loop
  perform from o where id=new.id for update; exit when found;
  insert into o values(new.*) on conflict(id) do nothing;
  if found then select * into made from o where id=new.id; new.v:=made.v; new.w:=made.w; exit; end if;
 end loop;
 perform set_config('m.q','off',true); return new; end $$;
create trigger a after insert or update of box,v,w or delete on o for each row execute function o2n();
create trigger a after insert or update of box,v,w or delete on n for each row execute function n2o();
create trigger b before insert on n for each row execute function first();
alter table o add foreign key(box) references o; alter table n add foreign key(box) references n;
insert into o values(1,null,'a'),(2,1,'b'); delete from o; select 'rows left', count(*) from o;
\echo == D0 the same without a merge
drop schema public cascade; create schema public;
create table o(id int primary key, box int references o, v text); insert into o values(1,null,'a'),(2,1,'b'); delete from o; select 'rows left', count(*) from o;
