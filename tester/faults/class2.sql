\set ON_ERROR_STOP 0
\set VERBOSITY terse
\pset format unaligned
\pset tuples_only on
set client_min_messages=warning;
create function refuse() returns trigger language plpgsql as $$ begin raise exception 'old is closed'; end $$;
\echo == 1. release 2, old has "on delete cascade" and no action on an update of the key: the program deletes the child in new, then changes the key of the parent
create table p1(id int primary key); insert into p1 values (7),(8);
create table o1(id int primary key, parent int not null references p1 on delete cascade, words text);
create table n1(id int primary key, parent int not null references p1 on delete cascade, words text);
insert into o1 values (1,7,'a'),(2,8,'b'); insert into n1 select * from o1;
alter table o1 drop constraint o1_parent_fkey;
create trigger r before insert or update of words on o1 for each statement execute function refuse();
create trigger rd before delete on o1 for each statement when (pg_trigger_depth() = 0) execute function refuse();
\echo control, before the merge (old alone has the child, and the program deletes it there):
begin; alter table o1 disable trigger user; delete from n1 where id=1; delete from o1 where id=1; update p1 set id=70 where id=7; select 'key changed', * from p1 order by 2; rollback;
\echo release 2:
begin; delete from n1 where id=1; update p1 set id=70 where id=7; commit; select 'key changed', * from p1 order by 2;
\echo the same key of new still refuses, while the parent has an item:
update p1 set id=80 where id=8;
\echo == 2. the form with one trigger, release 2: new alone is written, the trigger on old stays; old has a foreign key with no action
create table p2(id int primary key); insert into p2 values (7),(8);
create table o2(id int primary key, parent int not null references p2, words text);
create table n2(id int primary key, parent int not null references p2, words text);
insert into o2 values (1,7,'a'),(2,8,'b'); insert into n2 select * from o2;
create function o2n() returns trigger language plpgsql as $$ begin
 if tg_op='DELETE' then delete from n2 where id=old.id; return null; end if;
 update n2 set words=new.words where id=new.id; if not found then insert into n2 values(new.id,new.parent,new.words); end if; return null; end $$;
create constraint trigger m after insert or update or delete on o2 deferrable initially deferred for each row execute function o2n();
alter table o2 drop constraint o2_parent_fkey;
begin; delete from n2 where id=1; delete from p2 where id=7; commit;
\echo the same key of new still refuses, while the parent has an item:
delete from p2 where id=8;
select 'parents left', * from p2 order by 2;
\echo == 3. release 1, old has a column default that new lacks: a save of the new build names no value for it
create table p3(id int primary key); insert into p3 values (7);
create table o3(id int primary key, parent int not null references p3, words text, state text default 'open');
create table n3(id int primary key, parent int not null references p3, words text, state text default 'open');
create function first3() returns trigger language plpgsql as $$ declare made o3; begin
 perform set_config('merge.quiet','on',true);
 insert into o3(id,parent,words,state) values(new.id,new.parent,new.words,new.state) on conflict(id) do nothing returning * into made;
 if found then new.state := made.state; end if;
 perform set_config('merge.quiet','off',true); return new; end $$;
create trigger s5 before insert on n3 for each row execute function first3();
insert into o3(id,parent,words) values (1,7,'older build'); insert into n3(id,parent,words) values (2,7,'newer build');
select 'old',* from o3 order by 2; select 'new',* from n3;
