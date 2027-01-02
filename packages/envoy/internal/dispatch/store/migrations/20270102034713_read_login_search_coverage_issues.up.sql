-- The read login reads the public rows of search_coverage_issues alone while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.search_coverage_issues') is null then
    return;
  end if;
  create policy dispatch_read_login on public.search_coverage_issues as restrictive for select to dispatch_reader, dispatch_row_limited
    using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("search_coverage_issues"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("search_coverage_issues"."project_key" is null and (false)))));
end
$$;
