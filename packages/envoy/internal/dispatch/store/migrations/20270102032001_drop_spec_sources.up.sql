-- 20270102032001_drop_spec_sources.up.sql
--
-- The table points to projects, so its drop takes ACCESS EXCLUSIVE on projects too, for a catalog-only change. At each
-- try the migration first waits half a second at most for projects alone, and then does not wait for the table that goes. So a
-- read or write of a project queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- Production held no row on 1 January 2027. If the table holds one, the migration fails and changes nothing.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.projects in access exclusive mode;
lock table public.spec_sources in access exclusive mode nowait;

do $$
begin
  if exists (select from public.spec_sources) then
    raise exception 'spec_sources holds rows, and no supported release reads one'
      using hint = 'Delete the rows of spec_sources, then migrate again.';
  end if;
end
$$;

-- legion-envoy-vX.Y.Z stopped using spec_sources.
-- squawk-ignore ban-drop-table
drop table public.spec_sources;
