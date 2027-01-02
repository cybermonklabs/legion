\set ON_ERROR_STOP 0
\set VERBOSITY terse
\pset format unaligned
\pset tuples_only on
set client_min_messages=warning;
\echo == C the form with one trigger, release 1: the older build deletes the child in old, then the parent; both keys have no action
create table p(id int primary key); insert into p values (7);
create table o(id int primary key, parent int not null references p); create table n(id int primary key, parent int not null references p);
insert into o values (1,7); insert into n values (1,7);
create function o2n() returns trigger language plpgsql as $$ begin if tg_op='DELETE' then delete from n where id=old.id; end if; return null; end $$;
create constraint trigger m after insert or update or delete on o deferrable initially deferred for each row execute function o2n();
begin; delete from o where id=1; delete from p where id=7; commit; select 'parents left', count(*) from p;
\echo -- the same, with the key of new deferrable initially deferred
alter table n drop constraint n_parent_fkey; alter table n add constraint n_parent_fkey foreign key (parent) references p deferrable initially deferred;
begin; delete from o where id=1; delete from p where id=7; commit; select 'parents left', count(*) from p;
\echo == G the view with the old name: another kind shares the key of old, so the unique index is a partial one
create table v_n(id bigserial primary key, box text, kind text not null default 'note', name text, label text); create unique index on v_n(box,name) where kind='note';
create view v_o as select box,name,label from v_n where kind='note';
insert into v_o values('a','x','1') on conflict (box,name) do update set label=excluded.label; select 'rows', count(*) from v_o;
\echo -- the same, with a unique index on the key and the kind alone
create unique index on v_n(box,kind,name); insert into v_o values('a','x','1') on conflict (box,name) do update set label=excluded.label; select 'rows', count(*) from v_o;
