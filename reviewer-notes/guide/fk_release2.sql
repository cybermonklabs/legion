\pset format unaligned
\pset tuples_only on
create table parents(id int primary key);
insert into parents select generate_series(1,4);
create table old_t(id int primary key, parent int not null references parents(id), words text);
create table new_t(id int primary key, parent int not null references parents(id), words text);
insert into old_t select g,g,'w' from generate_series(1,4) g; insert into new_t select * from old_t;
create function refuse() returns trigger language plpgsql as $$ begin raise exception 'old is closed'; end $$;
create trigger r before insert or update of words on old_t for each statement execute function refuse();
create trigger r_delete before delete on old_t for each statement when (pg_trigger_depth() = 0) execute function refuse();
create function lock_old() returns trigger language plpgsql as $$ begin
  perform from old_t where parent = old.id order by id for update; return old; end $$;
create trigger p before delete on parents for each row execute function lock_old();
\echo == as the guide stands: expect 23503 on old_t
begin; delete from new_t where parent=1; delete from parents where id=1; rollback;
\echo == repair: old loses the key
alter table old_t drop constraint old_t_parent_fkey;
begin; delete from new_t where parent=1; delete from parents where id=1; commit;
select 'parents left', count(*) from parents;
\echo == control: new still refuses a parent that has a child
delete from parents where id=2;
\echo == control: a direct write of old is still refused
delete from old_t where id=3;
