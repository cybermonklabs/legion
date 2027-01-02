-- 20270101203005_older_search_upkeep_leaves_components.up.sql: components loses the triggers of the older search upkeep.
--
-- Where search upkeep is active these triggers do nothing. A database whose server removed them already gets no lock from
-- this file: it asks the catalog first. Where they stand, each drop locks components alone, and the wait for that lock ends
-- after a second, so reads and writes of the table never queue behind it for longer.
set local lock_timeout = '1s';

do $$
begin
  if exists (select from pg_catalog.pg_trigger where tgrelid = 'public.components'::regclass and not tgisinternal
      and tgname in ('search_coverage_components_insert', 'search_coverage_components_delete', 'search_coverage_components_truncate')) then
    drop trigger if exists search_coverage_components_insert on public.components;
    drop trigger if exists search_coverage_components_delete on public.components;
    drop trigger if exists search_coverage_components_truncate on public.components;
  end if;
end
$$;
