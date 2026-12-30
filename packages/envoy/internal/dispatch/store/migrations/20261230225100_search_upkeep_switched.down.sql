-- Run by hand: no runner applies a rollback script, and a rollback of the application needs none.
-- It refuses, before it changes anything, once search_upkeep_switched holds its row, which nothing
-- could write again as it was. It refuses too while a function still calls
-- search_upkeep_has_switched: PostgreSQL records no dependency of a plpgsql body, so the drop would
-- succeed and the next write of an issue or an embedding would fail. The down file of the migration
-- that made those functions call it runs first.
--
-- The locks come first, in the order an activation takes them: it locks search_upkeep_state, then
-- writes search_upkeep_switched. So an open activation commits before the test of the row, and none
-- commits between that test and the drop. The script sets a short lock_timeout and is run again
-- until it gets its locks. Its version's row of schema_migrations goes too, so the next boot of a
-- build that holds the migration applies it again.
begin;
set local lock_timeout = '500ms';
lock table public.search_upkeep_state in access exclusive mode;
lock table public.search_upkeep_switched in access exclusive mode;

do $$
begin
  if exists (select from public.search_upkeep_switched) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'search upkeep has been activated on this database; keep the record of it and roll back the image alone';
  end if;
  if exists (select from pg_catalog.pg_proc
             where pronamespace = 'public'::pg_catalog.regnamespace
               and pg_catalog.strpos(prosrc, 'search_upkeep_has_switched') > 0) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'a function still calls search_upkeep_has_switched; run the down file of the migration that made it do so first';
  end if;
end
$$;

drop trigger search_upkeep_state_switched on public.search_upkeep_state;
drop function public.search_upkeep_record_switch();
drop function public.search_upkeep_has_switched();
drop table public.search_upkeep_switched;
delete from public.schema_migrations where version = 20261230225100;
commit;
