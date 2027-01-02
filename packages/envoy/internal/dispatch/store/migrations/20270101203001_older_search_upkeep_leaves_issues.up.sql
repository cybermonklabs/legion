-- 20270101203001_older_search_upkeep_leaves_issues.up.sql: issues loses the triggers of the older search upkeep.
--
-- Where search upkeep is active these triggers do nothing. A database whose server removed them already gets no lock from
-- this file: it asks the catalog first. Where they stand, each drop locks issues alone, and the wait for that lock ends
-- after a second, so reads and writes of the table never queue behind it for longer.
set local lock_timeout = '1s';

do $$
begin
  if exists (select from pg_catalog.pg_trigger where tgrelid = 'public.issues'::regclass and not tgisinternal
      and tgname in ('issues_embeddings_enqueue', 'search_coverage_issues_rows', 'search_coverage_issues_truncate')) then
    drop trigger if exists issues_embeddings_enqueue on public.issues;
    drop trigger if exists search_coverage_issues_rows on public.issues;
    drop trigger if exists search_coverage_issues_truncate on public.issues;
  end if;
end
$$;
