\set ON_ERROR_STOP 1
\pset format unaligned
\pset tuples_only on
set client_min_messages = warning;
drop schema if exists rk cascade; create schema rk; set search_path = rk;
-- Form without a trigger on new: release 1 writes old and reads new; the trigger on old writes new at the commit.
create table parent (key text primary key);
create table old (p text not null, k text not null, v text, primary key (p, k), constraint old_p foreign key (p) references parent on update cascade);
create table new (p text not null, k text not null, v text, primary key (p, k), constraint new_p foreign key (p) references parent on update cascade deferrable initially deferred);
create function bring() returns trigger language plpgsql as $$ begin
  if tg_op = 'DELETE' then delete from new where p = old.p and k = old.k; return null; end if;
  update new set v = new_row.v from (select new.p, new.k, new.v) as new_row(p, k, v) where new.p = new_row.p and new.k = new_row.k and new.v is distinct from new_row.v;
  return null; end $$;
drop function bring();
create function bring() returns trigger language plpgsql as $$ declare r rk.old := case when tg_op = 'DELETE' then old else new end; begin
  if tg_op = 'DELETE' then delete from rk.new n where n.p = r.p and n.k = r.k; return null; end if;
  update rk.new n set v = r.v where n.p = r.p and n.k = r.k;
  if not found then insert into rk.new values (r.p, r.k, r.v); end if;
  return null; end $$;
create constraint trigger bring after insert or update of v or delete on old deferrable initially deferred for each row execute function bring();
insert into parent values ('A'), ('B'); insert into old values ('A', '1', 'first'), ('B', '1', 'first');
select 'start: old ' || (select string_agg(p||'='||v, ' ' order by p) from old) || ' | new ' || (select string_agg(p||'='||v, ' ' order by p) from new);
update parent set key = 'A2' where key = 'A';
update old set v = 'second' where p = 'A2';
select 'key of old stands, parent renamed, release 1 saves: new ' || (select string_agg(p||'='||v, ' ' order by p) from new);
alter table old drop constraint old_p;
update parent set key = 'B2' where key = 'B';
with w as (update old set v = 'second' where p = 'B2' returning 1) select 'key of old gone, parent renamed, release 1 saves: rows changed ' || (select count(*) from w);
select 'so new ' || (select string_agg(p||'='||v, ' ' order by p) from new) || ' | old ' || (select string_agg(p||'='||v, ' ' order by p) from old);
-- With the key of old kept, release 2 deletes a row in new and then its parent.
insert into parent values ('C'); insert into old values ('C', '1', 'x');
alter table old add constraint old_p2 foreign key (p) references parent on update cascade not valid;
delete from new where p = 'C';
\set ON_ERROR_STOP 0
delete from parent where key = 'C';
drop schema rk cascade;
