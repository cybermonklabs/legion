-- 20270101084001_session_reader_person.down.sql
--
-- The rollback an operator runs by hand. It gives the function its first form, and deletes this migration's version row.
create or replace function public.dispatch_session_reader_person(person text, first_at timestamptz, seen_before boolean) returns text
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
  select person from public.session_history_complete
  where first_at >= complete_from and not seen_before
$$;
delete from public.schema_migrations where version = 20270101084001;
