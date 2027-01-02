\set ON_ERROR_STOP 0
\set VERBOSITY terse
\pset format unaligned
\pset tuples_only on
set client_min_messages=warning;
\echo == the view: new has a unique index on old's key columns alone
create table n(id bigserial primary key, box text, kind text not null default 'note', name text, label text); create unique index on n(box,name);
create view o as select box,name,label from n where kind='note';
insert into o values('a','x','1') on conflict (box,name) do update set label=excluded.label;
insert into o values('a','x','2') on conflict (box,name) do update set label=excluded.label; select 'rows and label', count(*), max(label) from o;
\echo == the form with one trigger: new's key with restrict, deferrable initially deferred
create table p(id int primary key); insert into p values (7);
create table o3(id int primary key, parent int not null references p on delete restrict); create table n3(id int primary key, parent int not null references p on delete restrict deferrable initially deferred);
insert into o3 values (1,7); insert into n3 values (1,7);
create function f() returns trigger language plpgsql as $$ begin if tg_op='DELETE' then delete from n3 where id=old.id; end if; return null; end $$;
create constraint trigger m after insert or update or delete on o3 deferrable initially deferred for each row execute function f();
begin; delete from o3 where id=1; delete from p where id=7; commit; select 'parents left with restrict', count(*) from p;
