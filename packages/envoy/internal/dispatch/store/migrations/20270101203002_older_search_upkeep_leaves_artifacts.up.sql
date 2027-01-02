-- 20270101203002_older_search_upkeep_leaves_artifacts.up.sql: artifacts loses the triggers of the older search upkeep.
--
-- Where search upkeep is active these triggers do nothing. A database whose server removed them already gets no lock from
-- this file: it asks the catalog first. Where they stand, each drop locks artifacts alone, and the wait for that lock ends
-- after a second, so reads and writes of the table never queue behind it for longer.
set local lock_timeout = '1s';

do $$
begin
  if exists (select from pg_catalog.pg_trigger where tgrelid = 'public.artifacts'::regclass and not tgisinternal
      and tgname in ('search_coverage_artifacts_rows', 'search_coverage_artifacts_truncate')) then
    drop trigger if exists search_coverage_artifacts_rows on public.artifacts;
    drop trigger if exists search_coverage_artifacts_truncate on public.artifacts;
  end if;
end
$$;
