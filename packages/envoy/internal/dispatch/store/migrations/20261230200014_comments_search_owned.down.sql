-- The rollback an operator runs by hand: the trigger and the function as 0059 and 20261201082432
-- made them, after which a comment with no issue and no document stores its vector and queues its
-- item again.
create or replace function search_items_queue_by_id() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values (tg_argv[0], old.id::text);
  else
    insert into search_items_queue (kind, item_id) values (tg_argv[0], new.id::text);
  end if;
  return null;
end $$;

create or replace trigger comments_search before insert or update of body on comments
  for each row execute function comments_search();
delete from public.schema_migrations where version = 20261230200014;
